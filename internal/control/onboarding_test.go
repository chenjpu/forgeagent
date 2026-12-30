package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestProjectOnboardingLabelCheckAndCreate(t *testing.T) {
	var mu sync.Mutex
	labels := map[string]bool{"status/design-approved": true}
	createCalls := 0
	giteaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/o/r/labels" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			out := make([]map[string]any, 0, len(labels))
			for name := range labels {
				out = append(out, map[string]any{"id": 1, "name": name, "color": "ededed"})
			}
			_ = json.NewEncoder(w).Encode(out)
		case http.MethodPost:
			createCalls++
			var in struct {
				Name  string `json:"name"`
				Color string `json:"color"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			labels[in.Name] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"id": createCalls + 10, "name": in.Name, "color": in.Color})
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	}))
	defer giteaSrv.Close()

	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", Name: "Demo", GiteaURL: giteaSrv.URL, Repo: "o/r",
		Token: "read-token", BotToken: "bot-token", BotUsername: "bot",
		Publish: settings.PublishConfig{Enabled: true},
		Triggers: settings.Triggers{MentionNames: []string{"@bot"}},
		Workflow: &settings.WorkflowConfig{
			Enabled: true,
			Design:  &settings.DesignWorkflowConfig{},
			Implementation: &settings.ImplementationWorkflowConfig{
				Enabled: true, ClaimLabel: "status/in-progress",
			},
		},
	}}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adminAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/GetProjectOnboarding", adminAuth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != 200 {
		t.Fatalf("GetProjectOnboarding = %d %s", resp.StatusCode, body)
	}
	var got struct {
		ProjectID       string `json:"projectId"`
		GiteaAvailable  bool   `json:"giteaAvailable"`
		Checks          []struct {
			Key     string `json:"key"`
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		} `json:"checks"`
		Labels []struct {
			Name    string `json:"name"`
			Present bool   `json:"present"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !got.GiteaAvailable {
		t.Fatalf("giteaAvailable=false body=%s", body)
	}
	foundMissing := false
	for _, l := range got.Labels {
		if l.Name == "status/in-progress" && !l.Present {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Fatalf("status/in-progress should be missing: %s", body)
	}
	checkFailed := false
	for _, c := range got.Checks {
		if c.Key == "labels" && !c.OK && strings.Contains(c.Message, "status/in-progress") {
			checkFailed = true
		}
	}
	if !checkFailed {
		t.Fatalf("labels check should report missing status/in-progress: %s", body)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/CreateMissingProjectLabels", adminAuth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != 200 {
		t.Fatalf("CreateMissingProjectLabels = %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"created"`) || !strings.Contains(string(body), "status/in-progress") {
		t.Fatalf("created labels response = %s", body)
	}
	mu.Lock()
	if !labels["status/in-progress"] || createCalls == 0 {
		t.Fatalf("missing label was not created: labels=%v calls=%d", labels, createCalls)
	}
	mu.Unlock()

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/GetProjectOnboarding", adminAuth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != 200 {
		t.Fatalf("GetProjectOnboarding after create = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), `"present":false`) || !strings.Contains(string(body), `"key":"labels","ok":true`) {
		t.Fatalf("onboarding should pass after creating labels: %s", body)
	}
}
