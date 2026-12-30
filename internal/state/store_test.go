package state

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

func testEvent(delivery string) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: "demo", RepoID: 1, Repo: "o/r", Domain: event.DomainIssue,
		Number: 7, Kind: "comment", Action: "created",
	}
}

func TestStorePersistenceAndPending(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	st, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	n := 0
	st.now = func() time.Time { n++; return base.Add(time.Duration(n) * time.Second) }

	if _, err := st.AddPending(testEvent("d1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPending(testEvent("d2")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPending(testEvent("d3")); err != nil {
		t.Fatal(err)
	}
	if err := st.PutResource("gitea/demo/issue/7", ResourceState{SessionID: "ses_1", LastCommentID: 42}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkProcessed("d0"); err != nil {
		t.Fatal(err)
	}

	// Reload from disk.
	st2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := st2.Resource("gitea/demo/issue/7")
	if !ok || rec.SessionID != "ses_1" || rec.LastCommentID != 42 {
		t.Fatalf("resource not persisted: %+v ok=%v", rec, ok)
	}
	if !st2.IsProcessed("d0") {
		t.Fatal("processed delivery not persisted")
	}
	all := st2.PendingAll()
	if len(all) != 3 || all[0].Event.Delivery != "d1" || all[2].Event.Delivery != "d3" {
		t.Fatalf("pending order wrong: %+v", all)
	}

	// Coalesced pending up to d3 must clear d1,d2,d3 for that key.
	if err := st2.ClearPendingUpTo("gitea/demo/issue/7", "d3"); err != nil {
		t.Fatal(err)
	}
	if st2.PendingCount() != 0 {
		t.Fatalf("pending count = %d, want 0", st2.PendingCount())
	}

	// Clearing up to an earlier delivery only removes that prefix.
	st2.now = func() time.Time { return base.Add(time.Minute) }
	_, _ = st2.AddPending(testEvent("a1"))
	_, _ = st2.AddPending(testEvent("a2"))
	_ = st2.ClearPendingUpTo("gitea/demo/issue/7", "a1")
	all = st2.PendingAll()
	if len(all) != 1 || all[0].Event.Delivery != "a2" {
		t.Fatalf("pending after a1 clear: %+v", all)
	}
	_ = st2.RemovePending("gitea/demo/issue/7", "a2")
	if st2.PendingCount() != 0 {
		t.Fatal("expected empty pending")
	}
}

func TestStoreProcessedResultReplacesCoalescedPlaceholder(t *testing.T) {
	st, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkProcessedByReason("d-placeholder", "worker-1", "coalesced"); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkProcessedResult(ProcessedDelivery{Delivery: "d-placeholder", WorkerID: "worker-1", Reason: "workflow_handled", PRNumber: 171}); err != nil {
		t.Fatal(err)
	}
	rec, ok := st.GetProcessedDelivery("d-placeholder")
	if !ok || rec.Reason != "workflow_handled" || rec.PRNumber != 171 {
		t.Fatalf("placeholder not replaced: %+v ok=%v", rec, ok)
	}
	// A real marker remains immutable on later retries/coalesced placeholders.
	if err := st.MarkProcessedResult(ProcessedDelivery{Delivery: "d-placeholder", Reason: "coalesced"}); err != nil {
		t.Fatal(err)
	}
	rec, _ = st.GetProcessedDelivery("d-placeholder")
	if rec.Reason != "workflow_handled" || rec.PRNumber != 171 {
		t.Fatalf("real marker overwritten: %+v", rec)
	}
}

func TestStoreInMemoryNoPath(t *testing.T) {
	st, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPending(testEvent("x")); err != nil {
		t.Fatal(err)
	}
	if st.PendingCount() != 1 {
		t.Fatal("expected one pending")
	}
}
