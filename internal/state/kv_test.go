package state

import (
	"bytes"
	"context"
	"encoding/base64"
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
	"github.com/chenjpu/forgeagent/internal/settings"
)

// startTestNATS launches an ephemeral nats-server with JetStream enabled. It
// skips the test when no nats-server binary is available on PATH.
func startTestNATS(t *testing.T) (*nats.Conn, string) {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server not found on PATH; skipping JetStream KV integration test")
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
		nc, err := nats.Connect(url, nats.Timeout(400*time.Millisecond), nats.NoEcho())
		if err == nil {
			t.Cleanup(nc.Close)
			return nc, fmt.Sprintf("kvtest%d", port)
		}
		if time.Now().After(deadline) {
			t.Fatalf("nats-server did not become ready: %v\n%s", err, out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func kvTestEvent(delivery, project, domain string, number int) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: project, Repo: "o/r", Domain: domain, Number: number,
		Kind: "comment", Action: "created", Actor: "alice",
	}
}

func TestKVFindReplyByDelivery(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	if err := kv.AddReply(ReplyRecord{
		Time: "2026-12-25T00:00:01Z", Project: "demo", Key: "gitea/demo/issue/7",
		Delivery: "orig-1", SessionID: "ses_1", CommentID: 77, Excerpt: "reply",
	}); err != nil {
		t.Fatal(err)
	}
	if err := kv.AddReply(ReplyRecord{
		Time: "2026-12-25T00:00:02Z", Project: "demo", Key: "gitea/demo/issue/7",
		Delivery: "replay-1", ReplayOf: "orig-1", SessionID: "ses_1", CommentID: 77, Excerpt: "updated",
	}); err != nil {
		t.Fatal(err)
	}
	rec, found, err := kv.FindReplyByDelivery("orig-1")
	if err != nil || !found || rec.CommentID != 77 || rec.Delivery != "orig-1" {
		t.Fatalf("FindReplyByDelivery exact = %+v found=%v err=%v", rec, found, err)
	}
	rec, found, err = kv.FindReplyByDelivery("replay-1")
	if err != nil || !found || rec.CommentID != 77 || rec.ReplayOf != "orig-1" {
		t.Fatalf("FindReplyByDelivery replay = %+v found=%v err=%v", rec, found, err)
	}
	rec, found, err = kv.FindReplyByDelivery("orig-1")
	if err != nil || !found || rec.CommentID != 77 {
		t.Fatalf("FindReplyByDelivery root via replay = %+v found=%v err=%v", rec, found, err)
	}
	// If the original reply record expired but a replay record kept the root
	// link, lookup still resolves the same comment ID.
	if err := kv.AddReply(ReplyRecord{
		Time: "2026-12-25T00:00:03Z", Project: "demo", Key: "gitea/demo/issue/8",
		Delivery: "replay-only", ReplayOf: "root-2", SessionID: "ses_1", CommentID: 88,
	}); err != nil {
		t.Fatal(err)
	}
	rec, found, err = kv.FindReplyByDelivery("root-2")
	if err != nil || !found || rec.CommentID != 88 || rec.ReplayOf != "root-2" {
		t.Fatalf("FindReplyByDelivery replay-only root = %+v found=%v err=%v", rec, found, err)
	}
	if _, found, err := kv.FindReplyByDelivery("missing"); err != nil || found {
		t.Fatalf("FindReplyByDelivery missing = found:%v err:%v", found, err)
	}
}

func TestKVResourcesPendingProcessedAndSessionReset(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}

	// Resource round trip; '/' in the logical key survives the KV encoding.
	key := "gitea/demo/issue/7"
	if _, ok, err := kv.Resource(key); err != nil || ok {
		t.Fatalf("missing resource = ok:%v err:%v", ok, err)
	}
	rec := ResourceState{
		SessionID: "ses_1", Title: "T", CreatedAt: "c", UpdatedAt: "u",
		LastCommentID: 5, Deliveries: 2,
		SessionWorkerID: "worker-1", SessionInstanceID: "oc-inst",
		ContextStartedAt: "2026-12-25T00:00:00Z", ContextTurns: 3, ContextStage: "design:review",
	}
	if err := kv.PutResource(key, rec); err != nil {
		t.Fatalf("PutResource: %v", err)
	}
	got, ok, err := kv.Resource(key)
	if err != nil || !ok || got.SessionID != "ses_1" || got.Deliveries != 2 || got.LastCommentID != 5 {
		t.Fatalf("Resource = %+v ok=%v err=%v", got, ok, err)
	}
	all, err := kv.Resources()
	if err != nil || len(all) != 1 || all[key].SessionID != "ses_1" {
		t.Fatalf("Resources = %v err=%v", all, err)
	}

	// Pending outbox: idempotent add, ordered seq, cutoff clear, purge.
	b1 := kvTestEvent("d-1", "demo", "issue", 7)
	b2 := kvTestEvent("d-2", "demo", "issue", 7)
	b3 := kvTestEvent("d-3", "demo", "issue", 7)
	pb1, err := kv.AddPending(b1)
	if err != nil || pb1.Seq != 1 {
		t.Fatalf("AddPending b1 = %+v err=%v", pb1, err)
	}
	dup, err := kv.AddPending(b1)
	if err != nil || dup.Seq != 1 {
		t.Fatalf("AddPending duplicate = %+v err=%v", dup, err)
	}
	pb2, _ := kv.AddPending(b2)
	pb3, _ := kv.AddPending(b3)
	if pb2.Seq != 2 || pb3.Seq != 3 {
		t.Fatalf("seqs = %d, %d, %d", pb1.Seq, pb2.Seq, pb3.Seq)
	}
	byKey, err := kv.PendingByKey()
	if err != nil || len(byKey) != 1 || len(byKey[key]) != 3 {
		t.Fatalf("PendingByKey = %v err=%v", byKey, err)
	}
	if err := kv.ClearPendingUpTo(key, "d-2"); err != nil {
		t.Fatalf("ClearPendingUpTo d-2: %v", err)
	}
	byKey, _ = kv.PendingByKey()
	if len(byKey[key]) != 1 || byKey[key][0].Event.Delivery != "d-3" {
		t.Fatalf("pending after cutoff = %+v", byKey[key])
	}
	if err := kv.ClearPendingUpTo(key, "d-3"); err != nil {
		t.Fatalf("ClearPendingUpTo d-3: %v", err)
	}
	byKey, _ = kv.PendingByKey()
	if _, ok := byKey[key]; ok {
		t.Fatalf("pending key should be purged: %+v", byKey)
	}
	if err := kv.ClearPendingUpTo("gitea/demo/issue/404", "nope"); err != nil {
		t.Fatalf("ClearPendingUpTo missing key: %v", err)
	}
	if all, err := kv.PendingAll(); err != nil || len(all) != 0 {
		t.Fatalf("PendingAll = %v err=%v", all, err)
	}

	// PendingAll ordering across keys (uses Seq within a key).
	if _, err := kv.AddPending(kvTestEvent("o-2", "demo", "pr", 9)); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.AddPending(kvTestEvent("o-1", "demo", "issue", 3)); err != nil {
		t.Fatal(err)
	}
	allPending, err := kv.PendingAll()
	if err != nil || len(allPending) != 2 {
		t.Fatalf("PendingAll across keys = %+v err=%v", allPending, err)
	}

	// Processed markers.
	if p, err := kv.IsProcessed("demo:d-1"); err != nil || p {
		t.Fatalf("IsProcessed before = %v err=%v", p, err)
	}
	if err := kv.MarkProcessed("demo:d-1"); err != nil {
		t.Fatalf("MarkProcessed: %v", err)
	}
	if err := kv.MarkProcessed("demo:d-1"); err != nil {
		t.Fatalf("MarkProcessed repeat must be idempotent: %v", err)
	}
	if p, err := kv.IsProcessed("demo:d-1"); err != nil || !p {
		t.Fatalf("IsProcessed after = %v err=%v", p, err)
	}

	// ResetSession clears the mapping but keeps cursor and delivery count.
	if err := kv.ResetSession(key); err != nil {
		t.Fatalf("ResetSession: %v", err)
	}
	got, _, _ = kv.Resource(key)
	if got.SessionID != "" || got.Title != "" || got.CreatedAt != "" || got.SessionWorkerID != "" ||
		got.SessionInstanceID != "" || got.ContextStartedAt != "" || got.ContextTurns != 0 ||
		got.ContextStage != "" || got.LastRotationReason != "manual_reset" || got.ContextRotatedAt == "" ||
		got.LastCommentID != 5 || got.Deliveries != 2 {
		t.Fatalf("resource after ResetSession = %+v", got)
	}
	if err := kv.ResetSession("gitea/demo/issue/404"); err != nil {
		t.Fatalf("ResetSession missing key: %v", err)
	}
}

func TestKVWorkersEventsReplies(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	if err := kv.AddEvent(HookEvent{Project: "demo", Delivery: "ev-1", Status: "accepted"}); err != nil {
		t.Fatal(err)
	}
	if err := kv.AddEvent(HookEvent{Project: "demo", Delivery: "ev-2", Status: "ignored"}); err != nil {
		t.Fatal(err)
	}
	if err := kv.AddEvent(HookEvent{Project: "other", Delivery: "ev-3", Status: "accepted"}); err != nil {
		t.Fatal(err)
	}
	events, err := kv.ListEvents(2)
	if err != nil || len(events) != 2 {
		t.Fatalf("ListEvents = %+v err=%v", events, err)
	}
	if events[0].Delivery != "ev-3" && events[0].Delivery != "ev-2" {
		t.Fatalf("ListEvents not newest first: %+v", events)
	}

	long := strings.Repeat("长", 400)
	if err := kv.AddReply(ReplyRecord{Project: "demo", Key: "gitea/demo/issue/7", Delivery: "d-1", SessionID: "ses_1", Excerpt: long}); err != nil {
		t.Fatal(err)
	}
	if err := kv.AddReply(ReplyRecord{Project: "demo", Key: "gitea/demo/issue/7", Delivery: "d-2", SessionID: "ses_1", Excerpt: "short"}); err != nil {
		t.Fatal(err)
	}
	replies, err := kv.ListReplies(10)
	if err != nil || len(replies) != 2 {
		t.Fatalf("ListReplies = %+v err=%v", replies, err)
	}
	if replies[0].Delivery != "d-2" || replies[1].Delivery != "d-1" {
		t.Fatalf("replies order = %+v", replies)
	}
	if n := len([]rune(replies[1].Excerpt)); n > 280 {
		t.Fatalf("excerpt not truncated: %d runes", n)
	}

	// Workers: online within max(60s, 3*interval), offline after TTL; delete.
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	hb := WorkerHeartbeat{WorkerID: "w-1", Version: "test", Projects: []string{"demo"},
		Summary: &WorkerSummary{PendingTotal: 1, LastReconcileAt: "2026-12-25T10:00:00Z", LastReconcileChecked: 3}}
	if err := kv.UpsertWorker(hb, "127.0.0.1:1", 60*time.Second, t0); err != nil {
		t.Fatalf("UpsertWorker: %v", err)
	}
	workers, err := kv.ListWorkers(t0.Add(30 * time.Second))
	if err != nil || len(workers) != 1 || !workers[0].Online || workers[0].Summary == nil || workers[0].Summary.LastReconcileChecked != 3 {
		t.Fatalf("ListWorkers online = %+v err=%v", workers, err)
	}
	workers, _ = kv.ListWorkers(t0.Add(2 * time.Minute))
	if len(workers) != 1 || workers[0].Online {
		t.Fatalf("ListWorkers offline = %+v", workers)
	}
	if err := kv.DeleteWorker("w-1"); err != nil {
		t.Fatalf("DeleteWorker: %v", err)
	}
	if err := kv.DeleteWorker("w-1"); err != nil {
		t.Fatalf("DeleteWorker repeat: %v", err)
	}
	workers, _ = kv.ListWorkers(t0)
	if len(workers) != 0 {
		t.Fatalf("workers after delete = %+v", workers)
	}
}

func TestKVPlatformConfigCASWatchAndSeed(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	if _, found, err := kv.LoadPlatformConfig(); err != nil || found {
		t.Fatalf("initial LoadPlatformConfig = found:%v err:%v", found, err)
	}

	// Watcher created before the key exists receives the first save.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan settings.Document, 8)
	if err := kv.WatchPlatformConfig(ctx, func(doc settings.Document) { updates <- doc }); err != nil {
		t.Fatalf("WatchPlatformConfig: %v", err)
	}
	doc1 := settings.Document{Projects: []settings.Project{{ID: "demo", GiteaURL: "https://git.example", Repo: "o/r", Token: "t", WebhookSecret: "s"}}}
	saved, err := kv.SavePlatformConfig(doc1)
	if err != nil || saved.Revision != 1 {
		t.Fatalf("SavePlatformConfig = %+v err=%v", saved, err)
	}
	select {
	case got := <-updates:
		if got.Revision != 1 || len(got.Projects) != 1 || got.Projects[0].ID != "demo" {
			t.Fatalf("watcher doc = %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not receive initial save")
	}
	doc2 := saved
	doc2.Projects = append(doc2.Projects, settings.Project{ID: "other", GiteaURL: "https://git.example", Repo: "o/r2", Token: "t", WebhookSecret: "s"})
	saved2, err := kv.SavePlatformConfig(doc2)
	if err != nil || saved2.Revision != 2 || len(saved2.Projects) != 2 {
		t.Fatalf("SavePlatformConfig second = %+v err=%v", saved2, err)
	}
	select {
	case got := <-updates:
		if got.Revision != 2 || len(got.Projects) != 2 {
			t.Fatalf("watcher second doc = %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not receive second save")
	}
	loaded, found, err := kv.LoadPlatformConfig()
	if err != nil || !found || loaded.Revision != 2 || len(loaded.Projects) != 2 {
		t.Fatalf("LoadPlatformConfig = %+v found=%v err=%v", loaded, found, err)
	}

	// Concurrent saves must all land via optimistic concurrency.
	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d := loaded
			d.Projects = append([]settings.Project(nil), loaded.Projects...)
			d.Projects[0].Name = "writer-" + strconv.Itoa(i)
			if _, err := kv.SavePlatformConfig(d); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SavePlatformConfig: %v", err)
	}
	final, _, _ := kv.LoadPlatformConfig()
	if final.Revision != 2+writers {
		t.Fatalf("final revision = %d, want %d (no lost updates)", final.Revision, 2+writers)
	}

	// Watch after the key exists: a fresh watcher gets the current document.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	got2 := make(chan settings.Document, 1)
	if err := kv.WatchPlatformConfig(ctx2, func(doc settings.Document) { got2 <- doc }); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-got2:
		if got.Revision != final.Revision {
			t.Fatalf("initial watch doc revision = %d, want %d", got.Revision, final.Revision)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fresh watcher did not receive current value")
	}

	// SeedIfEmpty is control-side; verify a different prefix is isolated.
	kv2, err := OpenKV(nc, KVOptions{Prefix: prefix + "x"})
	if err != nil {
		t.Fatalf("OpenKV second prefix: %v", err)
	}
	if _, found, _ := kv2.LoadPlatformConfig(); found {
		t.Fatal("second prefix unexpectedly sees platform config")
	}
}

func TestKVProjectPlatformConfigExactRevisionIdempotent(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	doc7 := settings.Document{
		Revision: 7, UpdatedAt: "2026-12-26T00:00:00Z",
		Projects: []settings.Project{{ID: "demo", Name: "DB-authored"}},
	}
	if err := kv.ProjectPlatformConfig(doc7); err != nil {
		t.Fatalf("ProjectPlatformConfig create: %v", err)
	}
	got, found, err := kv.LoadPlatformConfig()
	if err != nil || !found || got.Revision != 7 || got.UpdatedAt != doc7.UpdatedAt || got.Projects[0].ID != "demo" {
		t.Fatalf("projected doc = %+v found=%v err=%v", got, found, err)
	}
	// Equal revision is an idempotent no-op.
	sameRev := doc7
	sameRev.Projects = []settings.Project{{ID: "ignored"}}
	if err := kv.ProjectPlatformConfig(sameRev); err != nil {
		t.Fatalf("ProjectPlatformConfig same revision: %v", err)
	}
	got, _, _ = kv.LoadPlatformConfig()
	if got.Projects[0].ID != "demo" {
		t.Fatalf("same revision should be a no-op, got %+v", got)
	}
	// A different revision (newer or stale) is overwritten with the exact DB
	// revision; ProjectPlatformConfig never allocates/increments revisions.
	doc8 := settings.Document{Revision: 8, Projects: []settings.Project{{ID: "next"}}}
	if err := kv.ProjectPlatformConfig(doc8); err != nil {
		t.Fatalf("ProjectPlatformConfig update: %v", err)
	}
	if got, _, _ := kv.LoadPlatformConfig(); got.Revision != 8 || got.Projects[0].ID != "next" {
		t.Fatalf("updated projection = %+v", got)
	}
	doc6 := settings.Document{Revision: 6, Projects: []settings.Project{{ID: "stale-kv-overwrite"}}}
	if err := kv.ProjectPlatformConfig(doc6); err != nil {
		t.Fatalf("ProjectPlatformConfig overwrite: %v", err)
	}
	if got, _, _ := kv.LoadPlatformConfig(); got.Revision != 6 || got.Projects[0].ID != "stale-kv-overwrite" {
		t.Fatalf("overwritten projection = %+v", got)
	}
}

func TestKVDeleteProjectState(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	for _, p := range []string{"demo", "demo2"} {
		key := "gitea/" + p + "/issue/1"
		if err := kv.PutResource(key, ResourceState{SessionID: "s-" + p}); err != nil {
			t.Fatal(err)
		}
		if _, err := kv.AddPending(kvTestEvent("pend-"+p, p, "issue", 1)); err != nil {
			t.Fatal(err)
		}
		if err := kv.MarkProcessed(p + ":del-" + p); err != nil {
			t.Fatal(err)
		}
		if err := kv.AddEvent(HookEvent{Project: p, Delivery: "ev-" + p, Status: "accepted"}); err != nil {
			t.Fatal(err)
		}
		if err := kv.AddReply(ReplyRecord{Project: p, Delivery: "del-" + p, Excerpt: "hi"}); err != nil {
			t.Fatal(err)
		}
	}

	n, err := kv.DeleteProjectState("demo")
	if err != nil {
		t.Fatalf("DeleteProjectState: %v", err)
	}
	// 1 resource + 1 pending + 1 delivery + 1 event + 1 reply
	if n != 5 {
		t.Fatalf("deleted keys = %d, want 5", n)
	}
	resources, _ := kv.Resources()
	if len(resources) != 1 || resources["gitea/demo2/issue/1"].SessionID != "s-demo2" {
		t.Fatalf("resources after delete = %+v", resources)
	}
	pending, _ := kv.PendingByKey()
	if len(pending) != 1 {
		t.Fatalf("pending after delete = %+v", pending)
	}
	if ok, _ := kv.IsProcessed("demo:del-demo"); ok {
		t.Fatal("demo processed marker still present")
	}
	if ok, _ := kv.IsProcessed("demo2:del-demo2"); !ok {
		t.Fatal("demo2 processed marker was deleted")
	}
	events, _ := kv.ListEvents(10)
	if len(events) != 1 || events[0].Project != "demo2" {
		t.Fatalf("events after delete = %+v", events)
	}
	replies, _ := kv.ListReplies(10)
	if len(replies) != 1 || replies[0].Project != "demo2" {
		t.Fatalf("replies after delete = %+v", replies)
	}
	if _, err := kv.DeleteProjectState("  "); err == nil {
		t.Fatal("expected error for empty project")
	}
}

func TestKVProcessedResultReplacesCoalescedPlaceholder(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	if err := kv.MarkProcessedByReason("d-placeholder", "worker-1", "coalesced"); err != nil {
		t.Fatal(err)
	}
	if err := kv.MarkProcessedResult(ProcessedDelivery{Delivery: "d-placeholder", WorkerID: "worker-1", Reason: "workflow_handled", PRNumber: 171}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := kv.GetProcessedDelivery("d-placeholder")
	if err != nil || !ok || rec.Reason != "workflow_handled" || rec.PRNumber != 171 {
		t.Fatalf("placeholder not replaced: %+v ok=%v err=%v", rec, ok, err)
	}
	// A real marker remains immutable.
	if err := kv.MarkProcessedResult(ProcessedDelivery{Delivery: "d-placeholder", Reason: "coalesced"}); err != nil {
		t.Fatal(err)
	}
	rec, _, _ = kv.GetProcessedDelivery("d-placeholder")
	if rec.Reason != "workflow_handled" || rec.PRNumber != 171 {
		t.Fatalf("real marker overwritten: %+v", rec)
	}
}

func TestKVHelpers(t *testing.T) {
	b64 := base64.RawURLEncoding.EncodeToString
	if got := processedKVKey("demo:d/1"); got != "demo."+b64([]byte("d/1")) {
		t.Fatalf("processedKVKey = %q", got)
	}
	if got := processedKVKey("nocolon"); got != "_."+b64([]byte("nocolon")) {
		t.Fatalf("processedKVKey no colon = %q", got)
	}
	if resourceKVKey("gitea/demo/issue/7") != "gitea.demo.issue.7" || keyFromResourceKV("gitea.demo.issue.7") != "gitea/demo/issue/7" {
		t.Fatal("resource key encoding mismatch")
	}
	if !isCASConflict(nats.ErrKeyExists) || isCASConflict(nil) {
		t.Fatal("isCASConflict basic cases")
	}
}
