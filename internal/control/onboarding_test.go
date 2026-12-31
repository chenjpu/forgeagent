package control

import (
	"encoding/base64"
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
		Publish:  settings.PublishConfig{Enabled: true},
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
		ProjectID      string `json:"projectId"`
		GiteaAvailable bool   `json:"giteaAvailable"`
		Checks         []struct {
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
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	labelsOK := false
	for _, c := range got.Checks {
		if c.Key == "labels" && c.OK {
			labelsOK = true
		}
	}
	missingAfter := false
	for _, l := range got.Labels {
		if !l.Present {
			missingAfter = true
		}
	}
	if missingAfter || !labelsOK {
		t.Fatalf("onboarding should pass after creating labels: %s", body)
	}
}

func TestOnboardingIssueMarkerPrefixMatchesPriorTemplateVersions(t *testing.T) {
	prefix := onboardingIssueMarkerPrefix("demo")
	for _, body := range []string{
		"<!-- forgeagent:onboarding project=demo template=v1 -->\n",
		"<!-- forgeagent:onboarding project=demo template=v2 -->\n",
	} {
		if !strings.Contains(body, prefix) {
			t.Fatalf("prefix %q should match %q", prefix, body)
		}
	}
	for _, body := range []string{
		"<!-- forgeagent:onboarding project=demo2 template=v1 -->\n",
		"<!-- forgeagent:onboarding project=other template=v1 -->\n",
	} {
		if strings.Contains(body, prefix) {
			t.Fatalf("prefix %q must not match %q", prefix, body)
		}
	}
}

func TestStartProjectOnboardingReusesV1IssueAndRefreshesBody(t *testing.T) {
	p := settings.Project{
		ID: "demo", Name: "Demo", GiteaURL: "http://placeholder", Repo: "o/r",
		Token: "read-token", BotToken: "bot-token", BotUsername: "bot",
		Publish:  settings.PublishConfig{Enabled: true},
		Triggers: settings.Triggers{MentionNames: []string{"@bot"}},
		Workflow: &settings.WorkflowConfig{Enabled: true, Design: &settings.DesignWorkflowConfig{}},
	}
	kitLabels := workflowKitLabelsForProject(p)
	createCalls, editCalls := 0, 0
	var updatedBody string
	giteaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "full_name": "o/r", "default_branch": "main"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/labels":
			out := make([]map[string]any, 0, len(kitLabels))
			for i, l := range kitLabels {
				color := l.color
				if len(color) > 0 && color[0] == '#' {
					color = color[1:]
				}
				out = append(out, map[string]any{"id": i + 1, "name": l.name, "color": color})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/"):
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"number": 55, "title": "[ForgeAgent] 项目接入：Demo", "state": "open",
				"body":     "<!-- forgeagent:onboarding project=demo template=v1 -->\nold template v1 body",
				"html_url": "https://git.example/o/r/issues/55",
			}})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/o/r/issues/55":
			editCalls++
			var in struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			updatedBody = in.Body
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 55, "title": "[ForgeAgent] 项目接入：Demo", "state": "open", "body": in.Body})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/issues":
			createCalls++
			http.Error(w, "should reuse existing onboarding issue", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer giteaSrv.Close()
	p.GiteaURL = giteaSrv.URL

	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{p}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	pub := &fakePublisher{}
	srv, err := NewServer(cfg, mem, pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adminAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/StartProjectOnboarding", adminAuth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != 200 {
		t.Fatalf("StartProjectOnboarding = %d %s", resp.StatusCode, body)
	}
	if createCalls != 0 || editCalls != 1 || !strings.Contains(string(body), `"issueNumber":55`) {
		t.Fatalf("reuse should refresh existing v1 issue: create=%d edit=%d body=%s", createCalls, editCalls, body)
	}
	for _, want := range []string{
		"forgeagent:onboarding project=demo template=v2",
		"forgeagent:workflow-template v2",
		"project=demo",
		"forgeagent:workflow-guide",
	} {
		if !strings.Contains(updatedBody, want) {
			t.Fatalf("refreshed onboarding body missing %q:\n%s", want, updatedBody)
		}
	}
}

func TestStartProjectOnboardingCreatesIssueAndPublishesEvent(t *testing.T) {
	p := settings.Project{
		ID: "demo", Name: "Demo", GiteaURL: "http://placeholder", Repo: "o/r",
		Token: "read-token", BotToken: "bot-token", BotUsername: "bot",
		Publish:  settings.PublishConfig{Enabled: true},
		Triggers: settings.Triggers{MentionNames: []string{"@bot"}},
		Workflow: &settings.WorkflowConfig{
			Enabled: true,
			Design:  &settings.DesignWorkflowConfig{},
			Implementation: &settings.ImplementationWorkflowConfig{
				Enabled: true, ClaimLabel: "status/in-progress",
			},
		},
	}
	kitLabels := workflowKitLabelsForProject(p)
	var createdBody string
	issueCreated := 0
	giteaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "full_name": "o/r", "default_branch": "main"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/labels":
			out := make([]map[string]any, 0, len(kitLabels))
			for i, l := range kitLabels {
				color := l.color
				if len(color) > 0 && color[0] == '#' {
					color = color[1:]
				}
				out = append(out, map[string]any{"id": i + 1, "name": l.name, "color": color})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/contents/AGENTS.md":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "file", "encoding": "base64", "path": "AGENTS.md",
				"content": base64.StdEncoding.EncodeToString([]byte("# Existing project rules\n")),
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/"):
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/issues":
			issueCreated++
			var in struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			createdBody = in.Body
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 77, "title": in.Title, "body": in.Body, "state": "open",
				"html_url": "https://git.example/o/r/issues/77",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer giteaSrv.Close()
	p.GiteaURL = giteaSrv.URL

	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{p}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	pub := &fakePublisher{}
	srv, err := NewServer(cfg, mem, pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adminAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/StartProjectOnboarding", adminAuth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != 200 {
		t.Fatalf("StartProjectOnboarding = %d %s", resp.StatusCode, body)
	}
	for _, want := range []string{
		"forgeagent:onboarding project=demo template=v2",
		"forgeagent:workflow-template v2",
		"project=demo",
		"forgeagent:design-summary:start",
		"forgeagent:pr-review-summary:start",
		"forgeagent:workflow-guide",
		"预留空 marker",
		"AGENTS.md", "接入模式：`partial`",
	} {
		if !strings.Contains(createdBody, want) {
			t.Fatalf("created issue body missing %q: count=%d body=%s", want, issueCreated, createdBody)
		}
	}
	if issueCreated != 1 {
		t.Fatalf("created issue count=%d body=%s", issueCreated, createdBody)
	}
	if strings.Contains(createdBody, "{{") || strings.Contains(createdBody, "}}") {
		t.Fatalf("created issue body contains unrendered template placeholder:\n%s", createdBody)
	}
	if !strings.Contains(string(body), `"issueNumber":77`) || !strings.Contains(string(body), `"mode":"partial"`) ||
		!strings.Contains(string(body), `"delivery":"onboarding-`) {
		t.Fatalf("start response = %s", body)
	}
	pub.mu.Lock()
	defer pub.mu.Unlock()
	if len(pub.payloads) != 1 || !strings.Contains(string(pub.payloads[0]), `"kind":"onboarding"`) ||
		!strings.Contains(string(pub.payloads[0]), `"number":77`) {
		t.Fatalf("published payloads = %+v", pub.payloads)
	}
}
