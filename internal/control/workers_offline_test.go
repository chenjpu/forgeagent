package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

func TestListWorkersShowsDisabledRegisteredAgentOffline(t *testing.T) {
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

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", adminAuth, map[string]any{
		"workerId": "0001", "name": "Laptop 1",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create agent = %d %s", resp.StatusCode, body)
	}
	mem.mu.Lock()
	mem.workers = []state.WorkerStatus{{
		WorkerHeartbeat: state.WorkerHeartbeat{
			WorkerID: "0001", Hostname: "host1", Version: version.Version,
			Summary: &state.WorkerSummary{RecentErrors: []state.WorkerError{{
				Key: "gitea/zuoke/issue/21", Delivery: "d-1", Kind: "comment", Action: "created",
				Error: "x509: certificate signed by unknown authority", At: "2026-12-28T07:57:28Z",
			}}},
		},
		Online:   true,
		LastSeen: time.Now().UTC().Format(time.RFC3339),
	}}
	mem.mu.Unlock()

	type workerView struct {
		WorkerID   string `json:"workerId"`
		Name       string `json:"name"`
		Online     bool   `json:"online"`
		Disabled   bool   `json:"disabled"`
		Registered bool   `json:"registered"`
		Summary    *struct {
			RecentErrors []map[string]any `json:"recentErrors"`
		} `json:"summary"`
	}
	listWorkers := func() []workerView {
		t.Helper()
		resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/ListWorkers", adminAuth, map[string]any{})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("list workers = %d %s", resp.StatusCode, body)
		}
		var out struct {
			Workers []workerView `json:"workers"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode workers %s: %v", body, err)
		}
		return out.Workers
	}

	workers := listWorkers()
	if len(workers) != 1 || workers[0].WorkerID != "0001" || !workers[0].Online || workers[0].Disabled || !workers[0].Registered || workers[0].Name != "Laptop 1" {
		t.Fatalf("online registered worker = %+v", workers)
	}
	if workers[0].Summary == nil || len(workers[0].Summary.RecentErrors) != 1 ||
		workers[0].Summary.RecentErrors[0]["key"] != "gitea/zuoke/issue/21" {
		t.Fatalf("recent errors = %+v", workers[0].Summary)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/SetAgentDisabled", adminAuth, map[string]any{
		"workerId": "0001", "disabled": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable agent = %d %s", resp.StatusCode, body)
	}
	workers = listWorkers()
	if len(workers) != 1 || workers[0].WorkerID != "0001" || workers[0].Online || !workers[0].Disabled || !workers[0].Registered {
		t.Fatalf("manually offline worker = %+v", workers)
	}

	// The legacy REST compatibility endpoint carries the same manual-offline
	// flags so scripts can identify disabled workers too.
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
	var rest struct {
		Workers []workerView `json:"workers"`
	}
	if err := json.NewDecoder(restResp.Body).Decode(&rest); err != nil {
		t.Fatal(err)
	}
	if len(rest.Workers) != 1 || !rest.Workers[0].Disabled || rest.Workers[0].Online {
		t.Fatalf("REST offline worker = %+v", rest.Workers)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/SetAgentDisabled", adminAuth, map[string]any{
		"workerId": "0001", "disabled": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable agent = %d %s", resp.StatusCode, body)
	}
	workers = listWorkers()
	if len(workers) != 1 || workers[0].Disabled || workers[0].Online {
		t.Fatalf("enabled but not reconnected worker = %+v", workers)
	}
}
