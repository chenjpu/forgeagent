package worker

import (
	"fmt"
	"testing"

	"github.com/chenjpu/forgeagent/internal/event"
)

func TestRecentWorkerErrorsAreBoundedNewestFirstAndCleared(t *testing.T) {
	sup := newHeartbeatTestSupervisor(t, "", "http://relay.invalid", nil)
	for i := 0; i < maxRecentWorkerErrors+2; i++ {
		b := event.Event{
			Schema: event.SchemaV1, Delivery: fmt.Sprintf("delivery-%d", i),
			Provider: event.ProviderGitea, Project: "demo", Repo: "o/r",
			Domain: event.DomainIssue, Number: i + 1, Kind: "comment", Action: "created",
		}
		sup.recordRecentError(b, fmt.Errorf("processing error %d", i))
	}
	summary := sup.snapshotSummary()
	if len(summary.RecentErrors) != maxRecentWorkerErrors {
		t.Fatalf("recent errors = %d, want %d", len(summary.RecentErrors), maxRecentWorkerErrors)
	}
	if summary.RecentErrors[0].Delivery != "delivery-6" ||
		summary.RecentErrors[0].Error != "processing error 6" ||
		summary.RecentErrors[0].Key != "gitea/demo/issue/7" {
		t.Fatalf("newest recent error = %+v", summary.RecentErrors[0])
	}
	if summary.RecentErrors[len(summary.RecentErrors)-1].Delivery != "delivery-2" {
		t.Fatalf("oldest retained error = %+v", summary.RecentErrors[len(summary.RecentErrors)-1])
	}

	b := event.Event{
		Schema: event.SchemaV1, Delivery: "delivery-6", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 1, Kind: "comment", Action: "created",
	}
	sup.clearRecentError(b)
	summary = sup.snapshotSummary()
	if len(summary.RecentErrors) != maxRecentWorkerErrors-1 {
		t.Fatalf("recent errors after clear = %+v", summary.RecentErrors)
	}
	for _, entry := range summary.RecentErrors {
		if entry.Delivery == "delivery-6" {
			t.Fatalf("cleared delivery still present: %+v", summary.RecentErrors)
		}
	}
}


func TestRecentWorkerErrorClearedBySameResourceSuccess(t *testing.T) {
	sup := newHeartbeatTestSupervisor(t, "", "http://relay.invalid", nil)
	failed := event.Event{
		Schema: event.SchemaV1, Delivery: "old-failed", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 34, Kind: "assign", Action: "assigned",
	}
	fixed := event.Event{
		Schema: event.SchemaV1, Delivery: "new-replay", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 34, Kind: "assign", Action: "assigned",
	}
	sup.recordRecentError(failed, fmt.Errorf("circuit open"))
	if len(sup.snapshotSummary().RecentErrors) != 1 {
		t.Fatal("expected recent error")
	}
	sup.clearRecentError(fixed)
	if got := sup.snapshotSummary().RecentErrors; len(got) != 0 {
		t.Fatalf("same-resource success did not clear stale error: %+v", got)
	}
}
