package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

func mapBool(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}

func TestControlBootstrapVersionCompatibilityAndSnapshots(t *testing.T) {
	mem := newMemBackend()
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.MinWorkerVersionValue() != version.DefaultMinWorkerVersion {
		t.Fatalf("default min worker version = %q", cfg.MinWorkerVersionValue())
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adminAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", adminAuth, map[string]any{
		"workerId": "worker-1", "name": "Worker 1",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create agent = %d %s", resp.StatusCode, body)
	}
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.Token == "" {
		t.Fatalf("decode created agent %s: %v", body, err)
	}
	workerAuth := "Bearer " + created.Token

	bootstrap := func(clientVersion string) map[string]any {
		t.Helper()
		resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/Bootstrap", workerAuth, map[string]any{
			"workerId": "worker-1", "clientVersion": clientVersion,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("bootstrap %s = %d %s", clientVersion, resp.StatusCode, body)
		}
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode bootstrap %s: %v", body, err)
		}
		return out
	}

	// Lower minor line is unsupported automatically, returns warning fields and
	// persists an incompatible snapshot that never counts as online/available.
	out := bootstrap("0.2.0")
	if out["versionStatus"] != version.StatusUnsupported {
		t.Fatalf("unsupported bootstrap fields = %+v", out)
	}
	if out["serverVersion"] != version.Version || out["minWorkerVersion"] != version.DefaultMinWorkerVersion ||
		!strings.Contains(out["versionWarning"].(string), "below minimum") {
		t.Fatalf("unsupported bootstrap version metadata = %+v", out)
	}
	mem.mu.Lock()
	snapshotFound := false
	for _, w := range mem.workers {
		if w.WorkerID == "worker-1" && w.Version == "0.2.0" && w.VersionStatus == version.StatusUnsupported && !w.Online && !w.Available {
			snapshotFound = true
		}
	}
	mem.mu.Unlock()
	if !snapshotFound {
		t.Fatalf("unsupported bootstrap did not persist an incompatible snapshot: %+v", mem.workers)
	}

	// A different 0.x compatibility line is unsupported.
	out = bootstrap("0.7.0")
	if out["versionStatus"] != version.StatusUnsupported || !strings.Contains(out["versionWarning"].(string), "incompatible version line") {
		t.Fatalf("0.7.0 bootstrap fields = %+v", out)
	}

	// Same version succeeds without warning.
	out = bootstrap(version.Version)
	if out["versionStatus"] != version.StatusOK {
		t.Fatalf("same-version bootstrap fields = %+v", out)
	}
	if warning, ok := out["versionWarning"]; ok && warning != "" {
		t.Fatalf("same-version bootstrap warning = %v", warning)
	}

	// Seed heartbeats: outdated within the same line remains online/available;
	// an incompatible worker line is shown as unavailable.
	mem.UpsertWorker(state.WorkerHeartbeat{WorkerID: "worker-old", Version: "0.6.0-rc.1"}, "", 60*time.Second, srv.now())
	mem.UpsertWorker(state.WorkerHeartbeat{WorkerID: "worker-bad", Version: "0.7.0"}, "", 60*time.Second, srv.now())
	mem.UpsertWorker(state.WorkerHeartbeat{WorkerID: "worker-observe", Version: "0.7.0", VersionStatus: version.StatusUnsupported, ObserveOnly: true}, "", 60*time.Second, srv.now())

	// Use a config with a prerelease minimum so 0.6.0-rc.1 is outdated rather
	// than below the minimum.
	cfg2, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222","min_worker_version":"0.6.0-rc.0"}`))
	if err != nil {
		t.Fatalf("ParseConfig min rc: %v", err)
	}
	srv2, err := NewServer(cfg2, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	admin2 := "Bearer " + loginTestUser(t, ts2.URL, "admin", "test-password")

	resp, body = rpcCall(t, ts2.URL, "/forgeagent.v1.WorkerService/ListWorkers", admin2, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list workers = %d %s", resp.StatusCode, body)
	}
	var workers struct {
		Workers []map[string]any `json:"workers"`
	}
	if err := json.Unmarshal(body, &workers); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, w := range workers.Workers {
		byID[w["workerId"].(string)] = w
	}
	if w := byID["worker-old"]; w == nil || w["versionStatus"] != version.StatusOutdated ||
		!mapBool(w, "compatible") || !mapBool(w, "available") || !mapBool(w, "online") {
		t.Fatalf("outdated worker view = %+v", w)
	}
	if w := byID["worker-bad"]; w == nil || w["versionStatus"] != version.StatusUnsupported ||
		mapBool(w, "compatible") || mapBool(w, "available") || !mapBool(w, "online") {
		t.Fatalf("incompatible worker view = %+v", w)
	}
	if w := byID["worker-1"]; w == nil || w["versionStatus"] != version.StatusUnsupported ||
		mapBool(w, "compatible") || mapBool(w, "available") || mapBool(w, "online") {
		t.Fatalf("unsupported bootstrap snapshot view = %+v", w)
	}
	if w := byID["worker-observe"]; w == nil || w["versionStatus"] != version.StatusUnsupported ||
		mapBool(w, "compatible") || mapBool(w, "available") || !mapBool(w, "online") ||
		!mapBool(w, "observeOnly") {
		t.Fatalf("observe-only worker view = %+v", w)
	}

	// Overview reports real online and routable/available counts separately,
	// plus version issue counts and the server minimum version.
	resp, body = rpcCall(t, ts2.URL, "/forgeagent.v1.SystemService/GetOverview", admin2, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview = %d %s", resp.StatusCode, body)
	}
	var overview map[string]any
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatal(err)
	}
	if overview["workersOnline"] != float64(3) {
		t.Fatalf("workersOnline = %v, want 3 (real online)", overview["workersOnline"])
	}
	if overview["workersAvailable"] != float64(1) {
		t.Fatalf("workersAvailable = %v, want 1", overview["workersAvailable"])
	}
	if overview["workersOutdated"] != "1" && overview["workersOutdated"] != float64(1) {
		t.Fatalf("workersOutdated = %v, want 1", overview["workersOutdated"])
	}
	if overview["workersIncompatible"] != "3" && overview["workersIncompatible"] != float64(3) {
		t.Fatalf("workersIncompatible = %v, want 3", overview["workersIncompatible"])
	}
	if overview["minWorkerVersion"] != "0.6.0-rc.0" {
		t.Fatalf("minWorkerVersion = %v", overview["minWorkerVersion"])
	}

	// ListAgents carries the heartbeat version/compatibility fields too.
	resp, body = rpcCall(t, ts2.URL, "/forgeagent.v1.AgentService/ListAgents", admin2, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list agents = %d %s", resp.StatusCode, body)
	}
	var agents struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.Unmarshal(body, &agents); err != nil {
		t.Fatal(err)
	}
	if len(agents.Agents) != 1 || agents.Agents[0]["workerId"] != "worker-1" ||
		agents.Agents[0]["versionStatus"] != version.StatusUnsupported ||
		agents.Agents[0]["version"] != "0.7.0" ||
		mapBool(agents.Agents[0], "compatible") || mapBool(agents.Agents[0], "available") ||
		agents.Agents[0]["serverVersion"] != version.Version {
		t.Fatalf("agent compat view = %+v", agents.Agents)
	}
}

func TestControlRejectsInvalidMinWorkerVersion(t *testing.T) {
	if _, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","min_worker_version":"bad-version"}`)); err == nil {
		t.Fatal("ParseConfig accepted invalid min_worker_version")
	}
}
