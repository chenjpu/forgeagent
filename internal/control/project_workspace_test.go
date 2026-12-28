package control

import (
	"testing"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestValidateProjectWorkspaceAndPermissions(t *testing.T) {
	p := settings.Project{
		ID: "demo", GiteaURL: "https://git.example.com", Repo: "o/r",
		Token: "t", WebhookSecret: "s",
		Workdir: " team/repo ",
		Permissions: []settings.PermissionRule{
			{Action: " * ", Resource: " * ", Effect: " DENY "},
			{Action: "read", Resource: "*", Effect: "Allow"},
		},
	}
	if err := validateProject(&p); err != nil {
		t.Fatalf("validateProject: %v", err)
	}
	if p.Workdir != "team/repo" || len(p.Permissions) != 2 || p.Permissions[0].Effect != "deny" || p.Permissions[1].Effect != "allow" {
		t.Fatalf("normalized project = %+v", p)
	}

	for name, mutate := range map[string]func(*settings.Project){
		"traversal workdir": func(p *settings.Project) { p.Workdir = "../escape" },
		"ask effect": func(p *settings.Project) {
			p.Permissions = []settings.PermissionRule{{Action: "shell", Resource: "*", Effect: "ask"}}
		},
		"empty action": func(p *settings.Project) {
			p.Permissions = []settings.PermissionRule{{Resource: "*", Effect: "allow"}}
		},
		"bad profile": func(p *settings.Project) { p.ToolProfile = "root" },
		"read_only conflict": func(p *settings.Project) {
			p.ToolProfile = settings.ToolProfileReadOnly
			p.Permissions = []settings.PermissionRule{{Action: "edit", Resource: "*", Effect: "allow"}}
		},
		"publish read_only": func(p *settings.Project) {
			p.Permissions = nil
			p.ToolProfile = settings.ToolProfileReadOnly
			p.Publish = settings.PublishConfig{Enabled: true}
		},
		"publish bad prefix": func(p *settings.Project) {
			p.Publish = settings.PublishConfig{Enabled: true, BranchPrefix: "bad prefix"}
		},
		"bad model": func(p *settings.Project) { p.Model = "not-a-model-ref" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := p
			mutate(&bad)
			if err := validateProject(&bad); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestWorkerSettingsNormalization(t *testing.T) {
	ws, err := settings.NormalizeWorkerSettings(settings.WorkerSettings{
		Projects: []string{" demo ", "zuoke", "demo", ""},
		Model:    " agnes/agnes-2.0-flash ",
	})
	if err != nil || len(ws.Projects) != 2 || ws.Projects[1] != "zuoke" || ws.Model != "agnes/agnes-2.0-flash" {
		t.Fatalf("NormalizeWorkerSettings = %+v, %v", ws, err)
	}
	if _, err := settings.NormalizeWorkerSettings(settings.WorkerSettings{Projects: []string{"Bad ID"}}); err == nil {
		t.Fatal("expected invalid project id error")
	}
	if _, err := settings.NormalizeWorkerSettings(settings.WorkerSettings{Model: "nope"}); err == nil {
		t.Fatal("expected invalid model error")
	}
}

func TestProjectWorkspaceProtoRoundTrip(t *testing.T) {
	in := settings.Project{
		ID: "demo", GiteaURL: "https://git.example.com", Repo: "o/r", Agent: "general",
		Workdir:     "team/repo",
		ToolProfile: settings.ToolProfileReadWrite,
		Permissions: []settings.PermissionRule{
			{Action: "*", Resource: "*", Effect: "deny"},
			{Action: "read", Resource: "*", Effect: "allow"},
		},
		Publish: settings.PublishConfig{Enabled: true, BaseBranch: "main", BranchPrefix: "forgeagent/"},
		Model:   "agnes/agnes-2.0-flash",
		Workflow: &settings.WorkflowConfig{
			Enabled: true, ParticipantsOnly: true,
			Design: &settings.DesignWorkflowConfig{InProgressLabel: "status/design-in-progress", ReviewLabel: "status/needs-design-review", ApprovedLabel: "status/design-approved", Prompt: "design prompt"},
			PR: &settings.PRWorkflowConfig{
				ReviewLabel: "status/needs-human-review", AutoMerge: true, MergeMethod: "squash", Cleanup: true, LabelNewPR: true,
				DefaultAssignees: []string{"alice"}, DefaultReviewers: []string{"bob"}, HighRiskPaths: []string{"internal/auth/"}, MergeCommands: []string{"可合并"},
			},
		},
	}
	view := protoProjectView(in)
	if view.GetWorkdir() != "team/repo" || view.GetToolProfile() != settings.ToolProfileReadWrite || len(view.GetPermissions()) != 2 || view.GetPermissions()[1].GetAction() != "read" {
		t.Fatalf("proto view = %+v", view)
	}
	if view.GetModel() != in.Model {
		t.Fatalf("proto model view = %+v", view)
	}
	if !view.GetPublish().GetEnabled() || view.GetPublish().GetBaseBranch() != "main" || view.GetPublish().GetBranchPrefix() != "forgeagent/" {
		t.Fatalf("proto publish view = %+v", view.GetPublish())
	}
	out := settingsProjectFromProto(view)
	if out.Workdir != in.Workdir || out.ToolProfile != in.ToolProfile || len(out.Permissions) != len(in.Permissions) || out.Permissions[0].Effect != "deny" || out.Permissions[1].Resource != "*" {
		t.Fatalf("round trip = %+v", out)
	}
	if out.Publish != in.Publish {
		t.Fatalf("publish round trip = %+v, want %+v", out.Publish, in.Publish)
	}
	if out.Model != in.Model {
		t.Fatalf("model round trip = %+v", out)
	}
	if out.Workflow == nil || !out.Workflow.Enabled || !out.Workflow.ParticipantsOnly || out.Workflow.Design == nil || out.Workflow.PR == nil {
		t.Fatalf("workflow round trip = %+v", out.Workflow)
	}
	if out.Workflow.Design.ReviewLabel != "status/needs-design-review" || out.Workflow.PR.ReviewLabel != "status/needs-human-review" || !out.Workflow.PR.AutoMerge || len(out.Workflow.PR.DefaultReviewers) != 1 || out.Workflow.PR.DefaultReviewers[0] != "bob" {
		t.Fatalf("workflow detail round trip = %+v", out.Workflow)
	}
	// Secret-bearing fields must stay empty in views.
	if view.GetToken() != "" || view.GetBotToken() != "" || view.GetWebhookSecret() != "" {
		t.Fatalf("view leaked secret: %+v", view)
	}
	_ = v1.PermissionRule{}
}
