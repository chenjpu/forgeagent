package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func newAgentGiteaServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/o/r" {
			http.NotFound(w, r)
			return
		}
		perms := map[string]bool{"admin": false, "push": false, "pull": false}
		switch r.Header.Get("Authorization") {
		case "token push-token":
			perms["push"], perms["pull"] = true, true
		case "token read-token":
			perms["pull"] = true
		case "token none-token":
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 1, "full_name": "o/r", "default_branch": "main",
			"permissions": perms,
		})
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestAgentSettingsRolesPermissionsAndConsistency(t *testing.T) {
	giteaServer := newAgentGiteaServer(t)
	mem := newMemBackend()
	mem.doc = settings.Document{
		Revision: 1,
		Projects: []settings.Project{
			{ID: "demo", GiteaURL: giteaServer.URL, Repo: "o/r", BotToken: "push-token", BotUsername: "bot"},
			{ID: "push2", GiteaURL: giteaServer.URL, Repo: "o/r", BotToken: "push-token", BotUsername: "bot"},
			{ID: "pushless", GiteaURL: giteaServer.URL, Repo: "o/r", BotToken: "read-token", BotUsername: "bot"},
			{ID: "noperm", GiteaURL: giteaServer.URL, Repo: "o/r", BotToken: "none-token", BotUsername: "bot"},
		},
	}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","webhook_base_url":"http://relay.local"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	create := func(workerID, role string, projects []string, model string) (*http.Response, []byte) {
		t.Helper()
		return rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", ownerAuth, map[string]any{
			"workerId": workerID, "name": workerID,
			"settings": map[string]any{"projects": projects, "role": role, "model": model},
		})
	}
	update := func(workerID, name, role string, projects []string, model string) (*http.Response, []byte) {
		t.Helper()
		return rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/UpdateAgent", ownerAuth, map[string]any{
			"workerId": workerID, "name": name,
			"settings": map[string]any{"projects": projects, "role": role, "model": model},
		})
	}
	disable := func(workerID string, disabled bool) (*http.Response, []byte) {
		t.Helper()
		return rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/SetAgentDisabled", ownerAuth, map[string]any{
			"workerId": workerID, "disabled": disabled,
		})
	}

	// A viewer on a push-capable project is accepted, but its role remains the
	// read-only ceiling and the settings are projected to platform workers.
	resp, body := create("viewer-demo", "viewer", []string{"demo"}, "agnes/viewer-model")
	if resp.StatusCode != 200 {
		t.Fatalf("create viewer-demo = %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"role":"viewer"`) || !strings.Contains(string(body), `"agnes/viewer-model"`) {
		t.Fatalf("create viewer-demo response = %s", body)
	}
	if ws := mem.doc.Workers["viewer-demo"]; ws.Role != settings.AgentRoleViewer || len(ws.Projects) != 1 || ws.Projects[0] != "demo" || ws.Model != "agnes/viewer-model" {
		t.Fatalf("viewer-demo projection = %+v", ws)
	}

	// Validation rejects unknown projects, reserved/invalid roles, and tokens
	// lacking the permission required by the role.
	if resp, body := create("bad-project", "viewer", []string{"missing"}, ""); resp.StatusCode == 200 {
		t.Fatalf("unknown project accepted: %s", body)
	} else {
		expectConnectCode(t, resp, body, "invalid_argument")
	}
	if resp, body := create("reserved-editor", "editor", []string{"demo"}, ""); resp.StatusCode == 200 {
		t.Fatalf("reserved editor role accepted: %s", body)
	} else {
		expectConnectCode(t, resp, body, "invalid_argument")
	}
	if resp, body := create("committer-pushless", "committer", []string{"pushless"}, ""); resp.StatusCode == 200 {
		t.Fatalf("committer without push permission accepted: %s", body)
	} else {
		expectConnectCode(t, resp, body, "failed_precondition")
	}
	if resp, body := create("viewer-noperm", "viewer", []string{"noperm"}, ""); resp.StatusCode == 200 {
		t.Fatalf("viewer without pull permission accepted: %s", body)
	} else {
		expectConnectCode(t, resp, body, "failed_precondition")
	}

	// Same-project workers must share one role.
	if resp, body := create("committer-demo", "committer", []string{"demo"}, ""); resp.StatusCode == 200 {
		t.Fatalf("conflicting role on shared project accepted: %s", body)
	} else {
		expectConnectCode(t, resp, body, "failed_precondition")
	}
	if resp, body := create("committer-push2", "committer", []string{"push2"}, ""); resp.StatusCode != 200 {
		t.Fatalf("create committer-push2 = %d %s", resp.StatusCode, body)
	}

	// Disabled agents are ignored for consistency, and re-enabling re-validates.
	if resp, body := disable("viewer-demo", true); resp.StatusCode != 200 {
		t.Fatalf("disable viewer-demo = %d %s", resp.StatusCode, body)
	}
	if resp, body := create("committer-demo", "committer", []string{"demo"}, ""); resp.StatusCode != 200 {
		t.Fatalf("create committer-demo after disabling viewer = %d %s", resp.StatusCode, body)
	}
	if resp, body := disable("viewer-demo", false); resp.StatusCode == 200 {
		t.Fatalf("re-enable with conflicting role accepted: %s", body)
	} else {
		expectConnectCode(t, resp, body, "failed_precondition")
	}
	if resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/DeleteAgent", ownerAuth, map[string]any{"workerId": "committer-demo"}); resp.StatusCode != 200 {
		t.Fatalf("delete committer-demo = %d %s", resp.StatusCode, body)
	}
	if _, ok := mem.doc.Workers["committer-demo"]; ok {
		t.Fatal("deleting agent must remove its platform settings projection")
	}
	if resp, body := disable("viewer-demo", false); resp.StatusCode != 200 {
		t.Fatalf("re-enable viewer-demo after conflict removed = %d %s", resp.StatusCode, body)
	}

	// Updating an agent saves name/model/projects/role after validation.
	resp, body = update("viewer-demo", "Renamed", "committer", []string{"demo"}, "agnes/updated")
	if resp.StatusCode != 200 {
		t.Fatalf("update viewer-demo = %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"role":"committer"`) || !strings.Contains(string(body), `"Renamed"`) {
		t.Fatalf("update response = %s", body)
	}
	if ws := mem.doc.Workers["viewer-demo"]; ws.Role != settings.AgentRoleCommitter || ws.Model != "agnes/updated" || mem.agents["viewer-demo"].Name != "Renamed" {
		t.Fatalf("updated projection = %+v agents=%+v", ws, mem.agents["viewer-demo"])
	}
	if resp, body := update("viewer-demx", "X", "viewer", nil, ""); resp.StatusCode != 404 {
		t.Fatalf("update unknown agent = %d %s", resp.StatusCode, body)
	} else {
		expectConnectCode(t, resp, body, "not_found")
	}
}


func TestAgentMCPSettingsMaskAndPreserveToken(t *testing.T) {
	giteaServer := newAgentGiteaServer(t)
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", GiteaURL: giteaServer.URL, Repo: "o/r", BotToken: "push-token", BotUsername: "bot",
	}}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","webhook_base_url":"http://relay.local"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	mcp := map[string]any{
		"enabled": true, "serverName": "forgeagent-gitea",
		"url": "http://127.0.0.1:18080/mcp", "token": "readonly-secret",
		"allowedTools": []string{"issue_read", "list_issues"},
	}
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", ownerAuth, map[string]any{
		"workerId": "mcp-worker", "name": "mcp-worker",
		"settings": map[string]any{"projects": []string{"demo"}, "role": "viewer", "mcp": mcp},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("create agent with mcp = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "readonly-secret") || !strings.Contains(string(body), `"tokenSet":true`) {
		t.Fatalf("mcp token not masked in response: %s", body)
	}
	ws := mem.doc.Workers["mcp-worker"]
	if ws.MCP == nil || !ws.MCP.Enabled || ws.MCP.Token != "readonly-secret" || len(ws.MCP.AllowedTools) != 2 {
		t.Fatalf("stored mcp settings = %+v", ws.MCP)
	}

	// Blank/masked token on update preserves the existing secret.
	mcp["token"] = ""
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/UpdateAgent", ownerAuth, map[string]any{
		"workerId": "mcp-worker", "name": "mcp-worker",
		"settings": map[string]any{"projects": []string{"demo"}, "role": "viewer", "mcp": mcp},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("update mcp with blank token = %d %s", resp.StatusCode, body)
	}
	if got := mem.doc.Workers["mcp-worker"].MCP; got == nil || got.Token != "readonly-secret" {
		t.Fatalf("update blank token lost secret: %+v", got)
	}
	mcp["token"] = "new-secret"
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/UpdateAgent", ownerAuth, map[string]any{
		"workerId": "mcp-worker", "name": "mcp-worker",
		"settings": map[string]any{"projects": []string{"demo"}, "role": "viewer", "mcp": mcp},
	})
	if resp.StatusCode != 200 || strings.Contains(string(body), "new-secret") {
		t.Fatalf("update mcp token = %d %s", resp.StatusCode, body)
	}
	if got := mem.doc.Workers["mcp-worker"].MCP; got == nil || got.Token != "new-secret" {
		t.Fatalf("update mcp token not stored: %+v", got)
	}
	mcp["token"] = ""
	mcp["clearToken"] = true
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/UpdateAgent", ownerAuth, map[string]any{
		"workerId": "mcp-worker", "name": "mcp-worker",
		"settings": map[string]any{"projects": []string{"demo"}, "role": "viewer", "mcp": mcp},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("clear mcp token = %d %s", resp.StatusCode, body)
	}
	if got := mem.doc.Workers["mcp-worker"].MCP; got == nil || got.Token != "" || got.ClearToken {
		t.Fatalf("clear mcp token not applied: %+v", got)
	}
}


func TestProbeAgentMcpReturnsLiveTools(t *testing.T) {
	var sawAuth string
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		sawAuth = r.Header.Get("Authorization")
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"protocolVersion": "2025-11-25"},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "issue_read", "description": "read issue", "annotations": map[string]any{"readOnlyHint": true}},
					{"name": "issue_write", "description": "write issue", "annotations": map[string]any{"readOnlyHint": false}},
				}},
			})
		default:
			http.Error(w, "unknown", http.StatusNotFound)
		}
	}))
	defer mcpSrv.Close()

	giteaServer := newAgentGiteaServer(t)
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", GiteaURL: giteaServer.URL, Repo: "o/r", BotToken: "push-token", BotUsername: "bot",
	}}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","webhook_base_url":"http://relay.local"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/CreateAgent", ownerAuth, map[string]any{
		"workerId": "mcp-probe", "name": "mcp-probe",
		"settings": map[string]any{
			"projects": []string{"demo"}, "role": "viewer",
			"mcp": map[string]any{"enabled": true, "url": mcpSrv.URL + "/mcp", "token": "probe-secret"},
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("create agent = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.AgentService/ProbeAgentMcp", ownerAuth, map[string]any{"workerId": "mcp-probe"})
	if resp.StatusCode != 200 {
		t.Fatalf("probe agent mcp = %d %s", resp.StatusCode, body)
	}
	if sawAuth != "Bearer probe-secret" || strings.Contains(string(body), "probe-secret") {
		t.Fatalf("probe auth/leak: auth=%q body=%s", sawAuth, body)
	}
	for _, want := range []string{`"name":"issue_read"`, `"readOnly":true`, `"name":"issue_write"`, `"serverName":"forgeagent-gitea"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("probe response missing %q: %s", want, body)
		}
	}
}
