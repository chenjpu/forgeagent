package database

import (
	"errors"
	"testing"
	"time"
)

func TestDeliveryHistoryAppendOnlyAttemptsAndReplayCount(t *testing.T) {
	st := openTestSQLite(t)
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Second)
	t2 := t0.Add(30 * time.Second)
	t3 := t0.Add(45 * time.Second)

	root := DeliveryRecord{
		ProjectID: "demo", Delivery: "del-1", Repo: "o/r", Domain: "issue", Number: 7,
		Kind: "comment", Action: "created", Actor: "alice",
		URL: "https://git.example/o/r/issues/7#issuecomment-55", ReceivedAt: t0,
	}
	if err := st.UpsertDeliveryAttempt(root, DeliveryAttempt{
		AttemptDelivery: "del-1", Trigger: "initial", Status: "success",
		WorkerID: "0001", SessionID: "s1", StartedAt: &t0, FinishedAt: &t1,
		DurationMS: 5000, ReplyCommentID: 101, ReplyAction: "created",
	}); err != nil {
		t.Fatalf("upsert initial: %v", err)
	}
	rec, attempts, found, err := st.GetDelivery("demo", "del-1")
	if err != nil || !found {
		t.Fatalf("GetDelivery found=%v err=%v", found, err)
	}
	if rec.ReplayCount != 0 || rec.LatestStatus != "success" || rec.LatestWorkerID != "0001" ||
		rec.CurrentReplyCommentID != 101 || rec.OriginalReplyCommentID != 101 || len(attempts) != 1 {
		t.Fatalf("initial history = %+v attempts=%+v", rec, attempts)
	}

	// Queue a replay attempt before the replay event runs.
	replayRoot := root
	replayRoot.ReceivedAt = t2
	if err := st.RecordReplayQueued(replayRoot, DeliveryAttempt{
		AttemptDelivery: "replay-1", Trigger: "manual_replay", RequestedBy: "operator",
		RequestedAt: &t2, Status: "queued",
	}); err != nil {
		t.Fatalf("record replay queued: %v", err)
	}
	rec, attempts, _, _ = st.GetDelivery("demo", "del-1")
	if rec.ReplayCount != 1 || !rec.ReplayInProgress || rec.LatestStatus != "success" ||
		rec.CurrentReplyCommentID != 101 || len(attempts) != 2 || attempts[1].AttemptNo != 2 {
		t.Fatalf("after queued replay = %+v attempts=%+v", rec, attempts)
	}
	// A concurrent replay is rejected while one is queued.
	dup := DeliveryAttempt{AttemptDelivery: "replay-2", Trigger: "manual_replay", Status: "queued"}
	if err := st.RecordReplayQueued(replayRoot, dup); !errors.Is(err, ErrDeliveryReplayInProgress) {
		t.Fatalf("concurrent replay err=%v want ErrDeliveryReplayInProgress", err)
	}

	// Finalize replay #2 as success editing the same comment.
	if err := st.UpsertDeliveryAttempt(root, DeliveryAttempt{
		AttemptDelivery: "replay-1", Trigger: "manual_replay", Status: "success",
		WorkerID: "0002", SessionID: "s2", StartedAt: &t2, FinishedAt: &t3,
		DurationMS: 15000, ReplyCommentID: 101, ReplyAction: "edited",
	}); err != nil {
		t.Fatalf("finalize replay: %v", err)
	}
	rec, attempts, _, _ = st.GetDelivery("demo", "del-1")
	if rec.ReplayCount != 1 || rec.ReplayInProgress || rec.LatestAttemptNo != 2 ||
		rec.LatestStatus != "success" || rec.LatestWorkerID != "0002" ||
		rec.LatestSessionID != "s2" || rec.CurrentReplyCommentID != 101 || len(attempts) != 2 {
		t.Fatalf("after replay finalize = %+v attempts=%+v", rec, attempts)
	}
	if attempts[0].WorkerID != "0001" || attempts[0].ReplyAction != "created" ||
		attempts[1].WorkerID != "0002" || attempts[1].ReplyAction != "edited" {
		t.Fatalf("attempt snapshots overwritten: %+v", attempts)
	}
	// Immutable terminal attempt cannot be overwritten by a projector retry.
	if err := st.UpsertDeliveryAttempt(root, DeliveryAttempt{
		AttemptDelivery: "del-1", Trigger: "initial", Status: "failed", WorkerID: "9999",
	}); err != nil {
		t.Fatalf("idempotent upsert: %v", err)
	}
	_, attempts, _, _ = st.GetDelivery("demo", "del-1")
	if attempts[0].Status != "success" || attempts[0].WorkerID != "0001" {
		t.Fatalf("terminal snapshot mutated: %+v", attempts[0])
	}

	// Second replay fails after replacing the comment is not allowed to erase
	// the prior successful comment mapping or attempt #2 snapshot.
	t4 := t3.Add(time.Second)
	if err := st.RecordReplayQueued(replayRoot, DeliveryAttempt{
		AttemptDelivery: "replay-3", Trigger: "manual_replay", RequestedBy: "operator",
		RequestedAt: &t4, Status: "queued",
	}); err != nil {
		t.Fatalf("record replay 3: %v", err)
	}
	if err := st.UpsertDeliveryAttempt(root, DeliveryAttempt{
		AttemptDelivery: "replay-3", Trigger: "manual_replay", Status: "failed",
		WorkerID: "0002", StartedAt: &t4, FinishedAt: &t4, ErrorCode: "timeout",
	}); err != nil {
		t.Fatalf("finalize failed replay: %v", err)
	}
	rec, attempts, _, _ = st.GetDelivery("demo", "del-1")
	if rec.ReplayCount != 2 || rec.ReplayInProgress || rec.LatestAttemptNo != 3 ||
		rec.LatestStatus != "failed" || rec.CurrentReplyCommentID != 101 || len(attempts) != 3 {
		t.Fatalf("after failed replay = %+v attempts=%+v", rec, attempts)
	}
	if attempts[1].Status != "success" || attempts[2].Status != "failed" || attempts[2].ErrorCode != "timeout" {
		t.Fatalf("attempt history lost: %+v", attempts)
	}

	// List filter and reply lookup.
	rows, err := st.ListDeliveries(DeliveryFilter{Project: "demo", Status: "failed", WorkerID: "0002"}, 10)
	if err != nil || len(rows) != 1 || rows[0].Delivery != "del-1" {
		t.Fatalf("ListDeliveries = %+v err=%v", rows, err)
	}
	commentID, ok, err := st.FindDeliveryReplyComment("del-1")
	if err != nil || !ok || commentID != 101 {
		t.Fatalf("FindDeliveryReplyComment = %d %v %v", commentID, ok, err)
	}
}


func TestIssuePRLinksUpsertStateAndList(t *testing.T) {
	st := openTestSQLite(t)
	rec := IssuePRLink{
		ProjectID: "demo", IssueNumber: 102, PRNumber: 120,
		PRURL: "https://git.example/o/r/pulls/120", Relation: "refs",
		PRState: "open", Source: "pr_body", Delivery: "del-1",
	}
	if err := st.UpsertIssuePRLink(rec); err != nil {
		t.Fatalf("upsert link: %v", err)
	}
	rec.Relation = "closes"
	rec.Source = "implementation"
	rec.Delivery = "del-2"
	if err := st.UpsertIssuePRLink(rec); err != nil {
		t.Fatalf("upsert link again: %v", err)
	}
	links, err := st.ListIssuePRLinks("demo", 102, 0, 10)
	if err != nil || len(links) != 1 {
		t.Fatalf("ListIssuePRLinks = %+v err=%v", links, err)
	}
	if links[0].Relation != "closes" || links[0].Source != "implementation" || links[0].Delivery != "del-2" || links[0].PRState != "open" {
		t.Fatalf("link after upsert = %+v", links[0])
	}
	if err := st.UpdateIssuePRState("demo", 120, "closed"); err != nil {
		t.Fatalf("UpdateIssuePRState: %v", err)
	}
	links, err = st.ListIssuePRLinks("demo", 0, 120, 10)
	if err != nil || len(links) != 1 || links[0].PRState != "closed" {
		t.Fatalf("link after state update = %+v err=%v", links, err)
	}
}
