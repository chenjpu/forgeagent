package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestEnsureMCPRegistersAndReusesRuntimeServer(t *testing.T) {
	var mu sync.Mutex
	connected := false
	putCount := 0
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/mcp":
			if !connected {
				_, _ = w.Write([]byte(`{"data":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"name":"forgeagent-gitea","status":{"status":"connected"}}]}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/experimental/mcp/"):
			putCount++
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
			connected = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/experimental/mcp/"):
			connected = false
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := &settings.MCPConfig{
		Enabled: true, ServerName: "forgeagent-gitea", URL: "http://127.0.0.1:18080/mcp",
		Token: "secret-token", AllowedTools: []string{"issue_read", "list_issues"},
	}
	sup := &Supervisor{
		oc:             opencode.NewClient(srv.URL, "", "general"),
		workerSettings: settings.WorkerSettings{MCP: cfg},
		mcpApplied:     map[string]string{},
		logf:           func(string, ...any) {},
	}
	dir := filepath.Join(t.TempDir(), "ws")
	if err := sup.ensureMCP(context.Background(), dir, cfg); err != nil {
		t.Fatalf("ensureMCP: %v", err)
	}
	if putCount != 1 {
		t.Fatalf("putCount = %d, want 1", putCount)
	}
	conf, _ := lastBody["config"].(map[string]any)
	headers, _ := conf["headers"].(map[string]any)
	if conf["url"] != cfg.URL || headers["Authorization"] != "Bearer secret-token" || conf["oauth"] != false || conf["codemode"] != false {
		t.Fatalf("runtime mcp config = %v", lastBody)
	}
	if err := sup.ensureMCP(context.Background(), dir, cfg); err != nil {
		t.Fatalf("second ensureMCP: %v", err)
	}
	if putCount != 1 {
		t.Fatalf("unchanged connected config should not be replaced, putCount=%d", putCount)
	}
	changed := *cfg
	changed.Token = "new-token"
	if err := sup.ensureMCP(context.Background(), dir, &changed); err != nil {
		t.Fatalf("changed ensureMCP: %v", err)
	}
	if putCount != 2 {
		t.Fatalf("changed token should replace runtime server, putCount=%d", putCount)
	}
	changedTools := *cfg
	changedTools.AllowedTools = []string{"issue_read", "actions_run_read"}
	if err := sup.ensureMCP(context.Background(), dir, &changedTools); err != nil {
		t.Fatalf("changed tools ensureMCP: %v", err)
	}
	if putCount != 3 {
		t.Fatalf("changed allowed_tools should replace runtime server, putCount=%d", putCount)
	}
}

func TestSessionPermissionsWithMCPWhitelist(t *testing.T) {
	cfg := &settings.MCPConfig{
		Enabled: true, ServerName: "forgeagent-gitea",
		AllowedTools: []string{"issue_read", "list_issues"},
	}
	rules := buildSessionPermissionsWithMCP(settings.ToolProfileReadOnly, nil, "/ws", cfg)
	if !permissionsAllow(rules, "forgeagent-gitea_issue_read", "*") {
		t.Fatal("allowed MCP read tool denied")
	}
	if permissionsAllow(rules, "forgeagent-gitea_issue_write", "*") {
		t.Fatal("unlisted MCP write tool allowed")
	}
	disabled := &settings.MCPConfig{Enabled: false, ServerName: "forgeagent-gitea"}
	rules = buildSessionPermissionsWithMCP(settings.ToolProfileCustom,
		[]settings.PermissionRule{{Action: "forgeagent-gitea_issue_read", Resource: "*", Effect: "allow"}},
		"/ws", disabled)
	if permissionsAllow(rules, "forgeagent-gitea_issue_read", "*") {
		t.Fatal("disabled MCP should deny MCP tools even with explicit allow")
	}
}
