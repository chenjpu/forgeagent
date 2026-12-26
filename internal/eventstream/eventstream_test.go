package eventstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/state"
)

func startEventStreamNATS(t *testing.T) (*nats.Conn, string) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not found on PATH; skipping JetStream event stream integration test")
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
			return nc, fmt.Sprintf("es%d", port)
		}
		if time.Now().After(deadline) {
			t.Fatalf("nats-server did not become ready: %v\n%s", err, out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestNamingAndDefaults(t *testing.T) {
	if got := NormalizePrefix("  "); got != "forgeagent" {
		t.Fatalf("NormalizePrefix empty = %q", got)
	}
	if got := NormalizePrefix(" demo "); got != "demo" {
		t.Fatalf("NormalizePrefix trim = %q", got)
	}
	if got := (&Config{}).normalized(); got.Prefix != "forgeagent" || got.EventTTL != 24*time.Hour ||
		got.AckWait != 30*time.Second || got.MaxDeliver != 5 {
		t.Fatalf("normalized defaults = %+v", got)
	}
	if got := StreamName(""); got != "FORGEAGENT_forgeagent_EVENTS" {
		t.Fatalf("StreamName default = %q", got)
	}
	if got := StreamName("demo"); got != "FORGEAGENT_demo_EVENTS" {
		t.Fatalf("StreamName = %q", got)
	}
	if got := StreamSubjectFilter("demo"); got != "evt.demo.>" {
		t.Fatalf("StreamSubjectFilter = %q", got)
	}
	if got := EventSubjectFilter("demo", event.ProviderGitea, "proj", event.DomainPR); got != "evt.demo.gitea.proj.pr.>" {
		t.Fatalf("EventSubjectFilter = %q", got)
	}
	if got := EventSubjectFilter("demo", "", "proj", event.DomainPR); got != "evt.demo.gitea.proj.pr.>" {
		t.Fatalf("EventSubjectFilter default provider = %q", got)
	}
	if got := ConsumerName("demo", "proj", event.DomainIssue); got != "event_demo_proj_issue" {
		t.Fatalf("ConsumerName = %q", got)
	}
	project := strings.Repeat("p", 64)
	domain := strings.Repeat("d", 80)
	long := ConsumerName("demo", project, domain)
	if len(long) != 120 || !strings.HasPrefix(long, "event_demo_ppp") {
		t.Fatalf("long ConsumerName len=%d = %q", len(long), long)
	}
	if again := ConsumerName("demo", project, domain); again != long {
		t.Fatalf("ConsumerName not deterministic: %q vs %q", again, long)
	}
	if other := ConsumerName("demo", project+"x", domain); other == long {
		t.Fatal("distinct long names collided after truncation")
	}
	if duplicateWindow(90*time.Second) != 90*time.Second {
		t.Fatal("duplicateWindow should shrink to short TTL")
	}
	if duplicateWindow(10*time.Hour) != 2*time.Minute {
		t.Fatal("duplicateWindow should cap at 2m")
	}
}

func TestEnsureStreamAndConsumer(t *testing.T) {
	nc, prefix := startEventStreamNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream := StreamName(prefix)
	t.Cleanup(func() { _ = js.DeleteStream(stream) })

	cfg := Config{Prefix: prefix, EventTTL: 2 * time.Second, AckWait: 500 * time.Millisecond, MaxDeliver: 3}
	if err := EnsureStream(js, cfg); err != nil {
		t.Fatalf("EnsureStream create: %v", err)
	}
	if err := EnsureStream(js, cfg); err != nil {
		t.Fatalf("EnsureStream idempotent: %v", err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Config.Subjects) != 1 || info.Config.Subjects[0] != StreamSubjectFilter(prefix) {
		t.Fatalf("stream subjects = %v", info.Config.Subjects)
	}
	if info.Config.Retention != nats.WorkQueuePolicy || info.Config.Storage != nats.FileStorage ||
		info.Config.Discard != nats.DiscardOld {
		t.Fatalf("stream config = %+v", info.Config)
	}
	if info.Config.MaxAge != 2*time.Second || info.Config.Duplicates != 2*time.Second {
		t.Fatalf("stream TTL/dupes = %s/%s, want 2s/2s", info.Config.MaxAge, info.Config.Duplicates)
	}

	// Updating TTL updates the stream without failing on immutable fields.
	cfg.EventTTL = 3 * time.Minute
	if err := EnsureStream(js, cfg); err != nil {
		t.Fatalf("EnsureStream update: %v", err)
	}
	info, _ = js.StreamInfo(stream)
	if info.Config.MaxAge != 3*time.Minute || info.Config.Duplicates != 2*time.Minute ||
		info.Config.Retention != nats.WorkQueuePolicy {
		t.Fatalf("stream after update = %+v", info.Config)
	}
	// Going back to a very short TTL shrinks the duplicate window again.
	cfg.EventTTL = 500 * time.Millisecond
	if err := EnsureStream(js, cfg); err != nil {
		t.Fatalf("EnsureStream short TTL: %v", err)
	}
	info, _ = js.StreamInfo(stream)
	if info.Config.MaxAge != 500*time.Millisecond || info.Config.Duplicates != 500*time.Millisecond {
		t.Fatalf("stream short TTL = %s/%s", info.Config.MaxAge, info.Config.Duplicates)
	}

	name, filter, err := EnsureConsumer(js, cfg, event.ProviderGitea, "proj", event.DomainIssue)
	if err != nil {
		t.Fatalf("EnsureConsumer create: %v", err)
	}
	if name != ConsumerName(prefix, "proj", event.DomainIssue) ||
		filter != EventSubjectFilter(prefix, event.ProviderGitea, "proj", event.DomainIssue) {
		t.Fatalf("EnsureConsumer returned %q %q", name, filter)
	}
	if again, _, err := EnsureConsumer(js, cfg, event.ProviderGitea, "proj", event.DomainIssue); err != nil || again != name {
		t.Fatalf("EnsureConsumer idempotent = %q, %v", again, err)
	}
	cinfo, err := js.ConsumerInfo(stream, name)
	if err != nil {
		t.Fatal(err)
	}
	if cinfo.Config.FilterSubject != filter || cinfo.Config.AckWait != 500*time.Millisecond ||
		cinfo.Config.MaxDeliver != 3 || cinfo.Config.AckPolicy != nats.AckExplicitPolicy ||
		cinfo.Config.DeliverPolicy != nats.DeliverAllPolicy || cinfo.Config.ReplayPolicy != nats.ReplayInstantPolicy {
		t.Fatalf("consumer config = %+v", cinfo.Config)
	}

	// Updating retry settings updates the existing durable consumer.
	cfg.AckWait = 750 * time.Millisecond
	cfg.MaxDeliver = 7
	if _, _, err := EnsureConsumer(js, cfg, event.ProviderGitea, "proj", event.DomainIssue); err != nil {
		t.Fatalf("EnsureConsumer update: %v", err)
	}
	cinfo, _ = js.ConsumerInfo(stream, name)
	if cinfo.Config.AckWait != 750*time.Millisecond || cinfo.Config.MaxDeliver != 7 {
		t.Fatalf("consumer after update = %+v", cinfo.Config)
	}
	// A second project gets its own consumer without touching the first.
	prName, _, err := EnsureConsumer(js, cfg, event.ProviderGitea, "proj", event.DomainPR)
	if err != nil || prName == name {
		t.Fatalf("second consumer = %q, %v", prName, err)
	}

	if err := EnsureStream(nil, cfg); err == nil {
		t.Fatal("EnsureStream nil context should fail")
	}
	if _, _, err := EnsureConsumer(nil, cfg, event.ProviderGitea, "proj", event.DomainIssue); err == nil {
		t.Fatal("EnsureConsumer nil context should fail")
	}
}

type fakeJournal struct {
	mu   sync.Mutex
	puts []state.InflightRecord
	err  error
}

func (f *fakeJournal) PutInflight(rec state.InflightRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.puts = append(f.puts, rec)
	return nil
}

func (f *fakeJournal) DeleteInflight(string, string) error { return nil }

func testStreamEvent(prefix, delivery string, number int) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: number,
		Kind: "comment", Action: "created", Actor: "alice",
	}
}

func TestPublisherPubAckDedupeJournalAndErrors(t *testing.T) {
	nc, prefix := startEventStreamNATS(t)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream := StreamName(prefix)
	t.Cleanup(func() { _ = js.DeleteStream(stream) })

	journal := &fakeJournal{}
	cfg := Config{Prefix: prefix, EventTTL: 2 * time.Second, AckWait: time.Second, MaxDeliver: 2}
	pub, err := NewPublisher(nc, cfg, journal, 2*time.Second)
	if err != nil {
		t.Fatalf("NewPublisher: %v", err)
	}
	if pub.StreamName() != stream {
		t.Fatalf("StreamName = %q, want %q", pub.StreamName(), stream)
	}

	b := testStreamEvent(prefix, "pub-1", 1)
	raw, _ := json.Marshal(b)
	subject := b.SubjectForPrefix(prefix)
	before := time.Now().UTC()
	if err := pub.Publish(context.Background(), subject, raw); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	journal.mu.Lock()
	if len(journal.puts) != 1 {
		journal.mu.Unlock()
		t.Fatalf("journal puts = %d, want 1", len(journal.puts))
	}
	rec := journal.puts[0]
	journal.mu.Unlock()
	if rec.Subject != subject || rec.Event.Delivery != "pub-1" || rec.Event.Project != "demo" {
		t.Fatalf("journal rec = %+v", rec)
	}
	publishedAt, err := time.Parse(time.RFC3339Nano, rec.PublishedAt)
	if err != nil {
		t.Fatal(err)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, rec.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if publishedAt.Before(before.Truncate(time.Second)) || expiresAt.Sub(publishedAt) != 2*time.Second {
		t.Fatalf("journal timestamps published=%s expires=%s", rec.PublishedAt, rec.ExpiresAt)
	}

	// Same delivery re-published: JetStream dedupes by MsgId and only one
	// message is stored.
	if err := pub.Publish(context.Background(), subject, raw); err != nil {
		t.Fatalf("Publish duplicate: %v", err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("stream messages after duplicate = %d, want 1", info.State.Msgs)
	}
	// A different delivery is stored separately.
	b2 := testStreamEvent(prefix, "pub-2", 1)
	raw2, _ := json.Marshal(b2)
	if err := pub.Publish(context.Background(), b2.SubjectForPrefix(prefix), raw2); err != nil {
		t.Fatalf("Publish second: %v", err)
	}
	info, _ = js.StreamInfo(stream)
	if info.State.Msgs != 2 {
		t.Fatalf("stream messages = %d, want 2", info.State.Msgs)
	}

	// Subject must match the event's prefixed subject.
	wrongSubject := "evt." + prefix + ".gitea.other.issue.1.comment.created"
	if err := pub.Publish(context.Background(), wrongSubject, raw); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched subject error = %v", err)
	}
	if err := pub.Publish(context.Background(), "", raw); err == nil {
		t.Fatal("empty subject should fail")
	}

	// Journal failures are surfaced after the durable publish.
	journal.mu.Lock()
	journal.err = errors.New("kv down")
	journal.mu.Unlock()
	b3 := testStreamEvent(prefix, "pub-3", 1)
	raw3, _ := json.Marshal(b3)
	if err := pub.Publish(context.Background(), b3.SubjectForPrefix(prefix), raw3); err == nil || !strings.Contains(err.Error(), "journal inflight") {
		t.Fatalf("journal failure error = %v", err)
	}

	// An already-expired context and an ultra-short publish timeout both report
	// context.DeadlineExceeded so the HTTP layer can return 504.
	expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	b4 := testStreamEvent(prefix, "pub-4", 1)
	raw4, _ := json.Marshal(b4)
	if err := pub.Publish(expiredCtx, b4.SubjectForPrefix(prefix), raw4); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired ctx error = %v, want DeadlineExceeded", err)
	}
	fastPub, err := NewPublisher(nc, cfg, &fakeJournal{}, time.Nanosecond)
	if err != nil {
		t.Fatalf("NewPublisher short timeout: %v", err)
	}
	if err := fastPub.Publish(context.Background(), b4.SubjectForPrefix(prefix), raw4); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("short timeout error = %v, want DeadlineExceeded", err)
	}
	if _, err := NewPublisher(nil, cfg, nil, time.Second); err == nil {
		t.Fatal("NewPublisher nil conn should fail")
	}
}
