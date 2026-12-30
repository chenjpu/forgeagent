package control

import (
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

func TestAttachEventWorkersFromProcessedPendingAndReplies(t *testing.T) {
	mem := newMemBackend()
	now := time.Now().UTC().Format(time.RFC3339)
	mem.processed["demo:d-proc"] = state.ProcessedDelivery{Delivery: "demo:d-proc", WorkerID: "worker-proc"}
	mem.replies = []state.ReplyRecord{{Project: "demo", Delivery: "d-reply", WorkerID: "worker-reply"}}
	mem.workers = []state.WorkerStatus{
		{
			WorkerHeartbeat: state.WorkerHeartbeat{
				WorkerID: "worker-other-project", Projects: []string{"other"},
				Summary: &state.WorkerSummary{
					Pending: []state.PendingSummary{{Key: "gitea/demo/issue/1", Deliveries: []string{"d-pending"}}},
				},
			},
			Online:   true,
			LastSeen: now,
		},
		{
			WorkerHeartbeat: state.WorkerHeartbeat{
				WorkerID: "worker-pending",
				Summary: &state.WorkerSummary{
					Pending: []state.PendingSummary{{Key: "gitea/demo/issue/1", Deliveries: []string{"d-pending"}}},
				},
			},
			Online:   true,
			LastSeen: now,
		},
	}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := srv.attachEventWorkers([]state.HookEvent{
		{Status: "accepted", Project: "demo", Delivery: "d-proc", Domain: "issue", Number: 1},
		{Status: "accepted", Project: "demo", Delivery: "d-reply", Domain: "issue", Number: 1},
		{Status: "accepted", Project: "demo", Delivery: "d-pending", Domain: "issue", Number: 1},
		{Status: "accepted", Project: "demo", Delivery: "d-unknown", Domain: "issue", Number: 1},
		{Status: "ignored", Project: "demo", Delivery: "d-proc", Domain: "issue", Number: 1},
	})
	want := []string{"worker-proc", "worker-reply", "worker-pending", "", ""}
	for i, ev := range events {
		if ev.WorkerID != want[i] {
			t.Fatalf("event %d (%s) worker=%q, want %q", i, ev.Delivery, ev.WorkerID, want[i])
		}
	}
}
