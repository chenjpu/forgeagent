package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestBuildWorkflowKitTemplatesAndLabelManifest(t *testing.T) {
	p := settings.Project{
		ID: "demo", Name: "Demo Project", Repo: "AI/demo", BotUsername: "opencode",
		Token: "operator-secret-xyz", BotToken: "bot-secret-abc", WebhookSecret: "hook-secret-def",
		Triggers: settings.Triggers{
			MentionNames:  []string{"@agent"},
			SlashCommands: []string{"/agent"},
			Labels:        []string{"ai-assist", "needs-ai"},
		},
		Publish: settings.PublishConfig{BranchPrefix: "bot/"},
		Workflow: &settings.WorkflowConfig{
			Enabled: true,
			Design: &settings.DesignWorkflowConfig{
				InProgressLabel: "wf/designing",
				ReviewLabel:     "wf/design-review",
				ApprovedLabel:   "wf/design-approved",
				StartCommands:   []string{"start-work"},
				ConfirmCommands: []string{"ship-it"},
			},
			PR: &settings.PRWorkflowConfig{
				ReviewLabel:    "wf/human-review",
				AutoMerge:      true,
				AutoMergeDelay: "2m",
				MergeMethod:    "squash",
				MergeCommands:  []string{"lgtm", "/merge"},
				HighRiskPaths:  []string{"internal/auth/", "migrations/"},
			},
		},
	}
	now := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	kit, err := buildWorkflowKit(p, now)
	if err != nil {
		t.Fatalf("buildWorkflowKit: %v", err)
	}
	if kit.ProjectID != "demo" || !strings.HasPrefix(kit.TemplateVersion, workflowKitTemplateVersion+"-") ||
		kit.GeneratedAt != now.Format(time.RFC3339) {
		t.Fatalf("kit metadata = %+v", kit)
	}
	if len(kit.Files) != 3 {
		t.Fatalf("files = %d, want 3", len(kit.Files))
	}
	files := map[string]workflowKitFile{}
	for _, f := range kit.Files {
		files[f.Path] = f
		if f.Path != "labels.json" && !strings.Contains(f.Content, "<!-- forgeagent:workflow-template "+kit.TemplateVersion+" project=demo -->") {
			t.Fatalf("file %s missing effective template marker %q", f.Path, kit.TemplateVersion)
		}
		for _, secret := range []string{"operator-secret-xyz", "bot-secret-abc", "hook-secret-def"} {
			if strings.Contains(f.Content, secret) {
				t.Fatalf("file %s leaked secret %q", f.Path, secret)
			}
		}
		if strings.Contains(f.Content, "{{") || strings.Contains(f.Content, "}}") {
			t.Fatalf("file %s contains unrendered template placeholder:\n%s", f.Path, f.Content)
		}
	}
	agents, ok := files["AGENTS.md"]
	if !ok {
		t.Fatal("missing AGENTS.md")
	}
	for _, want := range []string{
		"AI/demo", "@opencode", "`@agent`", "`/agent`", "`ai-assist`", "`needs-ai`",
		"`wf/designing`", "`wf/design-review`", "`wf/design-approved`", "`wf/human-review`",
		"`start-work`", "`ship-it`", "`lgtm`", "`/merge`", "`internal/auth/`", "`migrations/`", "`bot/`",
		"冷静期 `2m`", "forgeagent:workflow-guide", "forgeagent:design-summary", "forgeagent:pr-review-summary",
		"## 本版修订摘要（rN）", "## 本轮评审处理摘要", "上一版设计", "顶部预留空 marker",
		"人类确认", "不得自行推断批准", "单写者", "status/in-progress",
	} {
		if !strings.Contains(agents.Content, want) {
			t.Fatalf("AGENTS.md missing %q:\n%s", want, agents.Content)
		}
	}
	skill, ok := files[".opencode/skills/forgeagent-workflow/SKILL.md"]
	if !ok || !strings.Contains(skill.Content, "name: forgeagent-workflow") ||
		!strings.Contains(skill.Content, "`wf/design-approved`") {
		t.Fatalf("SKILL.md = %+v", skill)
	}
	for _, want := range []string{
		"`start-work`", "`ship-it`", "forgeagent:workflow-guide",
		"forgeagent:design-summary", "forgeagent:pr-review-summary",
		"## 本版修订摘要（rN）", "## 本轮评审处理摘要", "顶部预留空 marker",
	} {
		if !strings.Contains(skill.Content, want) {
			t.Fatalf("SKILL.md missing %q:\n%s", want, skill.Content)
		}
	}
	labelsFile, ok := files["labels.json"]
	if !ok {
		t.Fatal("missing labels.json")
	}
	var manifest struct {
		TemplateVersion string             `json:"template_version"`
		ProjectID       string             `json:"project_id"`
		Repo            string             `json:"repo"`
		Labels          []workflowKitLabel `json:"labels"`
	}
	if err := json.Unmarshal([]byte(labelsFile.Content), &manifest); err != nil {
		t.Fatalf("labels.json invalid: %v\n%s", err, labelsFile.Content)
	}
	if manifest.TemplateVersion != kit.TemplateVersion || manifest.ProjectID != "demo" || manifest.Repo != "AI/demo" {
		t.Fatalf("labels.json metadata = %+v", manifest)
	}
	names := map[string]workflowKitLabel{}
	for _, l := range manifest.Labels {
		names[l.Name] = l
		if !strings.HasPrefix(l.Color, "#") || len(l.Color) != 7 {
			t.Fatalf("label %s invalid color %q", l.Name, l.Color)
		}
	}
	for _, want := range []string{"wf/designing", "wf/design-review", "wf/design-approved", "wf/human-review", "needs-ai", "risk/L", "type/feature"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("labels.json missing %q: %+v", want, manifest.Labels)
		}
	}
	if len(kit.Labels) != len(manifest.Labels) {
		t.Fatalf("structured labels = %d, manifest labels = %d", len(kit.Labels), len(manifest.Labels))
	}
}

func TestGetWorkflowKitRPCTemplateExport(t *testing.T) {
	mem := newMemBackend()
	mem.doc = settings.Document{
		Revision: 1,
		Projects: []settings.Project{{
			ID: "demo", Name: "Demo", GiteaURL: "https://git.example.com", Repo: "AI/demo",
			BotUsername: "opencode", Token: "t",
			Triggers: settings.Triggers{MentionNames: []string{"@agent"}, SlashCommands: []string{"/agent"}},
			Workflow: &settings.WorkflowConfig{Enabled: true, Design: &settings.DesignWorkflowConfig{
				InProgressLabel: "status/design-in-progress",
				ReviewLabel:     "status/needs-design-review",
				ApprovedLabel:   "status/design-approved",
			}},
		}},
	}
	mem.hasDoc = true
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

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/GetWorkflowKit", adminAuth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GetWorkflowKit = %d %s", resp.StatusCode, body)
	}
	var out struct {
		ProjectID       string `json:"projectId"`
		TemplateVersion string `json:"templateVersion"`
		Labels          []struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"labels"`
		Files []struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode workflow kit %s: %v", body, err)
	}
	if out.ProjectID != "demo" || !strings.HasPrefix(out.TemplateVersion, workflowKitTemplateVersion+"-") || len(out.Files) != 3 || len(out.Labels) == 0 {
		t.Fatalf("workflow kit response = %+v", out)
	}
	if out.Files[0].Path != "AGENTS.md" || !strings.Contains(out.Files[0].Content, "AI/demo") {
		t.Fatalf("workflow kit files = %+v", out.Files)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/GetWorkflowKit", adminAuth, map[string]any{"projectId": "missing"})
	if resp.StatusCode == http.StatusOK || !strings.Contains(string(body), "not_found") {
		t.Fatalf("missing project kit = %d %s", resp.StatusCode, body)
	}
}
