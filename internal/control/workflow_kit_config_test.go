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

func testWorkflowKitProject() settings.Project {
	return settings.Project{
		ID: "demo", Name: "Demo Project", Repo: "AI/demo", BotUsername: "opencode",
		Triggers: settings.Triggers{
			MentionNames:  []string{"@agent"},
			SlashCommands: []string{"/agent"},
			Labels:        []string{"ai-assist"},
		},
		Publish: settings.PublishConfig{BranchPrefix: "bot/"},
		Workflow: &settings.WorkflowConfig{
			Enabled: true,
			Design: &settings.DesignWorkflowConfig{
				StartCommands:   []string{"start-work"},
				ConfirmCommands: []string{"ship-it"},
			},
			Implementation: &settings.ImplementationWorkflowConfig{Enabled: true, ClaimLabel: "status/in-progress"},
			PR: &settings.PRWorkflowConfig{
				ReviewLabel:   "wf/human-review",
				MergeCommands: []string{"lgtm", "/merge"},
				HighRiskPaths: []string{"internal/auth/"},
			},
		},
	}
}

func TestWorkflowKitTemplateOverridesAndValidation(t *testing.T) {
	p := testWorkflowKitProject()
	now := time.Date(2026, 12, 31, 5, 0, 0, 0, time.UTC)
	base, err := buildWorkflowKit(p, now)
	if err != nil {
		t.Fatalf("default kit: %v", err)
	}
	if !strings.HasPrefix(base.TemplateVersion, "v2-") {
		t.Fatalf("default template version = %q", base.TemplateVersion)
	}
	customAgents := "# Custom {{.project_id}}\n\n- start: {{.start_command_text}}\n- label: `{{.design_approved}}`\n"
	override := &settings.WorkflowKitTemplatesConfig{AGENTSMD: customAgents}
	if err := validateWorkflowKitTemplatesConfig(override); err != nil {
		t.Fatalf("valid override rejected: %v", err)
	}
	kit, err := buildWorkflowKitWithTemplates(p, override, now)
	if err != nil {
		t.Fatalf("override kit: %v", err)
	}
	if kit.TemplateVersion == base.TemplateVersion || !strings.HasPrefix(kit.TemplateVersion, "v2-") {
		t.Fatalf("override version %q should differ from default %q", kit.TemplateVersion, base.TemplateVersion)
	}
	files := map[string]string{}
	for _, f := range kit.Files {
		files[f.Path] = f.Content
		if f.Path != "labels.json" && !strings.Contains(f.Content, "<!-- forgeagent:workflow-template "+kit.TemplateVersion+" project=demo -->") {
			t.Fatalf("file %s missing marker version %s:\n%s", f.Path, kit.TemplateVersion, f.Content)
		}
	}
	for _, want := range []string{"# Custom demo", "`start-work`", "`status/design-approved`"} {
		if !strings.Contains(files["AGENTS.md"], want) {
			t.Fatalf("custom AGENTS missing %q:\n%s", want, files["AGENTS.md"])
		}
	}
	if !strings.Contains(files[".opencode/skills/forgeagent-workflow/SKILL.md"], "# ForgeAgent Workflow Skill") {
		t.Fatalf("default SKILL should remain when only AGENTS is overridden:\n%s", files[".opencode/skills/forgeagent-workflow/SKILL.md"])
	}
	if !strings.Contains(files["labels.json"], `"template_version": "`+kit.TemplateVersion+`"`) {
		t.Fatalf("labels.json version mismatch:\n%s", files["labels.json"])
	}

	for name, bad := range map[string]*settings.WorkflowKitTemplatesConfig{
		"unknown placeholder": {AGENTSMD: "hello {{.missing_key}}"},
		"reserved marker":     {AGENTSMD: "<!-- forgeagent:workflow-template v2 project=demo -->"},
		"too large":           {AGENTSMD: strings.Repeat("x", settings.MaxWorkflowKitTemplateBytes+1)},
		"skill syntax":        {SkillMD: "{{if .impl_enabled}}missing end"},
	} {
		if err := validateWorkflowKitTemplatesConfig(bad); err == nil {
			t.Fatalf("%s: expected validation error", name)
		}
	}
	if got := normalizeWorkflowKitTemplatesConfig(&settings.WorkflowKitTemplatesConfig{AGENTSMD: defaultWorkflowKitAgentsTemplate, SkillMD: "  \n"}); got != nil {
		t.Fatalf("default/blank override should normalize to nil, got %+v", got)
	}
	if got := normalizeWorkflowKitTemplatesConfig(&settings.WorkflowKitTemplatesConfig{AGENTSMD: customAgents}); got == nil || got.AGENTSMD != customAgents {
		t.Fatalf("custom override lost in normalization: %+v", got)
	}
}

func TestWorkflowKitTemplatesConfigRPCs(t *testing.T) {
	mem := newMemBackend()
	p := testWorkflowKitProject()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{p}}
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

	type templateSet struct {
		AgentsMd          string `json:"agentsMd"`
		SkillMd           string `json:"skillMd"`
		OnboardingIssueMd string `json:"onboardingIssueMd"`
		WorkflowGuideMd   string `json:"workflowGuideMd"`
	}
	var got struct {
		Revision                string      `json:"revision"`
		Override                templateSet `json:"override"`
		Defaults                templateSet `json:"defaults"`
		EffectiveVersion        string      `json:"effectiveVersion"`
		AgentsOverridden        bool        `json:"agentsOverridden"`
		SkillOverridden         bool        `json:"skillOverridden"`
		OnboardingOverridden    bool        `json:"onboardingOverridden"`
		WorkflowGuideOverridden bool        `json:"workflowGuideOverridden"`
	}
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/GetWorkflowKitTemplates", adminAuth, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GetWorkflowKitTemplates = %d %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode get templates: %v\n%s", err, body)
	}
	if got.Revision != "1" || got.Override.AgentsMd != "" || got.Defaults.AgentsMd == "" || got.Defaults.WorkflowGuideMd == "" ||
		!strings.HasPrefix(got.EffectiveVersion, "v2-") || got.AgentsOverridden || got.SkillOverridden || got.OnboardingOverridden || got.WorkflowGuideOverridden {
		t.Fatalf("initial templates response = %+v", got)
	}
	defaultVersion := got.EffectiveVersion

	customAgents := "# Custom {{.project_id}}\n\n{{.repo}}\n"
	customGuide := "# Custom guide {{.project_id}}\n\n{{.repo}}\n"
	previewReq := map[string]any{
		"projectId":       "demo",
		"agentsMd":        customAgents,
		"workflowGuideMd": customGuide,
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/PreviewWorkflowKitTemplate", adminAuth, previewReq)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PreviewWorkflowKitTemplate = %d %s", resp.StatusCode, body)
	}
	var preview struct {
		EffectiveVersion string `json:"effectiveVersion"`
		Files            []struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &preview); err != nil {
		t.Fatalf("decode preview: %v\n%s", err, body)
	}
	if preview.EffectiveVersion == defaultVersion || !strings.HasPrefix(preview.EffectiveVersion, "v2-") {
		t.Fatalf("preview version = %q default=%q", preview.EffectiveVersion, defaultVersion)
	}
	previewFiles := map[string]string{}
	for _, f := range preview.Files {
		previewFiles[f.Path] = f.Content
	}
	for _, want := range []string{"# Custom demo", "AI/demo"} {
		if !strings.Contains(previewFiles["AGENTS.md"], want) {
			t.Fatalf("preview AGENTS missing %q:\n%s", want, previewFiles["AGENTS.md"])
		}
	}
	if !strings.Contains(previewFiles["onboarding-issue.md"], "forgeagent:onboarding project=demo template=v2-") {
		t.Fatalf("preview onboarding missing marker:\n%s", previewFiles["onboarding-issue.md"])
	}
	if !strings.Contains(previewFiles["workflow-guide.md"], "<!-- forgeagent:workflow-guide project=demo template=v2-") ||
		!strings.Contains(previewFiles["workflow-guide.md"], "# Custom guide demo") ||
		!strings.Contains(previewFiles["workflow-guide.md"], "AI/demo") {
		t.Fatalf("preview workflow guide missing marker/content:\n%s", previewFiles["workflow-guide.md"])
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/PreviewWorkflowKitTemplate", adminAuth, map[string]any{
		"projectId": "demo", "agentsMd": "{{.not_defined}}",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_argument") {
		t.Fatalf("invalid preview should fail invalid_argument: %d %s", resp.StatusCode, body)
	}

	updateReq := map[string]any{
		"expectedRevision":  1,
		"agentsMd":          customAgents,
		"skillMd":           "",
		"onboardingIssueMd": "",
		"workflowGuideMd":   customGuide,
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/UpdateWorkflowKitTemplates", adminAuth, updateReq)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("UpdateWorkflowKitTemplates = %d %s", resp.StatusCode, body)
	}
	var updated struct {
		Revision         string      `json:"revision"`
		Override         templateSet `json:"override"`
		EffectiveVersion string      `json:"effectiveVersion"`
	}
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatalf("decode update: %v\n%s", err, body)
	}
	if updated.Revision != "2" || updated.Override.AgentsMd != customAgents || updated.Override.WorkflowGuideMd != customGuide || updated.EffectiveVersion != preview.EffectiveVersion {
		t.Fatalf("updated response = %+v (preview version %q)", updated, preview.EffectiveVersion)
	}
	saved, found, err := mem.LoadPlatformConfig()
	if err != nil || !found || saved.Revision != 2 || saved.WorkflowKitTemplates == nil || saved.WorkflowKitTemplates.AGENTSMD != customAgents || saved.WorkflowKitTemplates.WorkflowGuideMD != customGuide {
		t.Fatalf("saved document = %+v found=%v err=%v", saved, found, err)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/GetWorkflowKitTemplates", adminAuth, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Get after update = %d %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Revision != "2" || got.Override.AgentsMd != customAgents || got.Override.WorkflowGuideMd != customGuide ||
		!got.AgentsOverridden || !got.WorkflowGuideOverridden || got.SkillOverridden || got.EffectiveVersion != preview.EffectiveVersion {
		t.Fatalf("get after update = %+v", got)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/UpdateWorkflowKitTemplates", adminAuth, map[string]any{
		"expectedRevision": 1, "agentsMd": customAgents,
	})
	if resp.StatusCode == http.StatusOK || !strings.Contains(string(body), "failed_precondition") {
		t.Fatalf("stale revision should fail precondition: %d %s", resp.StatusCode, body)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/UpdateWorkflowKitTemplates", adminAuth, map[string]any{
		"expectedRevision": 2, "agentsMd": "{{.bad_key}}",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_argument") {
		t.Fatalf("invalid update should fail invalid_argument: %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/UpdateWorkflowKitTemplates", adminAuth, map[string]any{
		"expectedRevision": 2, "workflowGuideMd": "{{.bad_key}}",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_argument") {
		t.Fatalf("invalid guide update should fail invalid_argument: %d %s", resp.StatusCode, body)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ResetWorkflowKitTemplate", adminAuth, map[string]any{
		"expectedRevision": 2, "template": "agents_md",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ResetWorkflowKitTemplate = %d %s", resp.StatusCode, body)
	}
	var reset struct {
		Revision         string      `json:"revision"`
		Override         templateSet `json:"override"`
		EffectiveVersion string      `json:"effectiveVersion"`
	}
	if err := json.Unmarshal(body, &reset); err != nil {
		t.Fatal(err)
	}
	if reset.Revision != "3" || reset.Override.AgentsMd != "" || reset.Override.WorkflowGuideMd != customGuide {
		t.Fatalf("reset agents response = %+v", reset)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ResetWorkflowKitTemplate", adminAuth, map[string]any{
		"expectedRevision": 3, "template": "workflow_guide_md",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Reset workflow guide = %d %s", resp.StatusCode, body)
	}
	reset = struct {
		Revision         string      `json:"revision"`
		Override         templateSet `json:"override"`
		EffectiveVersion string      `json:"effectiveVersion"`
	}{}
	if err := json.Unmarshal(body, &reset); err != nil {
		t.Fatal(err)
	}
	if reset.Revision != "4" || reset.Override.WorkflowGuideMd != "" || reset.EffectiveVersion != defaultVersion {
		t.Fatalf("reset guide response = %+v default=%q", reset, defaultVersion)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ResetWorkflowKitTemplate", adminAuth, map[string]any{
		"expectedRevision": 4, "template": "unknown",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_argument") {
		t.Fatalf("unknown reset key should fail invalid_argument: %d %s", resp.StatusCode, body)
	}
}
