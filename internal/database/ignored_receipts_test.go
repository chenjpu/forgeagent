package database

import (
	"errors"
	"testing"
	"time"
)

func TestIgnoredReceiptsLifecycleAndPrune(t *testing.T) {
	st := openTestSQLite(t)
	t0 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	rec := IgnoredReceipt{
		ProjectID: "demo", Delivery: "paused-1", Event: "issue_comment",
		Domain: "issue", Number: 12, Kind: "comment", Action: "created", Actor: "alice",
		URL:        "https://git.example/o/r/issues/12#issuecomment-5",
		ReasonCode: "project_paused", ReceivedAt: t0, Status: "pending",
	}
	if err := st.UpsertIgnoredReceipt(rec); err != nil {
		t.Fatalf("UpsertIgnoredReceipt: %v", err)
	}
	// Idempotent upsert keeps lifecycle state.
	if err := st.UpsertIgnoredReceipt(rec); err != nil {
		t.Fatalf("second UpsertIgnoredReceipt: %v", err)
	}
	rows, err := st.ListIgnoredReceipts("demo", 10)
	if err != nil || len(rows) != 1 || rows[0].Status != "pending" || rows[0].Number != 12 || rows[0].Actor != "alice" {
		t.Fatalf("ListIgnoredReceipts = %+v err=%v", rows, err)
	}
	got, found, err := st.GetIgnoredReceipt("demo", "paused-1")
	if err != nil || !found || got.ReasonCode != "project_paused" {
		t.Fatalf("GetIgnoredReceipt = %+v found=%v err=%v", got, found, err)
	}

	t1 := t0.Add(time.Minute)
	marked, err := st.MarkIgnoredReceiptRedelivered("demo", "paused-1", "redeliver-1", "operator", t1)
	if err != nil || marked.Status != "redelivered" || marked.RedeliveredDelivery != "redeliver-1" ||
		marked.RedeliveredBy != "operator" || marked.RedeliveredAt == nil {
		t.Fatalf("MarkIgnoredReceiptRedelivered = %+v err=%v", marked, err)
	}
	if _, err := st.MarkIgnoredReceiptRedelivered("demo", "paused-1", "redeliver-2", "operator", t1); !errors.Is(err, ErrIgnoredReceiptHandled) {
		t.Fatalf("second redeliver err=%v want ErrIgnoredReceiptHandled", err)
	}
	// Re-observing the ignored audit entry must not reset redelivered status.
	if err := st.UpsertIgnoredReceipt(rec); err != nil {
		t.Fatalf("upsert after redelivery: %v", err)
	}
	got, _, _ = st.GetIgnoredReceipt("demo", "paused-1")
	if got.Status != "redelivered" || got.RedeliveredDelivery != "redeliver-1" {
		t.Fatalf("status reset after upsert: %+v", got)
	}

	// Prune removes receipts older than the cutoff.
	if n, err := st.PruneIgnoredReceipts(t0.Add(-time.Second)); err != nil || n != 0 {
		t.Fatalf("prune before retention n=%d err=%v", n, err)
	}
	if n, err := st.PruneIgnoredReceipts(t0.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("prune expired n=%d err=%v", n, err)
	}
	if _, found, _ := st.GetIgnoredReceipt("demo", "paused-1"); found {
		t.Fatal("expired ignored receipt should be pruned")
	}
}
