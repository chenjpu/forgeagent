package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func connectPost(t *testing.T, baseURL, procedure string, body any, auth bool) (*http.Response, []byte) {
	t.Helper()
	return doReq(t, "POST", baseURL+procedure, body, auth)
}

func TestControlConnectRPCSystemAndProjects(t *testing.T) {
	mem := newMemBackend()
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unauthenticated Connect request uses the Connect error code.
	resp, body := connectPost(t, ts.URL, "/forgeagent.v1.SystemService/GetOverview", map[string]any{}, false)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("unauth connect = %d %s", resp.StatusCode, body)
	}

	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.SystemService/Health", map[string]any{}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("connect health = %d %s", resp.StatusCode, body)
	}

	// PutProject creates a project through Connect, masks secrets and normalizes triggers.
	put := map[string]any{
		"project": map[string]any{
			"id": "remote", "name": "Remote", "giteaUrl": "https://git.example.com", "repo": "o/r",
			"botUsername": "@Bot", "token": "operator-secret", "botToken": "bot-secret",
			"webhookSecret": "hook-secret",
			"triggers": map[string]any{
				"mentionNames": []string{"@Agent", "agent"}, "labels": []string{"ai-assist"},
				"onAssign": true,
			},
		},
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", put, true)
	if resp.StatusCode != 200 {
		t.Fatalf("connect put project = %d %s", resp.StatusCode, body)
	}
	for _, secret := range []string{"operator-secret", "bot-secret", "hook-secret"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("connect put leaked secret %q: %s", secret, body)
		}
	}
	var putResp struct {
		Project  map[string]any `json:"project"`
		Revision string         `json:"revision"`
	}
	if err := json.Unmarshal(body, &putResp); err != nil {
		t.Fatal(err)
	}
	if putResp.Project["id"] != "remote" || putResp.Project["botUsername"] != "Bot" ||
		putResp.Project["tokenSet"] != true || putResp.Project["botTokenSet"] != true ||
		putResp.Project["webhookSecretSet"] != true {
		t.Fatalf("connect project response = %s", body)
	}
	triggers, _ := putResp.Project["triggers"].(map[string]any)
	if triggers == nil || len(triggers["mentionNames"].([]any)) != 1 || triggers["mentionNames"].([]any)[0] != "@agent" {
		t.Fatalf("connect triggers = %+v", triggers)
	}
	if stored := mem.doc.Projects[0]; stored.Token != "operator-secret" || stored.BotToken != "bot-secret" || stored.WebhookSecret != "hook-secret" {
		t.Fatalf("connect stored project = %+v", stored)
	}

	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.ProjectService/ListProjects", map[string]any{}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"remote"`) || strings.Contains(string(body), "operator-secret") {
		t.Fatalf("connect list projects = %d %s", resp.StatusCode, body)
	}

	// Worker online settings: managed project list + default model.
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.WorkerService/UpdateWorkerSettings", map[string]any{
		"workerId": "worker-1",
		"settings": map[string]any{"projects": []string{" remote ", "remote"}, "model": "agnes/agnes-2.0-flash"},
	}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"agnes/agnes-2.0-flash"`) {
		t.Fatalf("update worker settings = %d %s", resp.StatusCode, body)
	}
	if ws := mem.doc.Workers["worker-1"]; len(ws.Projects) != 1 || ws.Projects[0] != "remote" || ws.Model != "agnes/agnes-2.0-flash" {
		t.Fatalf("stored worker settings = %+v", mem.doc.Workers)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.WorkerService/ListWorkers", map[string]any{}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"worker-1"`) || !strings.Contains(string(body), `"agnes/agnes-2.0-flash"`) {
		t.Fatalf("list workers settings = %d %s", resp.StatusCode, body)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.WorkerService/UpdateWorkerSettings", map[string]any{
		"workerId": "worker-1", "settings": map[string]any{"model": "bad-model"},
	}, true)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"invalid_argument"`) {
		t.Fatalf("invalid worker settings = %d %s", resp.StatusCode, body)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.WorkerService/UpdateWorkerSettings", map[string]any{
		"workerId": "worker-1", "settings": map[string]any{},
	}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("clear worker settings = %d %s", resp.StatusCode, body)
	}
	if _, ok := mem.doc.Workers["worker-1"]; ok {
		t.Fatalf("empty worker settings should be removed: %+v", mem.doc.Workers)
	}

	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.SystemService/GetOverview", map[string]any{}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"projects":1`) {
		t.Fatalf("connect overview = %d %s", resp.StatusCode, body)
	}

	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.StateService/GetState", map[string]any{}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("connect state = %d %s", resp.StatusCode, body)
	}

	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.DLQService/ListDLQ", map[string]any{}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"supported":true`) {
		t.Fatalf("connect dlq list = %d %s", resp.StatusCode, body)
	}

	// Legacy REST endpoints remain compatible while the React console uses Connect.
	if resp, _ := doReq(t, "GET", ts.URL+"/api/overview", nil, true); resp.StatusCode != 200 {
		t.Fatalf("legacy rest overview = %d", resp.StatusCode)
	}
}
