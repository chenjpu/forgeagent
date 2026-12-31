package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func startWorkerNATS(t *testing.T) (*nats.Conn, string) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not found on PATH; skipping JetStream worker integration test")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	var out bytes.Buffer
	cmd := exec.Command(bin, "-js", "-sd", t.TempDir(), "-a", "127.0.0.1", "-p", strconv.Itoa(port))
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start nats-server: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	url := fmt.Sprintf("nats://127.0.0.1:%d", port)
	deadline := time.Now().Add(8 * time.Second)
	for {
		nc, err := nats.Connect(url, nats.Timeout(400*time.Millisecond))
		if err == nil {
			t.Cleanup(nc.Close)
			return nc, fmt.Sprintf("ws%d", port)
		}
		if time.Now().After(deadline) {
			t.Fatalf("nats-server did not become ready: %v\n%s", err, out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func workerJSConfig(t *testing.T, prefix, giteaURL string) *Config {
	t.Helper()
	cfg := &Config{
		KVPrefix:      prefix,
		WorkerID:      "w-js-test",
		EventTTL:      "1h",
		AckWait:       "500ms",
		MaxDeliver:    2,
		DLQTTL:        "1h",
		SweepInterval: "30s",
		OpenCode:      OpenCodeConfig{URL: "http://127.0.0.1:28899", Password: "pw"},
		Retry:         RetryConfig{MaxAttempts: 1, Backoff: "10ms"},
		Guardrails:    GuardrailsConfig{Disable: true},
		Projects: []ProjectConfig{{
			ID: "demo", GiteaURL: giteaURL, Repo: "o/r", Token: "t",
			Triggers: Triggers{MentionNames: []string{"@agent"}},
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate test config: %v", err)
	}
	return cfg
}

func workerJSEvent(delivery string, number int) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: number,
		Kind: "comment", Action: "created", Actor: "alice",
	}
}

type workerTSLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *workerTSLog) Printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *workerTSLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func waitWorker(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitWorkerConsumer(t *testing.T, js nats.JetStreamContext, stream, consumer string) {
	t.Helper()
	waitWorker(t, 5*time.Second, "worker durable consumer", func() bool {
		_, err := js.ConsumerInfo(stream, consumer)
		return err == nil
	})
}

func startJSWorkerRun(t *testing.T, cfg *Config, kv *state.KVStore, nc *nats.Conn) (context.CancelFunc, <-chan error, *workerTSLog) {
	t.Helper()
	logs := &workerTSLog{}
	sup, err := NewSupervisor(cfg, kv, opencode.NewClient(cfg.OpenCode.URL, cfg.OpenCode.Password, ""), logs.Printf)
	if err != nil {
		t.Fatalf("NewSupervisor: %v", err)
	}
	sup.SetNATSConn(nc)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sup.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("worker Run did not stop after cancel")
		}
	})
	return cancel, done, logs
}

func publishWorkerJSEvent(t *testing.T, nc *nats.Conn, cfg *Config, kv *state.KVStore, b event.Event) {
	t.Helper()
	pub, err := eventstream.NewPublisher(nc, cfg.EventStreamConfig(), kv, 2*time.Second)
	if err != nil {
		t.Fatalf("NewPublisher: %v", err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(context.Background(), b.SubjectForPrefix(cfg.KVPrefix), raw); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

func inflightExists(t *testing.T, js nats.JetStreamContext, prefix, project, delivery string) bool {
	t.Helper()
	kv, err := js.KeyValue(prefix + "_inflight")
	if err != nil {
		t.Fatal(err)
	}
	_, err = kv.Get(state.DLQKey(project, delivery))
	if err == nil {
		return true
	}
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return false
	}
	t.Fatalf("get inflight: %v", err)
	return false
}

func TestWorkerJetStreamAckClearsInflight(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	prefix = prefix + "ack" // distinct stream/KV prefix for this test
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()
	cfg := workerJSConfig(t, prefix, ts.URL)
	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix, EventTTL: time.Hour, InflightTTL: 2 * time.Hour, DLQTTL: time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	startJSWorkerRun(t, cfg, kv, nc)

	stream := eventstream.StreamName(prefix)
	consumer := eventstream.ConsumerName(prefix, "demo", event.DomainIssue)
	waitWorkerConsumer(t, js, stream, consumer)

	b := workerJSEvent("ack-1", 7)
	publishWorkerJSEvent(t, nc, cfg, kv, b)
	if !inflightExists(t, js, prefix, "demo", "ack-1") {
		t.Fatal("publisher did not journal inflight entry")
	}

	waitWorker(t, 5*time.Second, "ack-1 processed", func() bool {
		ok, err := kv.IsProcessed("demo:ack-1")
		return err == nil && ok
	})
	waitWorker(t, 5*time.Second, "ack-1 removed from stream", func() bool {
		info, err := js.StreamInfo(stream)
		return err == nil && info.State.Msgs == 0
	})
	waitWorker(t, 5*time.Second, "inflight journal cleared after ack", func() bool {
		return !inflightExists(t, js, prefix, "demo", "ack-1")
	})
	cinfo, err := js.ConsumerInfo(stream, consumer)
	if err != nil {
		t.Fatal(err)
	}
	if cinfo.NumAckPending != 0 || cinfo.NumPending != 0 {
		t.Fatalf("consumer after ack = pending:%d ackpending:%d", cinfo.NumPending, cinfo.NumAckPending)
	}
	byKey, err := kv.PendingByKey()
	if err != nil || len(byKey) != 0 {
		t.Fatalf("pending after ack = %+v err=%v", byKey, err)
	}
}

func TestWorkerJetStreamRedeliveryDuringLongHandlerNotCoalesced(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	prefix = prefix + "long"
	// Slow Gitea responses keep the handler running longer than AckWait so
	// JetStream redelivers the same delivery message.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(350 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/repos/o/r/issues/7":
			_, _ = w.Write([]byte(`{"id":1,"number":7,"title":"No trigger","state":"open","user":{"login":"alice"}}`))
		case "/api/v1/repos/o/r/issues/7/comments":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	cfg := workerJSConfig(t, prefix, ts.URL)
	cfg.AckWait = "150ms"
	cfg.MaxDeliver = 5
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix, EventTTL: time.Hour, InflightTTL: 2 * time.Hour, DLQTTL: time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	_, _, logs := startJSWorkerRun(t, cfg, kv, nc)
	stream := eventstream.StreamName(prefix)
	consumer := eventstream.ConsumerName(prefix, "demo", event.DomainIssue)
	waitWorkerConsumer(t, js, stream, consumer)

	delivery := "redeliver-long-1"
	b := workerJSEvent(delivery, 7)
	b.TriggerCommentID = 0
	publishWorkerJSEvent(t, nc, cfg, kv, b)

	waitWorker(t, 6*time.Second, "long delivery processed", func() bool {
		ok, err := kv.IsProcessed("demo:" + delivery)
		return err == nil && ok
	})
	rec, found, err := kv.GetProcessedDelivery("demo:" + delivery)
	if err != nil || !found {
		t.Fatalf("processed marker missing found=%v err=%v", found, err)
	}
	if rec.Reason != "not_triggered" {
		t.Fatalf("processed reason = %q, want not_triggered (not coalesced)", rec.Reason)
	}
	if strings.Contains(logs.String(), "mark coalesced") || strings.Contains(logs.String(), "coalesced processed") {
		t.Fatalf("unexpected coalesced marking in logs:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "duplicate in-flight delivery="+delivery) {
		t.Fatalf("expected duplicate in-flight delivery log:\n%s", logs.String())
	}
	waitWorker(t, 5*time.Second, "stream drained", func() bool {
		info, err := js.StreamInfo(stream)
		return err == nil && info.State.Msgs == 0
	})
	waitWorker(t, 5*time.Second, "consumer ack pending cleared", func() bool {
		info, err := js.ConsumerInfo(stream, consumer)
		return err == nil && info.NumAckPending == 0 && info.NumPending == 0
	})
}

func TestWorkerJetStreamRedeliveryThenDeadLetter(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	prefix = prefix + "dlq"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gitea unavailable", http.StatusInternalServerError)
	}))
	defer ts.Close()
	cfg := workerJSConfig(t, prefix, ts.URL)
	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix, EventTTL: time.Hour, InflightTTL: 2 * time.Hour, DLQTTL: time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	_, _, logs := startJSWorkerRun(t, cfg, kv, nc)

	stream := eventstream.StreamName(prefix)
	consumer := eventstream.ConsumerName(prefix, "demo", event.DomainIssue)
	waitWorkerConsumer(t, js, stream, consumer)

	b := workerJSEvent("dlq-1", 8)
	publishWorkerJSEvent(t, nc, cfg, kv, b)
	id := state.DLQKey("demo", "dlq-1")

	var rec state.DLQRecord
	waitWorker(t, 8*time.Second, "max_deliver_exceeded dead letter", func() bool {
		r, ok, err := kv.GetDLQ(id)
		if err != nil || !ok {
			return false
		}
		rec = r
		return true
	})
	if rec.Reason != "max_deliver_exceeded" || rec.Attempts != 2 || rec.NumDelivered != 2 {
		t.Fatalf("dead letter attempts/reason = %+v", rec)
	}
	if rec.Project != "demo" || rec.Delivery != "dlq-1" || rec.Key != b.Key() ||
		rec.Domain != event.DomainIssue || rec.Number != 8 || rec.Event.Delivery != "dlq-1" {
		t.Fatalf("dead letter fields = %+v", rec)
	}
	if rec.Stream != stream || rec.Consumer != consumer || rec.StreamSeq == 0 ||
		rec.Subject != b.SubjectForPrefix(prefix) || rec.Error == "" {
		t.Fatalf("dead letter metadata = %+v", rec)
	}
	if ok, _ := kv.IsProcessed("demo:dlq-1"); ok {
		t.Fatal("dead-lettered delivery must not be marked processed")
	}
	byKey, _ := kv.PendingByKey()
	if len(byKey) != 0 {
		t.Fatalf("pending after dead-letter = %+v", byKey)
	}
	waitWorker(t, 5*time.Second, "inflight cleared after dead-letter", func() bool {
		return !inflightExists(t, js, prefix, "demo", "dlq-1")
	})
	waitWorker(t, 5*time.Second, "terminated message no longer pending", func() bool {
		ci, err := js.ConsumerInfo(stream, consumer)
		return err == nil && ci.NumAckPending == 0 && ci.NumPending == 0
	})
	// No further attempts are made after Term.
	time.Sleep(150 * time.Millisecond)
	again, ok, err := kv.GetDLQ(id)
	if err != nil || !ok || again.Attempts != 2 || again.NumDelivered != 2 {
		t.Fatalf("dead letter changed after term: %+v ok=%v err=%v", again, ok, err)
	}
	if logs.String() == "" {
		t.Fatal("expected worker logs")
	}
}

func TestWorkerJetStreamTerminatesInvalidEvent(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	prefix = prefix + "bad"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()
	cfg := workerJSConfig(t, prefix, ts.URL)
	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix, EventTTL: time.Hour, InflightTTL: 2 * time.Hour, DLQTTL: time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	_, _, logs := startJSWorkerRun(t, cfg, kv, nc)

	stream := eventstream.StreamName(prefix)
	consumer := eventstream.ConsumerName(prefix, "demo", event.DomainIssue)
	waitWorkerConsumer(t, js, stream, consumer)

	subject := fmt.Sprintf("evt.%s.gitea.demo.issue.9.comment.created", prefix)
	if _, err := js.Publish(subject, []byte("not-a-event")); err != nil {
		t.Fatalf("publish invalid payload: %v", err)
	}
	waitWorker(t, 5*time.Second, "invalid event terminated", func() bool {
		ci, err := js.ConsumerInfo(stream, consumer)
		return err == nil && ci.NumAckPending == 0 && ci.NumPending == 0
	})
	waitWorker(t, 5*time.Second, "invalid event rejection log", func() bool {
		return strings.Contains(logs.String(), "rejecting invalid event")
	})
	// The terminated message is not redelivered.
	waitWorker(t, 5*time.Second, "terminated consumer remains empty", func() bool {
		ci, err := js.ConsumerInfo(stream, consumer)
		return err == nil && ci.NumAckPending == 0 && ci.NumPending == 0
	})
}

func TestWorkerNATSScheduledMergeDueEndToEnd(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	g := newWorkflowFakeGitea(t)
	pr := gitea.PullRequest{Title: "NATS scheduled merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/nats-delay"
	pr.Head.SHA = "nats-delay-head"
	pr.Base.Ref = "main"
	g.seedPR(60, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["nats-delay-head"] = "success"

	cfg := workerJSConfig(t, prefix, g.server.URL)
	cfg.AckWait = "5s"
	p := &cfg.Projects[0]
	p.Token = "tok"
	p.BotToken = "tok"
	p.BotUsername = "botuser"
	p.Workflow = &settings.WorkflowConfig{
		Enabled:          true,
		ParticipantsOnly: true,
		PR: &settings.PRWorkflowConfig{
			ReviewLabel:    "status/needs-human-review",
			AutoMerge:      true,
			AutoMergeDelay: "2s",
			MergeMethod:    "squash",
			MergeCommands:  []string{"可合并"},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix, EventTTL: time.Hour, InflightTTL: 2 * time.Hour, DLQTTL: time.Hour})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	_, _, logs := startJSWorkerRun(t, cfg, kv, nc)
	defer func() {
		if t.Failed() {
			t.Logf("worker logs:\n%s\ngitea comments: %+v\nmerges: %d", logs.String(), g.commentsFor(60), len(g.merges))
		}
	}()
	stream := eventstream.StreamName(prefix)
	waitWorkerConsumer(t, js, stream, eventstream.ConsumerName(prefix, "demo", event.DomainPR))
	waitWorker(t, 5*time.Second, "schedule consumer", func() bool {
		_, err := js.ConsumerInfo(eventstream.ScheduleStreamName(prefix), eventstream.ScheduleConsumerName(prefix, "demo"))
		return err == nil
	})

	b := event.Event{
		Schema: event.SchemaV1, Delivery: "nats-delay-arm", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainPR, Number: 60,
		Kind: "status", Action: "success", Actor: "gitea-actions", TS: time.Now().UTC().Format(time.RFC3339),
	}
	publishWorkerJSEvent(t, nc, cfg, kv, b)
	waitWorker(t, 6*time.Second, "merge-pending armed via NATS event", func() bool {
		rec, ok, err := kv.Resource("gitea/demo/pr/60")
		return err == nil && ok && rec.MergePending != nil && len(g.commentsFor(60)) == 1
	})
	if len(g.merges) != 0 {
		t.Fatalf("merged before scheduled deadline: %d\n%s", len(g.merges), logs.String())
	}
	waitWorker(t, 12*time.Second, "scheduled merge due consumed", func() bool {
		return len(g.merges) == 1
	})
	waitWorker(t, 6*time.Second, "scheduled merge notice updated", func() bool {
		comments := g.commentsFor(60)
		return len(comments) == 1 && strings.Contains(comments[0].Body, "已自动合并")
	})
	waitWorker(t, 6*time.Second, "scheduled due acknowledged", func() bool {
		ci, err := js.ConsumerInfo(eventstream.ScheduleStreamName(prefix), eventstream.ScheduleConsumerName(prefix, "demo"))
		return err == nil && ci.NumAckPending == 0 && ci.NumPending == 0
	})
	rec, ok, err := kv.Resource("gitea/demo/pr/60")
	if err != nil || !ok || rec.MergePending != nil {
		t.Fatalf("pending after scheduled merge = %+v ok=%v err=%v", rec.MergePending, ok, err)
	}
	if len(logs.String()) == 0 || !strings.Contains(logs.String(), "merge due received") {
		t.Fatalf("worker logs missing merge due receipt:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "auto-merge pending") {
		t.Fatalf("worker logs missing pending arm:\n%s", logs.String())
	}

	// A human comment cancels the pending countdown and best-effort deletes the
	// scheduled NATS source message so no stale due wake-up is delivered.
	pr2 := gitea.PullRequest{Title: "NATS canceled merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr2.Head.Ref = "feat/nats-cancel"
	pr2.Head.SHA = "nats-cancel-head"
	pr2.Base.Ref = "main"
	g.seedPR(61, pr2, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["nats-cancel-head"] = "success"
	b2 := event.Event{
		Schema: event.SchemaV1, Delivery: "nats-cancel-arm", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainPR, Number: 61,
		Kind: "status", Action: "success", Actor: "gitea-actions", TS: time.Now().UTC().Format(time.RFC3339),
	}
	publishWorkerJSEvent(t, nc, cfg, kv, b2)
	waitWorker(t, 6*time.Second, "second merge-pending armed", func() bool {
		rec, ok, err := kv.Resource("gitea/demo/pr/61")
		return err == nil && ok && rec.MergePending != nil && rec.MergePending.ScheduleSeq > 0 &&
			len(g.commentsFor(61)) == 1
	})
	comment := g.addComment(61, "alice", "先不要合并，我再看一下")
	cancelEvent := event.Event{
		Schema: event.SchemaV1, Delivery: "nats-cancel-human", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainPR, Number: 61,
		Kind: "comment", Action: "created", Actor: "alice", TriggerCommentID: comment.ID,
		TS: time.Now().UTC().Format(time.RFC3339),
	}
	publishWorkerJSEvent(t, nc, cfg, kv, cancelEvent)
	waitWorker(t, 6*time.Second, "scheduled merge canceled", func() bool {
		rec, ok, err := kv.Resource("gitea/demo/pr/61")
		if err != nil || !ok || rec.MergePending != nil {
			return false
		}
		for _, c := range g.commentsFor(61) {
			if strings.Contains(c.Body, "已取消自动合并") {
				return true
			}
		}
		return false
	})
	waitWorker(t, 6*time.Second, "scheduled source deleted", func() bool {
		return strings.Contains(logs.String(), "deleted scheduled merge due")
	})
	// Wait past the original deadline; the deleted schedule must not fire and
	// the closed-out PR must never merge.
	time.Sleep(3 * time.Second)
	if len(g.merges) != 1 {
		t.Fatalf("canceled PR merged unexpectedly: merges=%d\n%s", len(g.merges), logs.String())
	}
	waitWorker(t, 6*time.Second, "schedule consumer empty after delete", func() bool {
		ci, err := js.ConsumerInfo(eventstream.ScheduleStreamName(prefix), eventstream.ScheduleConsumerName(prefix, "demo"))
		return err == nil && ci.NumAckPending == 0 && ci.NumPending == 0
	})
	if strings.Contains(logs.String(), "merge due stale or canceled") {
		t.Fatalf("unexpected stale merge due after active delete:\n%s", logs.String())
	}
}

func TestCompleteMessageLeavesUnackedDuringShutdown(t *testing.T) {
	nc, prefix := startWorkerNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	cfg := workerJSConfig(t, prefix, "https://git.example.com")
	cfg.AckWait = "10s"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	stream := eventstream.StreamName(prefix)
	if err := eventstream.EnsureStream(js, cfg.EventStreamConfig()); err != nil {
		t.Fatal(err)
	}
	consumer, filter, err := eventstream.EnsureConsumer(js, cfg.EventStreamConfig(), event.ProviderGitea, "demo", event.DomainIssue)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(filter, consumer, nats.Bind(stream, consumer))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()

	b := workerJSEvent("shutdown-1", 11)
	raw, _ := json.Marshal(b)
	if _, err := js.Publish(b.SubjectForPrefix(prefix), raw); err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, nats.MaxWait(2*time.Second))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch = %d msgs, err=%v", len(msgs), err)
	}

	kv, err := state.OpenKV(nc, state.KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	cancel()
	sup := &Supervisor{cfg: cfg, store: kv, logf: t.Logf, runCtx: runCtx}
	sup.completeMessage(msgs[0], b, nil)

	// The message must remain unacknowledged and stored for redelivery.
	cinfo, err := js.ConsumerInfo(stream, consumer)
	if err != nil {
		t.Fatal(err)
	}
	if cinfo.NumAckPending != 1 {
		t.Fatalf("ack pending during shutdown = %d, want 1", cinfo.NumAckPending)
	}
	sinfo, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if sinfo.State.Msgs != 1 {
		t.Fatalf("stream messages during shutdown = %d, want 1", sinfo.State.Msgs)
	}
	// A second fetch does not receive the in-flight message before AckWait.
	if more, err := sub.Fetch(1, nats.MaxWait(150*time.Millisecond)); err == nil && len(more) > 0 {
		t.Fatalf("in-flight message redelivered immediately: %d", len(more))
	}
}
