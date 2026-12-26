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
	}
	view := protoProjectView(in)
	if view.GetWorkdir() != "team/repo" || view.GetToolProfile() != settings.ToolProfileReadWrite || len(view.GetPermissions()) != 2 || view.GetPermissions()[1].GetAction() != "read" {
		t.Fatalf("proto view = %+v", view)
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
	// Secret-bearing fields must stay empty in views.
	if view.GetToken() != "" || view.GetBotToken() != "" || view.GetWebhookSecret() != "" {
		t.Fatalf("view leaked secret: %+v", view)
	}
	_ = v1.PermissionRule{}
}
