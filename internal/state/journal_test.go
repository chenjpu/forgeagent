package state

import (
	"context"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

func TestJournalInflightAndDLQLifecycle(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{
		Prefix:      prefix,
		InflightTTL: 3 * time.Hour,
		DLQTTL:      2 * time.Hour,
	})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	// All buckets exist with the configured TTLs for the new journals/accounts.
	for _, tc := range []struct {
		bucket string
		ttl    time.Duration
	}{
		{prefix + "_inflight", 3 * time.Hour},
		{prefix + "_dlq", 2 * time.Hour},
		{prefix + "_users", 0},
		{prefix + "_sessions", 7 * 24 * time.Hour},
		{prefix + "_agents", 0},
	} {
		st, err := js.KeyValue(tc.bucket)
		if err != nil {
			t.Fatalf("bucket %s missing: %v", tc.bucket, err)
		}
		status, err := st.Status()
		if err != nil {
			t.Fatalf("bucket %s status: %v", tc.bucket, err)
		}
		if got := status.TTL(); got != tc.ttl {
			t.Fatalf("bucket %s TTL = %s, want %s", tc.bucket, got, tc.ttl)
		}
	}

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	bFuture := kvTestEvent("future-1", "demo", event.DomainIssue, 1)
	bExpired := kvTestEvent("expired-1", "demo", event.DomainIssue, 2)
	bExpired2 := kvTestEvent("expired-2", "other", event.DomainPR, 3)

	if err := kv.PutInflight(InflightRecord{
		Event: bFuture, Subject: "evt.forgeagent.gitea.demo.issue.1.comment.created",
		PublishedAt: now.Format(time.RFC3339Nano),
		ExpiresAt:   now.Add(time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("PutInflight future: %v", err)
	}
	if err := kv.PutInflight(InflightRecord{
		Event: bExpired, Subject: "evt.forgeagent.gitea.demo.issue.2.comment.created",
		PublishedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano),
		ExpiresAt:   now.Add(-time.Minute).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("PutInflight expired: %v", err)
	}
	if err := kv.PutInflight(InflightRecord{
		Event: bExpired2, Subject: "evt.forgeagent.gitea.other.pr.3.comment.created",
		PublishedAt: now.Add(-3 * time.Hour).Format(time.RFC3339Nano),
		ExpiresAt:   now.Add(-2 * time.Minute).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("PutInflight expired2: %v", err)
	}
	// Replacing an inflight record is idempotent per project/delivery.
	if err := kv.PutInflight(InflightRecord{
		Event: bExpired2, Subject: "evt.forgeagent.gitea.other.pr.3.comment.created",
		PublishedAt: now.Add(-3 * time.Hour).Format(time.RFC3339Nano),
		ExpiresAt:   now.Add(-2 * time.Minute).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("PutInflight replace: %v", err)
	}

	expired, err := kv.ExpiredInflight(now, 10)
	if err != nil {
		t.Fatalf("ExpiredInflight: %v", err)
	}
	if len(expired) != 2 || expired[0].Event.Delivery != "expired-2" || expired[1].Event.Delivery != "expired-1" {
		t.Fatalf("expired order = %+v", expired)
	}
	if expired, _ := kv.ExpiredInflight(now, 1); len(expired) != 1 || expired[0].Event.Delivery != "expired-2" {
		t.Fatalf("ExpiredInflight limit = %+v", expired)
	}

	// DeleteInflight removes only the requested delivery and tolerates repeats.
	if err := kv.DeleteInflight("demo", "future-1"); err != nil {
		t.Fatalf("DeleteInflight: %v", err)
	}
	if err := kv.DeleteInflight("demo", "future-1"); err != nil {
		t.Fatalf("DeleteInflight repeat: %v", err)
	}
	expired, _ = kv.ExpiredInflight(now, 10)
	if len(expired) != 2 {
		t.Fatalf("expired after delete = %+v", expired)
	}

	// DLQ: AddDLQ derives display fields and is idempotent per project/delivery.
	rec := DLQRecord{
		Reason: "max_deliver_exceeded", Error: "boom", Event: bExpired,
		FailedAt: "2026-12-25T11:00:00Z",
	}
	added, err := kv.AddDLQ(rec)
	if err != nil {
		t.Fatalf("AddDLQ: %v", err)
	}
	if added.ID != DLQKey("demo", "expired-1") || added.Project != "demo" || added.Delivery != "expired-1" ||
		added.Key != bExpired.Key() || added.Domain != event.DomainIssue || added.Number != 2 ||
		added.Kind != "comment" || added.Action != "created" {
		t.Fatalf("AddDLQ enriched = %+v", added)
	}
	dup, err := kv.AddDLQ(DLQRecord{
		Reason: "ttl_expired", Error: "later", Event: bExpired,
		FailedAt: "2026-12-25T11:30:00Z",
	})
	if err != nil {
		t.Fatalf("AddDLQ duplicate: %v", err)
	}
	if dup.Reason != "max_deliver_exceeded" || dup.Error != "boom" || dup.FailedAt != "2026-12-25T11:00:00Z" {
		t.Fatalf("AddDLQ must preserve the first record, got %+v", dup)
	}

	rec2, err := kv.AddDLQ(DLQRecord{
		Reason: "ttl_expired", Error: "ttl", Event: bExpired2,
		FailedAt: "2026-12-25T11:10:00Z",
	})
	if err != nil {
		t.Fatalf("AddDLQ second: %v", err)
	}
	list, err := kv.ListDLQ(10)
	if err != nil {
		t.Fatalf("ListDLQ: %v", err)
	}
	if len(list) != 2 || list[0].ID != rec2.ID || list[1].ID != added.ID {
		t.Fatalf("ListDLQ order = %+v", list)
	}
	if list, _ := kv.ListDLQ(1); len(list) != 1 || list[0].ID != rec2.ID {
		t.Fatalf("ListDLQ limit = %+v", list)
	}
	got, ok, err := kv.GetDLQ(rec2.ID)
	if err != nil || !ok || got.Delivery != "expired-2" || got.Reason != "ttl_expired" {
		t.Fatalf("GetDLQ = %+v ok=%v err=%v", got, ok, err)
	}
	if _, ok, err := kv.GetDLQ("missing"); err != nil || ok {
		t.Fatalf("GetDLQ missing = ok:%v err:%v", ok, err)
	}
	if err := kv.DeleteDLQ(rec2.ID); err != nil {
		t.Fatalf("DeleteDLQ: %v", err)
	}
	if err := kv.DeleteDLQ(rec2.ID); err != nil {
		t.Fatalf("DeleteDLQ repeat: %v", err)
	}
	if _, ok, _ := kv.GetDLQ(rec2.ID); ok {
		t.Fatal("deleted DLQ record still present")
	}
	// Deleting an inflight entry that does not exist is a no-op.
	if err := kv.DeleteInflight("", ""); err != nil {
		t.Fatalf("DeleteInflight empty: %v", err)
	}

	// DeleteProjectState also purges inflight and DLQ records for the project.
	if err := kv.PutInflight(InflightRecord{Event: bFuture, ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.AddDLQ(DLQRecord{Reason: "ttl_expired", Event: bFuture}); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.DeleteProjectState("demo"); err != nil {
		t.Fatalf("DeleteProjectState: %v", err)
	}
	expired, _ = kv.ExpiredInflight(now.Add(2*time.Hour), 10)
	for _, rec := range expired {
		if rec.Event.Project == "demo" {
			t.Fatalf("demo inflight survived project purge: %+v", expired)
		}
	}
	list, _ = kv.ListDLQ(10)
	if len(list) != 0 {
		t.Fatalf("dlq survived project purge: %+v", list)
	}
}

func TestSweepExpiredEventsDeadLettersUnprocessed(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	expiredAt := now.Add(-time.Second).Format(time.RFC3339Nano)

	bTTL := kvTestEvent("ttl-1", "demo", event.DomainIssue, 10)
	if _, err := kv.AddPending(bTTL); err != nil {
		t.Fatal(err)
	}
	if err := kv.PutInflight(InflightRecord{
		Event: bTTL, Subject: "evt.forgeagent.gitea.demo.issue.10.comment.created",
		PublishedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), ExpiresAt: expiredAt,
	}); err != nil {
		t.Fatal(err)
	}

	// Already processed: just cleaned up, no dead letter.
	bDone := kvTestEvent("done-1", "demo", event.DomainIssue, 11)
	if err := kv.MarkProcessed("demo:done-1"); err != nil {
		t.Fatal(err)
	}
	if err := kv.PutInflight(InflightRecord{
		Event: bDone, Subject: "evt.forgeagent.gitea.demo.issue.11.comment.created",
		PublishedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), ExpiresAt: expiredAt,
	}); err != nil {
		t.Fatal(err)
	}

	// Not yet expired at now: stays in journal.
	bFresh := kvTestEvent("fresh-1", "demo", event.DomainIssue, 12)
	if err := kv.PutInflight(InflightRecord{
		Event: bFresh, Subject: "evt.forgeagent.gitea.demo.issue.12.comment.created",
		PublishedAt: now.Format(time.RFC3339Nano),
		ExpiresAt:   now.Add(time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}

	removed, dead, err := kv.SweepExpiredEvents(now, 100)
	if err != nil {
		t.Fatalf("SweepExpiredEvents: %v", err)
	}
	if removed != 2 || dead != 1 {
		t.Fatalf("sweep removed=%d dead=%d, want 2/1", removed, dead)
	}
	dlqList, err := kv.ListDLQ(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dlqList) != 1 {
		t.Fatalf("dlq = %+v", dlqList)
	}
	rec := dlqList[0]
	if rec.Project != "demo" || rec.Delivery != "ttl-1" || rec.Reason != "ttl_expired" ||
		rec.Error == "" || rec.Event.Delivery != "ttl-1" || rec.Subject == "" ||
		rec.Key != bTTL.Key() || rec.Domain != event.DomainIssue || rec.Number != 10 {
		t.Fatalf("ttl dead letter = %+v", rec)
	}
	// Pending outbox was cleared for the dead-lettered event.
	byKey, _ := kv.PendingByKey()
	if len(byKey) != 0 {
		t.Fatalf("pending after sweep = %+v", byKey)
	}
	// Only the fresh inflight entry remains.
	expired, _ := kv.ExpiredInflight(now.Add(2*time.Hour), 10)
	if len(expired) != 1 || expired[0].Event.Delivery != "fresh-1" {
		t.Fatalf("remaining inflight = %+v", expired)
	}

	// A processed delivery with a stale dead letter (sweep/worker race) has the
	// stale dead letter removed on the next sweep, and the already-removed
	// ttl dead letter is not duplicated for processed deliveries.
	staleEvent := kvTestEvent("stale-1", "demo", event.DomainIssue, 13)
	if _, err := kv.AddDLQ(DLQRecord{Reason: "ttl_expired", Event: staleEvent}); err != nil {
		t.Fatal(err)
	}
	if err := kv.MarkProcessed("demo:stale-1"); err != nil {
		t.Fatal(err)
	}
	if err := kv.PutInflight(InflightRecord{
		Event: staleEvent, ExpiresAt: expiredAt,
	}); err != nil {
		t.Fatal(err)
	}
	removed, dead, err = kv.SweepExpiredEvents(now, 100)
	if err != nil || removed != 1 || dead != 0 {
		t.Fatalf("stale sweep removed=%d dead=%d err=%v, want 1/0", removed, dead, err)
	}
	if _, ok, _ := kv.GetDLQ(DLQKey("demo", "stale-1")); ok {
		t.Fatal("stale dlq record for processed delivery was not cleaned up")
	}
	if _, ok, _ := kv.GetDLQ(DLQKey("demo", "ttl-1")); !ok {
		t.Fatal("existing ttl dead letter disappeared")
	}
}

func TestRunEventSweeperMovesExpiredToDLQ(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	b := kvTestEvent("sweep-1", "demo", event.DomainIssue, 20)
	if err := kv.PutInflight(InflightRecord{
		Event: b, ExpiresAt: time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		kv.RunEventSweeper(ctx, 10*time.Millisecond, t.Logf)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	id := DLQKey("demo", "sweep-1")
	deadline := time.Now().Add(3 * time.Second)
	for {
		if rec, ok, err := kv.GetDLQ(id); err == nil && ok {
			if rec.Reason != "ttl_expired" {
				t.Fatalf("sweeper dlq = %+v", rec)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sweeper did not move expired event to DLQ")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunEventSweeper did not stop after cancel")
	}
}
