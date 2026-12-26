package control

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/state"
)

type agentRPCResponse struct {
	Token   string `json:"token"`
	Deleted string `json:"deleted"`
	Agent   struct {
		WorkerID  string `json:"workerId"`
		Name      string `json:"name"`
		Disabled  bool   `json:"disabled"`
		TokenSet  bool   `json:"tokenSet"`
		TokenEnv  string `json:"tokenEnv"`
		CreatedAt string `json:"createdAt"`
		UpdatedAt string `json:"updatedAt"`
		CreatedBy string `json:"createdBy"`
		RotatedAt string `json:"rotatedAt"`
	} `json:"agent"`
	Agents []map[string]any `json:"agents"`
}

func decodeAgentResponse(t *testing.T, body []byte) agentRPCResponse {
	t.Helper()
	var out agentRPCResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode agent response %s: %v", body, err)
	}
	return out
}

func TestAgentServiceLifecycleBootstrapAndRBAC(t *testing.T) {
	mem := newMemBackend()
	cfg, err := ParseConfig([]byte(`{
		"admin_user": "admin",
		"admin_password": "test-password",
		"nats_url": "nats://nats.example:4222",
		"kv_prefix": "agent_pfx",
		"webhook_base_url": "https://relay.example/",
		"event_ttl": "2h",
		"ack_wait": "45s",
		"max_deliver": 7,
		"dlq_ttl": "72h",
		"sweep_interval": "15s"
	}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	var logs bytes.Buffer
	srv, err := NewServer(cfg, mem, &fakePublisher{}, log.New(&logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")
	createUser := func(username, role, password string) {
		t.Helper()
		resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.UserService/CreateUser", ownerAuth, map[string]any{
			"username": username, "displayName": username, "password": password, "role": role,
		})
		if resp.StatusCode != 200 {
			t.Fatalf("create %s = %d %s", username, resp.StatusCode, body)
		}
	}
	createUser("admin1", "admin", "admin-pass-1")
	createUser("operator1", "operator", "operator-pass-1")
	createUser("viewer1", "viewer", "viewer-pass-1")
	adminAuth := "Bearer " + loginTestUser(t, ts.URL, "admin1", "admin-pass-1")
	operatorAuth := "Bearer " + loginTestUser(t, ts.URL, "operator1", "operator-pass-1")
	viewerAuth := "Bearer " + loginTestUser(t, ts.URL, "viewer1", "viewer-pass-1")

	// Agent management requires an authenticated owner/admin.
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/ListAgents", "", map[string]any{})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth list agents = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "unauthenticated")
	for _, authHeader := range []string{viewerAuth, operatorAuth} {
		for _, call := range []struct {
			proc string
			body map[string]any
		}{
			{"/forgeagent.v1.AgentService/ListAgents", map[string]any{}},
			{"/forgeagent.v1.AgentService/CreateAgent", map[string]any{"workerId": "worker-x"}},
			{"/forgeagent.v1.AgentService/RotateAgentToken", map[string]any{"workerId": "worker-x"}},
			{"/forgeagent.v1.AgentService/SetAgentDisabled", map[string]any{"workerId": "worker-x", "disabled": true}},
			{"/forgeagent.v1.AgentService/DeleteAgent", map[string]any{"workerId": "worker-x"}},
		} {
			resp, body := rpcCall(t, ts.URL, call.proc, authHeader, call.body)
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%s with non-admin = %d %s", call.proc, resp.StatusCode, body)
			}
			expectConnectCode(t, resp, body, "permission_denied")
		}
	}

	// Admin lists an empty registry.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/ListAgents", adminAuth, map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("admin list agents = %d %s", resp.StatusCode, body)
	}
	if got := decodeAgentResponse(t, body); len(got.Agents) != 0 {
		t.Fatalf("initial agents = %+v", got.Agents)
	}

	// Invalid worker id is rejected.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", adminAuth, map[string]any{
		"workerId": "bad,id",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid create agent = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "invalid_argument")

	// Create returns the token exactly once; the registry stores only its hash.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", adminAuth, map[string]any{
		"workerId": "worker-1", "name": "Laptop",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("create agent = %d %s", resp.StatusCode, body)
	}
	created := decodeAgentResponse(t, body)
	if created.Token == "" || created.Agent.WorkerID != "worker-1" || created.Agent.Name != "Laptop" ||
		!created.Agent.TokenSet || created.Agent.TokenEnv != "FORGEAGENT_WORKER_TOKEN_WORKER_1" ||
		created.Agent.CreatedBy != "admin1" || created.Agent.Disabled {
		t.Fatalf("create response = %s", body)
	}
	tokenHash := auth.HashSessionToken(created.Token)
	if tokenHash == created.Token || strings.Contains(string(body), tokenHash) || strings.Contains(string(body), "tokenHash") {
		t.Fatalf("create response exposed token hash: %s", body)
	}
	stored, ok := mem.agents["worker-1"]
	if !ok || stored.TokenHash != tokenHash || stored.TokenHash == created.Token || stored.CreatedBy != "admin1" {
		t.Fatalf("stored agent = %+v ok=%v", stored, ok)
	}
	if strings.Contains(logs.String(), created.Token) {
		t.Fatalf("control logs leaked agent token: %s", logs.String())
	}

	// Duplicate creation is rejected; list responses never include the token.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", adminAuth, map[string]any{
		"workerId": "worker-1",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate create = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "already_exists")

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/ListAgents", ownerAuth, map[string]any{})
	if resp.StatusCode != 200 {
		t.Fatalf("owner list agents = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), created.Token) || strings.Contains(string(body), tokenHash) {
		t.Fatalf("list agents leaked token material: %s", body)
	}
	listed := decodeAgentResponse(t, body)
	if len(listed.Agents) != 1 || listed.Agents[0]["workerId"] != "worker-1" || listed.Agents[0]["tokenSet"] != true {
		t.Fatalf("list agents = %s", body)
	}

	// Bootstrap is public but validates the bearer token and worker binding.
	bootstrap := func(authHeader string, workerID string) (*http.Response, []byte) {
		t.Helper()
		return rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/Bootstrap", authHeader, map[string]any{
			"workerId": workerID,
		})
	}
	parseBootstrap := func(body []byte) map[string]any {
		t.Helper()
		var out struct {
			WorkerID          string `json:"workerId"`
			NATSURL           string `json:"natsUrl"`
			KVPrefix          string `json:"kvPrefix"`
			RelayURL          string `json:"relayUrl"`
			EventTTL          string `json:"eventTtl"`
			AckWait           string `json:"ackWait"`
			MaxDeliver        int    `json:"maxDeliver"`
			DLQTTL            string `json:"dlqTtl"`
			SweepInterval     string `json:"sweepInterval"`
			InflightTTL       string `json:"inflightTtl"`
			GuardrailsBackend string `json:"guardrailsBackend"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode bootstrap %s: %v", body, err)
		}
		return map[string]any{
			"workerId": out.WorkerID, "natsUrl": out.NATSURL, "kvPrefix": out.KVPrefix, "relayUrl": out.RelayURL,
			"eventTtl": out.EventTTL, "ackWait": out.AckWait, "maxDeliver": out.MaxDeliver,
			"dlqTtl": out.DLQTTL, "sweepInterval": out.SweepInterval, "inflightTtl": out.InflightTTL,
			"guardrailsBackend": out.GuardrailsBackend,
		}
	}
	resp, body = bootstrap("", "worker-1")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bootstrap without token = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "unauthenticated")

	badToken := "not-a-real-token"
	resp, body = bootstrap("Bearer "+badToken, "worker-1")
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(string(body), badToken) {
		t.Fatalf("bootstrap invalid token = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "unauthenticated")

	resp, body = bootstrap("Bearer "+created.Token, "worker-2")
	if resp.StatusCode != http.StatusForbidden || strings.Contains(string(body), created.Token) {
		t.Fatalf("bootstrap mismatched worker = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "permission_denied")

	resp, body = bootstrap("Bearer "+created.Token, "worker-1")
	if resp.StatusCode != 200 || strings.Contains(string(body), created.Token) || strings.Contains(string(body), tokenHash) {
		t.Fatalf("bootstrap valid = %d %s", resp.StatusCode, body)
	}
	out := parseBootstrap(body)
	if out["workerId"] != "worker-1" || out["natsUrl"] != "nats://nats.example:4222" || out["kvPrefix"] != "agent_pfx" ||
		out["relayUrl"] != "https://relay.example" || out["maxDeliver"] != 7 || out["guardrailsBackend"] != "kv" {
		t.Fatalf("bootstrap fields = %+v", out)
	}
	// NATS-only deployments report project guardrail RPCs as unavailable
	// instead of failing after worker token validation.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/AdmitProjectGuard", "Bearer "+created.Token, map[string]any{
		"workerId": "worker-1", "project": "demo", "delivery": "d-1",
		"policy": map[string]any{"maxConcurrentTurns": 1, "minTriggerInterval": "30s", "maxTriggersPerMinute": 2, "maxTriggersPerDay": 10, "maxConsecutiveFailures": 2, "cooldown": "1m"},
	})
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"available":true`) {
		t.Fatalf("nats-only admit guard = %d %s", resp.StatusCode, body)
	}
	wantDurations := map[string]time.Duration{
		"eventTtl": 2 * time.Hour, "ackWait": 45 * time.Second, "dlqTtl": 72 * time.Hour,
		"sweepInterval": 15 * time.Second, "inflightTtl": 26 * time.Hour,
	}
	for key, want := range wantDurations {
		raw, _ := out[key].(string)
		got, err := time.ParseDuration(raw)
		if err != nil || got != want {
			t.Fatalf("bootstrap %s = %q (%v), want %s", key, raw, err, want)
		}
	}

	// Rotation returns a fresh token once and immediately invalidates the old one.
	seedWorker := func() {
		mem.mu.Lock()
		mem.workers = []state.WorkerStatus{{WorkerHeartbeat: state.WorkerHeartbeat{WorkerID: "worker-1"}, Online: true}}
		mem.mu.Unlock()
	}
	hasWorker := func() bool {
		workers, err := mem.ListWorkers(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return len(workers) > 0
	}
	seedWorker()
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/RotateAgentToken", adminAuth, map[string]any{
		"workerId": "worker-1",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("rotate agent = %d %s", resp.StatusCode, body)
	}
	if hasWorker() {
		t.Fatal("rotating agent token should clear the stale worker heartbeat snapshot")
	}
	rotated := decodeAgentResponse(t, body)
	if rotated.Token == "" || rotated.Token == created.Token || rotated.Agent.RotatedAt == "" {
		t.Fatalf("rotate response = %s", body)
	}
	if resp, _ := bootstrap("Bearer "+created.Token, "worker-1"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token after rotation = %d, want 401", resp.StatusCode)
	}
	if resp, body := bootstrap("Bearer "+rotated.Token, "worker-1"); resp.StatusCode != 200 {
		t.Fatalf("rotated token bootstrap = %d %s", resp.StatusCode, body)
	}

	// Disabling blocks bootstrap with 403 until re-enabled.
	seedWorker()
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/SetAgentDisabled", adminAuth, map[string]any{
		"workerId": "worker-1", "disabled": true,
	})
	if resp.StatusCode != 200 || decodeAgentResponse(t, body).Agent.Disabled != true {
		t.Fatalf("disable agent = %d %s", resp.StatusCode, body)
	}
	if hasWorker() {
		t.Fatal("disabling agent should clear the worker heartbeat snapshot")
	}
	resp, body = bootstrap("Bearer "+rotated.Token, "worker-1")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled token bootstrap = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/SetAgentDisabled", adminAuth, map[string]any{
		"workerId": "worker-1", "disabled": false,
	})
	if resp.StatusCode != 200 || decodeAgentResponse(t, body).Agent.Disabled != false {
		t.Fatalf("enable agent = %d %s", resp.StatusCode, body)
	}
	if resp, body := bootstrap("Bearer "+rotated.Token, "worker-1"); resp.StatusCode != 200 {
		t.Fatalf("re-enabled token bootstrap = %d %s", resp.StatusCode, body)
	}

	// Deleting removes the registry entry and invalidates the current token (401).
	seedWorker()
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/DeleteAgent", adminAuth, map[string]any{
		"workerId": "worker-1",
	})
	if resp.StatusCode != 200 || decodeAgentResponse(t, body).Deleted != "worker-1" {
		t.Fatalf("delete agent = %d %s", resp.StatusCode, body)
	}
	if hasWorker() {
		t.Fatal("deleting agent should clear the worker heartbeat snapshot")
	}
	if resp, _ := bootstrap("Bearer "+rotated.Token, "worker-1"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("deleted token bootstrap = %d, want 401", resp.StatusCode)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/DeleteAgent", adminAuth, map[string]any{
		"workerId": "worker-1",
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete missing agent = %d %s", resp.StatusCode, body)
	}
	expectConnectCode(t, resp, body, "not_found")
	if strings.Contains(logs.String(), created.Token) || strings.Contains(logs.String(), rotated.Token) {
		t.Fatalf("control logs leaked agent tokens: %s", logs.String())
	}
}
