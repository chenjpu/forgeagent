package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionFlowAgainstFakeServer(t *testing.T) {
	var gotAuth bool
	var created map[string]any
	var promptCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "opencode" || p != "pw" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		gotAuth = true
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			_ = json.NewDecoder(r.Body).Decode(&created)
			_, _ = w.Write([]byte(`{"data":{"id":"ses_test"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/ses_test/prompt":
			promptCount++
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/experimental/session/ses_test/wait":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/ses_test/message":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"m2","type":"assistant","content":[{"type":"text","text":"hello from assistant"}]},
				{"id":"m1","type":"user","content":[{"type":"text","text":"hi"}]}
			]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/session/ses_missing":
			http.Error(w, "not found", http.StatusNotFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "pw", "general")
	ctx := context.Background()
	sid, err := c.CreateSession(ctx, "title", map[string]any{"k": "v"}, nil)
	if err != nil || sid != "ses_test" {
		t.Fatalf("CreateSession = %q, %v", sid, err)
	}
	if !gotAuth {
		t.Fatal("basic auth was not used")
	}
	perms, _ := created["permissions"].([]any)
	if len(perms) != 1 || created["agent"] != "general" {
		t.Fatalf("unexpected session body: %v", created)
	}
	if err := c.SendPrompt(ctx, sid, "msg_1", "hi"); err != nil {
		t.Fatal(err)
	}
	if err := c.SendPrompt(ctx, sid, "msg_1", "hi"); err != nil {
		t.Fatal(err)
	}
	if promptCount != 2 {
		t.Fatalf("promptCount = %d", promptCount)
	}
	if err := c.Wait(ctx, sid); err != nil {
		t.Fatal(err)
	}
	text, err := c.LatestAssistantText(ctx, sid)
	if err != nil || text != "hello from assistant" {
		t.Fatalf("LatestAssistantText = %q, %v", text, err)
	}
	err = c.DeleteSession(ctx, "ses_missing")
	if !IsNotFound(err) {
		t.Fatalf("expected not found, got %v", err)
	}
}

func TestLatestAssistantTurnParsesUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/message") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m2","type":"assistant","content":[{"type":"text","text":"with tokens"}],"tokens":{"input":123,"output":45}},{"id":"m1","type":"assistant","content":[{"type":"text","text":"fallback"}],"usage":{"prompt_tokens":7,"completion_tokens":8}}]}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "", "general")
	text, usage, err := c.LatestAssistantTurn(context.Background(), "ses_usage")
	if err != nil || text != "with tokens" || usage.InputTokens != 123 || usage.OutputTokens != 45 {
		t.Fatalf("LatestAssistantTurn tokens = %q %+v err=%v", text, usage, err)
	}
}

func TestLatestAssistantTurnParsesUsageFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"m1","type":"assistant","content":[{"type":"text","text":"fallback"}],"usage":{"prompt_tokens":7,"completion_tokens":8}}]}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "", "general")
	text, usage, err := c.LatestAssistantTurn(context.Background(), "ses_usage")
	if err != nil || text != "fallback" || usage.InputTokens != 7 || usage.OutputTokens != 8 {
		t.Fatalf("LatestAssistantTurn usage fallback = %q %+v err=%v", text, usage, err)
	}
}

func TestCreateSessionWithOptionsPinsLocationAndPermissions(t *testing.T) {
	var created map[string]any
	var msgQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			_ = json.NewDecoder(r.Body).Decode(&created)
			_, _ = w.Write([]byte(`{"data":{"id":"ses_loc"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
			msgQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"data":[{"id":"m1","type":"assistant","content":[{"type":"text","text":"ok"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := filepath.Join(t.TempDir(), "repo")
	perms := []PermissionRule{
		{Action: "*", Resource: "*", Effect: "deny"},
		{Action: "read", Resource: "*", Effect: "allow"},
	}
	c := NewClient(srv.URL, "", "general")
	sid, err := c.CreateSessionWithOptions(context.Background(), SessionOptions{
		Title: "located", Agent: "general", Directory: dir,
		Metadata: map[string]any{"k": "v"}, Permissions: perms,
	})
	if err != nil || sid != "ses_loc" {
		t.Fatalf("CreateSessionWithOptions = %q, %v", sid, err)
	}
	loc, _ := created["location"].(map[string]any)
	if loc == nil || loc["directory"] != dir {
		t.Fatalf("location = %v, want directory %q", created["location"], dir)
	}
	gotPerms, _ := created["permissions"].([]any)
	if len(gotPerms) != 2 {
		t.Fatalf("permissions = %v", created["permissions"])
	}
	if _, err := c.LatestAssistantText(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"limit=20", "order=desc", "type=assistant"} {
		if !strings.Contains(msgQuery, want) {
			t.Fatalf("message query %q missing %q", msgQuery, want)
		}
	}
}

func TestCreateSessionWithModelAndParseModelRef(t *testing.T) {
	ref, err := ParseModelRef(" agnes/agnes-2.0-flash ")
	if err != nil || ref == nil || ref.ProviderID != "agnes" || ref.ID != "agnes-2.0-flash" {
		t.Fatalf("ParseModelRef = %+v, %v", ref, err)
	}
	// Model IDs may contain slashes.
	if ref, err := ParseModelRef("WorkBuddy2API/workbuddy/deepseek-v4.1-flash"); err != nil || ref.ProviderID != "WorkBuddy2API" || ref.ID != "workbuddy/deepseek-v4.1-flash" {
		t.Fatalf("nested model id = %+v, %v", ref, err)
	}
	if ref, err := ParseModelRef("  "); err != nil || ref != nil {
		t.Fatalf("empty model ref = %+v, %v", ref, err)
	}
	for _, bad := range []string{"no-slash", "/id", "provider/", "provider id/model"} {
		if _, err := ParseModelRef(bad); err == nil {
			t.Errorf("ParseModelRef(%q) accepted invalid ref", bad)
		}
	}

	var created map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&created)
		_, _ = w.Write([]byte(`{"data":{"id":"ses_model"}}`))
	}))
	defer srv.Close()
	model, _ := ParseModelRef("agnes/agnes-2.0-flash")
	if _, err := NewClient(srv.URL, "", "general").CreateSessionWithOptions(context.Background(), SessionOptions{
		Title: "with model", Model: model,
	}); err != nil {
		t.Fatal(err)
	}
	m, _ := created["model"].(map[string]any)
	if m["providerID"] != "agnes" || m["id"] != "agnes-2.0-flash" {
		t.Fatalf("model payload = %v", created["model"])
	}
	created = nil
	if _, err := NewClient(srv.URL, "", "general").CreateSessionWithOptions(context.Background(), SessionOptions{Title: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, present := created["model"]; present {
		t.Fatalf("nil model should not be sent: %v", created["model"])
	}
}

func TestNoPasswordFailsAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			http.Error(w, "auth required", http.StatusUnauthorized)
			return
		}
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL, "", "").CreateSession(context.Background(), "t", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected 401, got %v", err)
	}
}

func TestStableMessageID(t *testing.T) {
	a := StableMessageID("gitea/demo/issue/1", "d1")
	b := StableMessageID("gitea/demo/issue/1", "d1")
	c := StableMessageID("gitea/demo/issue/1", "d2")
	if a != b || a == c || !strings.HasPrefix(a, "msg_") {
		t.Fatalf("unexpected ids: %s %s %s", a, b, c)
	}
	s1 := MessageIDForSession("gitea/demo/issue/1", "d1", "ses_a")
	s1Again := MessageIDForSession("gitea/demo/issue/1", "d1", "ses_a")
	s2 := MessageIDForSession("gitea/demo/issue/1", "d1", "ses_b")
	if s1 != s1Again || s1 == s2 || !strings.HasPrefix(s1, "msg_") {
		t.Fatalf("unexpected session ids: %s %s %s", s1, s1Again, s2)
	}
}

func TestWaitUsesLongLivedTransport(t *testing.T) {
	c := NewClient("http://127.0.0.1:1", "", "general")
	normal := c.http.Transport.(*http.Transport)
	wait := c.waitHTTP.Transport.(*http.Transport)
	if normal.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("normal ResponseHeaderTimeout = %s", normal.ResponseHeaderTimeout)
	}
	if wait.ResponseHeaderTimeout != 0 {
		t.Fatalf("wait ResponseHeaderTimeout = %s, want 0", wait.ResponseHeaderTimeout)
	}
}

func TestIsConflict(t *testing.T) {
	err := &HTTPError{Method: http.MethodPost, Path: "/prompt", Status: http.StatusConflict}
	if !IsConflict(err) || IsNotFound(err) {
		t.Fatalf("IsConflict=%v IsNotFound=%v", IsConflict(err), IsNotFound(err))
	}
}

func TestLooksLikeToolCallLeak(t *testing.T) {
	leaks := []string{
		"<\uFF5CDSML\uFF5C calls>\n<\uFF5CDSML\uFF5C invoke name=\"bash\">\n<\uFF5CDSML\uFF5C parameter name=\"command\" string=\"true\">ls -la</\uFF5CDSML\uFF5C parameter>\n</\uFF5CDSML\uFF5C invoke>\n</\uFF5CDSML\uFF5C calls>",
		"< | DSML | calls> < | DSML | invoke name=\"bash\">",
		"<|DSML| calls><|DSML| invoke name=\"bash\">",
		"<function_calls><invoke name=\"bash\"><parameter name=\"command\">ls</parameter></invoke></function_calls>",
		"<tool_call>{\"name\":\"bash\"}</tool_call>",
		"preface text\n</\uFF5CDSML\uFF5C invoke>",
	}
	for _, s := range leaks {
		if !LooksLikeToolCallLeak(s) {
			t.Errorf("LooksLikeToolCallLeak(%q) = false, want true", s)
		}
	}
	normal := []string{
		"",
		"   ",
		"这是基于现有 Issue 上下文的正常中文回复。",
		"I reviewed the plan and it looks reasonable. One suggestion: split P1 into smaller milestones.",
		"Here is a code example: `<invoke>` is not a tool call we filed.",
	}
	for _, s := range normal {
		if LooksLikeToolCallLeak(s) {
			t.Errorf("LooksLikeToolCallLeak(%q) = true, want false", s)
		}
	}
}

func TestMCPRuntimeAPI(t *testing.T) {
	var methods []string
	var putBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/mcp":
			_, _ = w.Write([]byte(`{"data":[{"name":"forgeagent-gitea","status":{"status":"connected"}}]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/experimental/mcp/forgeagent-gitea":
			_ = json.NewDecoder(r.Body).Decode(&putBody)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/experimental/mcp/forgeagent-gitea":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "pw", "general")
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "ws")
	servers, err := c.ListMCPServers(ctx, dir)
	if err != nil || len(servers) != 1 || servers[0].Name != "forgeagent-gitea" || servers[0].Status != "connected" {
		t.Fatalf("ListMCPServers = %+v err=%v", servers, err)
	}
	err = c.UpsertMCPServer(ctx, "forgeagent-gitea", dir, MCPRemoteConfig{
		Type: "remote", URL: "http://127.0.0.1:18080/mcp",
		Headers:  map[string]string{"Authorization": "Bearer tok"},
		Codemode: false,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer: %v", err)
	}
	if err := c.RemoveMCPServer(ctx, "forgeagent-gitea", dir); err != nil {
		t.Fatalf("RemoveMCPServer: %v", err)
	}
	if len(methods) != 3 || !strings.Contains(methods[0], "location%5Bdirectory%5D=") {
		t.Fatalf("methods = %v", methods)
	}
	cfg, _ := putBody["config"].(map[string]any)
	if cfg["type"] != "remote" || cfg["url"] != "http://127.0.0.1:18080/mcp" || cfg["oauth"] != false || cfg["codemode"] != false {
		t.Fatalf("put body = %v", putBody)
	}
}
