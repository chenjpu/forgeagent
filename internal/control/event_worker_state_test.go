package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

type memBackendWithProcessed struct {
	*memBackend
	processed map[string]bool
}

func (m *memBackendWithProcessed) IsProcessed(delivery string) (bool, error) {
	return m.processed[delivery], nil
}

func TestListEventsAnnotatesWorkerRoutingState(t *testing.T) {
	mem := &memBackendWithProcessed{
		memBackend: newMemBackend(),
		processed:  map[string]bool{"zuoke:d-success": true},
	}
	mem.doc = settings.Document{
		Revision: 1,
		Projects: []settings.Project{
			{ID: "zuoke", GiteaURL: "https://git.example", Repo: "AI/zuoke"},
			{ID: "idle", GiteaURL: "https://git.example", Repo: "AI/idle"},
		},
		Workers: map[string]settings.WorkerSettings{
			"0002": {Projects: []string{"zuoke"}, Role: settings.AgentRoleCommitter},
		},
	}
	mem.hasDoc = true
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adminAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	for _, ev := range []state.HookEvent{
		{Time: "2026-12-28T08:00:00Z", Project: "zuoke", Delivery: "d-zuoke", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 21},
		{Time: "2026-12-28T08:00:01Z", Project: "idle", Delivery: "d-idle", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 1},
		{Time: "2026-12-28T08:00:02Z", Project: "zuoke", Delivery: "d-ignored", Event: "issues", Status: "ignored", Reason: "bot"},
		{Time: "2026-12-28T08:00:03Z", Project: "zuoke", Delivery: "d-dlq", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 21},
		{Time: "2026-12-28T08:00:04Z", Project: "zuoke", Delivery: "d-retry", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 21},
		{Time: "2026-12-28T08:00:05Z", Project: "zuoke", Delivery: "d-processing", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 22},
		{Time: "2026-12-28T08:00:06Z", Project: "zuoke", Delivery: "d-pending", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 23},
		{Time: "2026-12-28T08:00:07Z", Project: "zuoke", Delivery: "d-success", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 24},
		{Time: "2026-12-28T08:00:08Z", Project: "zuoke", Delivery: "d-queued", Event: "issue_comment", Status: "accepted", Domain: "issue", Number: 22},
	} {
		if err := mem.AddEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	mem.mu.Lock()
	pendingEvent := func(number int, delivery string, seq uint64) state.PendingEvent {
		return state.PendingEvent{
			Event: event.Event{
				Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
				Project: "zuoke", Repo: "AI/zuoke", Domain: event.DomainIssue, Number: number,
				Kind: "comment", Action: "created",
			},
			Seq: seq,
		}
	}
	mem.pending["gitea.zuoke.issue.22"] = []state.PendingEvent{
		// Deliberately unsorted: the server must pick the oldest Seq as active.
		pendingEvent(22, "d-queued", 2),
		pendingEvent(22, "d-processing", 1),
	}
	mem.pending["gitea.zuoke.issue.23"] = []state.PendingEvent{pendingEvent(23, "d-pending", 1)}
	mem.pending["gitea.zuoke.issue.24"] = []state.PendingEvent{pendingEvent(24, "d-success", 1)}
	mem.dlq["dlq-d-dlq"] = state.DLQRecord{
		ID: "dlq-d-dlq", Delivery: "d-dlq", Project: "zuoke",
		Error: "x509: certificate signed by unknown authority", Reason: "max_deliver_exceeded",
		FailedAt: "2026-12-28T08:01:00Z",
	}
	mem.workers = []state.WorkerStatus{{
		WorkerHeartbeat: state.WorkerHeartbeat{
			WorkerID: "0002", Projects: []string{"zuoke"},
			Summary: &state.WorkerSummary{
				ProcessingKeys: []string{"gitea/zuoke/issue/22", "gitea/zuoke/issue/24"},
				RecentErrors: []state.WorkerError{{
					Key: "gitea/zuoke/issue/21", Delivery: "d-retry", Error: "temporary network error",
					At: "2026-12-28T08:01:05Z",
				}},
			},
		},
		Online:   true,
		LastSeen: time.Now().UTC().Format(time.RFC3339),
	}}
	mem.mu.Unlock()

	type eventView struct {
		Delivery          string `json:"delivery"`
		Status            string `json:"status"`
		WorkerState       string `json:"workerState"`
		ProcessingState   string `json:"processingState"`
		WorkerError       string `json:"workerError"`
		WorkerErrorAt     string `json:"workerErrorAt"`
		WorkerErrorSource string `json:"workerErrorSource"`
		URL               string `json:"url"`
	}
	listStates := func() map[string]eventView {
		t.Helper()
		resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.EventService/ListEvents", adminAuth, map[string]any{"limit": 10})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("list events = %d %s", resp.StatusCode, body)
		}
		var out struct {
			Events []eventView `json:"events"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode events %s: %v", body, err)
		}
		events := map[string]eventView{}
		for _, ev := range out.Events {
			events[ev.Delivery] = ev
		}
		return events
	}

	events := listStates()
	if events["d-zuoke"].WorkerState != "online" || events["d-idle"].WorkerState != "unassigned" || events["d-ignored"].WorkerState != "" {
		t.Fatalf("online routing states = %+v", events)
	}
	if ev := events["d-dlq"]; ev.WorkerError != "x509: certificate signed by unknown authority" ||
		ev.WorkerErrorSource != "dlq" || ev.WorkerErrorAt != "2026-12-28T08:01:00Z" {
		t.Fatalf("dlq error annotation = %+v", ev)
	}
	if ev := events["d-retry"]; ev.WorkerError != "temporary network error" ||
		ev.WorkerErrorSource != "worker" || ev.WorkerErrorAt != "2026-12-28T08:01:05Z" {
		t.Fatalf("worker error annotation = %+v", ev)
	}
	if events["d-dlq"].ProcessingState != "error" || events["d-retry"].ProcessingState != "error" ||
		events["d-processing"].ProcessingState != "processing" || events["d-queued"].ProcessingState != "queued" ||
		events["d-pending"].ProcessingState != "queued" || events["d-success"].ProcessingState != "success" ||
		events["d-zuoke"].ProcessingState != "queued" || events["d-idle"].ProcessingState != "unassigned" ||
		events["d-ignored"].ProcessingState != "" {
		t.Fatalf("processing states = %+v", events)
	}
	if events["d-zuoke"].URL != "https://git.example/AI/zuoke/issues/21" ||
		events["d-idle"].URL != "https://git.example/AI/idle/issues/1" {
		t.Fatalf("resource urls = %+v", events)
	}

	// Assigned worker offline => offline.
	mem.mu.Lock()
	mem.workers = nil
	mem.mu.Unlock()
	events = listStates()
	if events["d-zuoke"].WorkerState != "offline" || events["d-idle"].WorkerState != "unassigned" {
		t.Fatalf("offline routing states = %+v", events)
	}

	// No assignment at all => unassigned.
	mem.mu.Lock()
	mem.doc.Workers = nil
	mem.mu.Unlock()
	events = listStates()
	if events["d-zuoke"].WorkerState != "unassigned" {
		t.Fatalf("unassigned routing states = %+v", events)
	}
}
