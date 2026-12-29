package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

type memLeaseBackend struct {
	*memBackend
	leases []state.ProjectLeaseRecord
}

func (m *memLeaseBackend) ListProjectLeases() ([]state.ProjectLeaseRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]state.ProjectLeaseRecord(nil), m.leases...), nil
}

func (m *memLeaseBackend) ForceReleaseProjectLease(projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.leases[:0]
	for _, rec := range m.leases {
		if rec.ProjectID != projectID {
			kept = append(kept, rec)
		}
	}
	m.leases = kept
	return nil
}

func TestProjectPrimaryStandbyConfigRoundTrip(t *testing.T) {
	mem := newMemBackend()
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
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", adminAuth, map[string]any{
		"project": map[string]any{
			"id": "demo", "giteaUrl": "https://git.example.com", "repo": "o/r",
			"token": "t", "webhookSecret": "s",
			"primaryWorker": "0001", "standbyWorkers": []string{"0002"},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PutProject = %d %s", resp.StatusCode, body)
	}
	var out struct {
		Project struct {
			PrimaryWorker  string   `json:"primaryWorker"`
			StandbyWorkers []string `json:"standbyWorkers"`
		} `json:"project"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode project %s: %v", body, err)
	}
	if out.Project.PrimaryWorker != "0001" || len(out.Project.StandbyWorkers) != 1 ||
		out.Project.StandbyWorkers[0] != "0002" {
		t.Fatalf("project routing response = %+v", out.Project)
	}
	saved, found, err := mem.LoadPlatformConfig()
	if err != nil || !found || len(saved.Projects) != 1 || saved.Projects[0].PrimaryWorker != "0001" ||
		len(saved.Projects[0].StandbyWorkers) != 1 || saved.Projects[0].StandbyWorkers[0] != "0002" {
		t.Fatalf("saved project routing = %+v found=%v err=%v", saved.Projects, found, err)
	}
	// Invalid routing (primary in standby list) is rejected.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", adminAuth, map[string]any{
		"project": map[string]any{
			"id": "demo", "giteaUrl": "https://git.example.com", "repo": "o/r",
			"token": "t", "webhookSecret": "s",
			"primaryWorker": "0001", "standbyWorkers": []string{"0001"},
		},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid routing PutProject = %d %s", resp.StatusCode, body)
	}
}

func TestControlExposesProjectLeasesAndSessionOwnership(t *testing.T) {
	mem := &memLeaseBackend{
		memBackend: newMemBackend(),
		leases: []state.ProjectLeaseRecord{{
			ProjectID: "demo", WorkerID: "0001", InstanceID: "inst-1", Hostname: "host-1",
			Epoch: 3, ExpiresAt: time.Now().Add(time.Minute).UnixMilli(),
		}},
	}
	mem.workers = []state.WorkerStatus{{
		WorkerHeartbeat: state.WorkerHeartbeat{
			WorkerID: "0001", Hostname: "host-1", Projects: []string{"demo"},
			ActiveProjects: []string{"demo"},
		},
		Online:   true,
		LastSeen: time.Now().UTC().Format(time.RFC3339),
	}}
	mem.resources["gitea/demo/issue/7"] = state.ResourceState{
		SessionID: "ses_1", SessionWorkerID: "0001", SessionInstanceID: "oc-inst-1",
		Title: "Demo task", LastCommentID: 5, Deliveries: 2,
		ContextStartedAt: "2026-12-29T00:00:00Z", ContextTurns: 4, ContextStage: "design:review",
		LastRotationReason: "context_max_turns",
		Checkpoint: &state.ResourceCheckpoint{
			Version: 1, Goal: "Demo task", Stage: "design:review",
			Confirmed: []string{"Scope confirmed"}, LastReplyID: 42,
			LastReplyExcerpt: "design reply excerpt", UpdatedByDelivery: "d-1", Source: "turn",
		},
	}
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

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/ListWorkers", adminAuth, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ListWorkers = %d %s", resp.StatusCode, body)
	}
	var workersOut struct {
		Workers []struct {
			WorkerID       string   `json:"workerId"`
			ActiveProjects []string `json:"activeProjects"`
		} `json:"workers"`
		ProjectLeases []struct {
			ProjectID  string `json:"projectId"`
			WorkerID   string `json:"workerId"`
			InstanceID string `json:"instanceId"`
			Epoch      string `json:"epoch"`
			Active     bool   `json:"active"`
		} `json:"projectLeases"`
	}
	if err := json.Unmarshal(body, &workersOut); err != nil {
		t.Fatalf("decode workers %s: %v", body, err)
	}
	if len(workersOut.Workers) != 1 || len(workersOut.Workers[0].ActiveProjects) != 1 ||
		workersOut.Workers[0].ActiveProjects[0] != "demo" {
		t.Fatalf("worker active projects = %+v", workersOut.Workers)
	}
	if len(workersOut.ProjectLeases) != 1 || workersOut.ProjectLeases[0].ProjectID != "demo" ||
		workersOut.ProjectLeases[0].WorkerID != "0001" || workersOut.ProjectLeases[0].InstanceID != "inst-1" ||
		!workersOut.ProjectLeases[0].Active {
		t.Fatalf("project leases = %+v", workersOut.ProjectLeases)
	}

	// Legacy REST compatibility response carries the same lease view.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/workers", nil)
	req.SetBasicAuth("admin", "test-password")
	restResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer restResp.Body.Close()
	if restResp.StatusCode != http.StatusOK {
		t.Fatalf("REST workers = %d", restResp.StatusCode)
	}
	var restOut struct {
		Workers []struct {
			ActiveProjects []string `json:"active_projects"`
		} `json:"workers"`
		ProjectLeases []struct {
			ProjectID string `json:"project_id"`
			WorkerID  string `json:"worker_id"`
			Active    bool   `json:"active"`
		} `json:"project_leases"`
	}
	if err := json.NewDecoder(restResp.Body).Decode(&restOut); err != nil {
		t.Fatal(err)
	}
	if len(restOut.ProjectLeases) != 1 || restOut.ProjectLeases[0].ProjectID != "demo" ||
		restOut.ProjectLeases[0].WorkerID != "0001" || !restOut.ProjectLeases[0].Active {
		t.Fatalf("REST project leases = %+v", restOut.ProjectLeases)
	}
	if len(restOut.Workers) != 1 || len(restOut.Workers[0].ActiveProjects) != 1 {
		t.Fatalf("REST active projects = %+v", restOut.Workers)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.StateService/GetState", adminAuth, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GetState = %d %s", resp.StatusCode, body)
	}
	var stateOut struct {
		Resources []struct {
			Key                string `json:"key"`
			SessionWorkerID    string `json:"sessionWorkerId"`
			SessionInstanceID  string `json:"sessionInstanceId"`
			ContextTurns       int32  `json:"contextTurns"`
			ContextStage       string `json:"contextStage"`
			LastRotationReason string `json:"lastRotationReason"`
			Checkpoint         *struct {
				Goal              string   `json:"goal"`
				LastReplyID       string   `json:"lastReplyId"`
				LastReplyExcerpt  string   `json:"lastReplyExcerpt"`
				Confirmed         []string `json:"confirmed"`
				UpdatedByDelivery string   `json:"updatedByDelivery"`
			} `json:"checkpoint"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(body, &stateOut); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	if len(stateOut.Resources) != 1 || stateOut.Resources[0].SessionWorkerID != "0001" ||
		stateOut.Resources[0].SessionInstanceID != "oc-inst-1" ||
		stateOut.Resources[0].ContextTurns != 4 || stateOut.Resources[0].ContextStage != "design:review" ||
		stateOut.Resources[0].LastRotationReason != "context_max_turns" ||
		stateOut.Resources[0].Checkpoint == nil || stateOut.Resources[0].Checkpoint.Goal != "Demo task" ||
		stateOut.Resources[0].Checkpoint.LastReplyID != "42" || len(stateOut.Resources[0].Checkpoint.Confirmed) != 1 {
		t.Fatalf("state resources = %+v", stateOut.Resources)
	}

	// Operators can force-release a project lease for manual failback.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/ReleaseProjectLease", adminAuth, map[string]any{
		"projectId": "demo",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ReleaseProjectLease = %d %s", resp.StatusCode, body)
	}
	var releaseOut struct {
		ProjectID string `json:"projectId"`
		Released  bool   `json:"released"`
	}
	if err := json.Unmarshal(body, &releaseOut); err != nil || !releaseOut.Released || releaseOut.ProjectID != "demo" {
		t.Fatalf("release lease response = %s err=%v", body, err)
	}
	if leases, _ := mem.ListProjectLeases(); len(leases) != 0 {
		t.Fatalf("leases after release = %+v", leases)
	}
}
