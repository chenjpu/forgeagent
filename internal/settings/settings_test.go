package settings

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeProviderDefaultsAndCompatibility(t *testing.T) {
	for raw, want := range map[string]string{
		"":          "gitea",
		"  GITEA ":  "gitea",
		"forgejo":   "gitea",
		" ForgeJo ": "gitea",
	} {
		got, err := NormalizeProvider(raw)
		if err != nil || got != want {
			t.Fatalf("NormalizeProvider(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"github", "gitlab", "bitbucket"} {
		if _, err := NormalizeProvider(raw); err == nil {
			t.Fatalf("NormalizeProvider(%q) should reject unsupported provider", raw)
		}
	}
}

func TestNormalizeGuardrailsDefaultsAndValidation(t *testing.T) {
	def, err := NormalizeGuardrails(&GuardrailsConfig{})
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if def.MaxConcurrentTurns != 2 || def.MinTriggerInterval != "30s" || def.MaxTriggersPerMinute != 30 ||
		def.MaxTriggersPerDay != 500 || def.MaxConsecutiveFailures != 5 || def.Cooldown != "10m" {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	custom, err := NormalizeGuardrails(&GuardrailsConfig{
		MaxConcurrentTurns: 1, MinTriggerInterval: " 5s ", MaxTriggersPerMinute: 10,
		MaxTriggersPerDay: 100, MaxConsecutiveFailures: 3, Cooldown: "2m",
	})
	if err != nil {
		t.Fatalf("custom: %v", err)
	}
	if custom.MaxConcurrentTurns != 1 || custom.MinTriggerInterval != "5s" || custom.MaxTriggersPerMinute != 10 ||
		custom.MaxTriggersPerDay != 100 || custom.MaxConsecutiveFailures != 3 || custom.Cooldown != "2m0s" {
		t.Fatalf("unexpected custom: %+v", custom)
	}
	if disabled, err := NormalizeGuardrails(&GuardrailsConfig{Disable: true}); err != nil || disabled == nil || !disabled.Disable {
		t.Fatalf("disabled = %+v, %v", disabled, err)
	}
	for name, raw := range map[string]*GuardrailsConfig{
		"bad concurrency": {MaxConcurrentTurns: 100},
		"bad interval":    {MinTriggerInterval: "nope"},
		"negative rate":   {MaxTriggersPerMinute: -1},
		"bad cooldown":    {Cooldown: "0s"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeGuardrails(raw); err == nil {
				t.Fatal("expected guardrails validation error")
			}
		})
	}
}

func TestNormalizePermissionsPreservesOrderAndValidates(t *testing.T) {
	in := []PermissionRule{
		{Action: " * ", Resource: " * ", Effect: " DENY "},
		{Action: "read", Resource: "*", Effect: "Allow"},
	}
	out, err := NormalizePermissions(in)
	if err != nil {
		t.Fatalf("NormalizePermissions: %v", err)
	}
	if len(out) != 2 || out[0].Effect != "deny" || out[1].Effect != "allow" || out[1].Action != "read" {
		t.Fatalf("unexpected rules: %+v", out)
	}
	if empty, err := NormalizePermissions(nil); err != nil || empty != nil {
		t.Fatalf("empty rules = %+v, %v", empty, err)
	}
	for name, bad := range map[string][]PermissionRule{
		"ask effect":     {{Action: "shell", Resource: "*", Effect: "ask"}},
		"unknown effect": {{Action: "shell", Resource: "*", Effect: "maybe"}},
		"missing action": {{Resource: "*", Effect: "allow"}},
		"missing res":    {{Action: "read", Effect: "allow"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizePermissions(bad); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestNormalizeToolPolicyProfiles(t *testing.T) {
	profile, rules, err := NormalizeToolPolicy(" Read_Only ", []PermissionRule{
		{Action: " read ", Resource: "*.env", Effect: " DENY "},
	})
	if err != nil {
		t.Fatalf("NormalizeToolPolicy: %v", err)
	}
	if profile != ToolProfileReadOnly || len(rules) != 1 || rules[0].Effect != "deny" {
		t.Fatalf("normalized = %q %+v", profile, rules)
	}
	// read_write/custom allow shell/edit rules (command/path whitelists).
	if _, _, err := NormalizeToolPolicy(ToolProfileReadWrite, []PermissionRule{{Action: "shell", Resource: "git status *", Effect: "allow"}}); err != nil {
		t.Fatalf("read_write shell allowlist rejected: %v", err)
	}
	if _, _, err := NormalizeToolPolicy(ToolProfileCustom, []PermissionRule{{Action: "shell", Resource: "*", Effect: "allow"}}); err != nil {
		t.Fatalf("custom shell allow rejected: %v", err)
	}
	if _, _, err := NormalizeToolPolicy("", []PermissionRule{{Action: "edit", Resource: "*", Effect: "allow"}}); err != nil {
		t.Fatalf("legacy raw rules rejected: %v", err)
	}

	for name, tc := range map[string]struct {
		profile string
		rules   []PermissionRule
	}{
		"unknown profile":    {profile: "superuser"},
		"read_only edit":     {profile: ToolProfileReadOnly, rules: []PermissionRule{{Action: "edit", Resource: "*", Effect: "allow"}}},
		"read_only shell":    {profile: ToolProfileReadOnly, rules: []PermissionRule{{Action: "shell", Resource: "git status *", Effect: "allow"}}},
		"read_only subagent": {profile: ToolProfileReadOnly, rules: []PermissionRule{{Action: "subagent", Resource: "*", Effect: "allow"}}},
		"deny_all allow":     {profile: ToolProfileDenyAll, rules: []PermissionRule{{Action: "read", Resource: "*", Effect: "allow"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := NormalizeToolPolicy(tc.profile, tc.rules); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	// read_only may still narrow access with deny rules.
	if _, _, err := NormalizeToolPolicy(ToolProfileReadOnly, []PermissionRule{{Action: "read", Resource: "*.env", Effect: "deny"}}); err != nil {
		t.Fatalf("read_only deny narrowing rejected: %v", err)
	}
}

func TestNormalizePublishConfig(t *testing.T) {
	out, err := NormalizePublishConfig(PublishConfig{Enabled: true, BaseBranch: " main ", BranchPrefix: "  "})
	if err != nil {
		t.Fatalf("NormalizePublishConfig: %v", err)
	}
	if !out.Enabled || out.BaseBranch != "main" || out.BranchPrefix != DefaultBranchPrefix {
		t.Fatalf("normalized publish = %+v", out)
	}
	if out, err := NormalizePublishConfig(PublishConfig{BranchPrefix: "bot/changes/"}); err != nil || out.BranchPrefix != "bot/changes/" {
		t.Fatalf("custom prefix = %+v, %v", out, err)
	}
	for name, bad := range map[string]PublishConfig{
		"space in base":   {BaseBranch: "main branch"},
		"dotdot base":     {BaseBranch: "main..evil"},
		"leading dash":    {BaseBranch: "-main"},
		"space in prefix": {BranchPrefix: "bad prefix/"},
		"double slash":    {BranchPrefix: "bad//prefix/"},
		"dot prefix":      {BranchPrefix: ".hidden/"},
		"lock suffix":     {BranchPrefix: "abc.lock/"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizePublishConfig(bad); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestNormalizeModelAndWorkerIDs(t *testing.T) {
	if got, err := NormalizeModel(" agnes/agnes-2.0-flash "); err != nil || got != "agnes/agnes-2.0-flash" {
		t.Fatalf("NormalizeModel = %q, %v", got, err)
	}
	if got, err := NormalizeModel(""); err != nil || got != "" {
		t.Fatalf("empty model = %q, %v", got, err)
	}
	for _, bad := range []string{"no-slash", "/id", "provider/", "bad model/id", "a/b c"} {
		if _, err := NormalizeModel(bad); err == nil {
			t.Errorf("NormalizeModel(%q) accepted invalid value", bad)
		}
	}
	if _, err := NormalizeWorkerID("bad,id"); err == nil {
		t.Fatal("expected comma in worker id to be rejected")
	}
	if id, err := NormalizeWorkerID(" local-ronglabel-1 "); err != nil || id != "local-ronglabel-1" {
		t.Fatalf("NormalizeWorkerID = %q, %v", id, err)
	}
	ws, err := NormalizeWorkerSettings(WorkerSettings{
		Projects: []string{" demo ", "zuoke", "demo", ""},
		Model:    " agnes/agnes-2.0-flash ",
	})
	if err != nil || len(ws.Projects) != 2 || ws.Projects[0] != "demo" || ws.Model != "agnes/agnes-2.0-flash" {
		t.Fatalf("NormalizeWorkerSettings = %+v, %v", ws, err)
	}
	if _, err := NormalizeWorkerSettings(WorkerSettings{Projects: []string{"Bad ID"}}); err == nil {
		t.Fatal("expected invalid project id to be rejected")
	}
	if _, err := NormalizeWorkerSettings(WorkerSettings{Model: "nope"}); err == nil {
		t.Fatal("expected invalid worker model to be rejected")
	}
	doc := Document{Workers: map[string]WorkerSettings{"worker-1": ws}}
	if got := doc.WorkerConfig("worker-1"); len(got.Projects) != 2 || got.Model != ws.Model {
		t.Fatalf("WorkerConfig = %+v", got)
	}
	if got := doc.WorkerConfig("worker-2"); len(got.Projects) != 0 || got.Model != "" {
		t.Fatalf("missing worker config = %+v", got)
	}
}

func TestAgentSettingsRolesAndPolicyMapping(t *testing.T) {
	if role, err := NormalizeAgentRole(""); err != nil || role != AgentRoleViewer {
		t.Fatalf("empty role = %q, %v", role, err)
	}
	if role, err := NormalizeAgentRole(" COMMITTER "); err != nil || role != AgentRoleCommitter {
		t.Fatalf("committer role = %q, %v", role, err)
	}
	if _, err := NormalizeAgentRole(AgentRoleEditor); err == nil {
		t.Fatal("reserved editor role must be rejected")
	}
	if _, err := NormalizeAgentRole("root"); err == nil {
		t.Fatal("unknown role must be rejected")
	}
	ws, err := NormalizeAgentSettings(AgentSettings{
		Projects: []string{" demo ", "demo", ""}, Model: " agnes/m ", Role: "committer",
	})
	if err != nil || ws.Role != AgentRoleCommitter || len(ws.Projects) != 1 || ws.Model != "agnes/m" {
		t.Fatalf("NormalizeAgentSettings = %+v err=%v", ws, err)
	}

	base := Project{
		ID: "demo", ToolProfile: ToolProfileReadWrite,
		Permissions: []PermissionRule{
			{Action: "edit", Resource: "*", Effect: "allow"},
			{Action: "shell", Resource: "git status *", Effect: "allow"},
			{Action: "read", Resource: "*.env", Effect: "deny"},
		},
		Publish: PublishConfig{Enabled: true, BranchPrefix: "bot/"},
	}
	viewer, err := ApplyAgentRole(base, AgentRoleViewer)
	if err != nil {
		t.Fatalf("ApplyAgentRole viewer: %v", err)
	}
	if viewer.ToolProfile != ToolProfileReadOnly || viewer.Publish.Enabled {
		t.Fatalf("viewer project = %+v", viewer)
	}
	for _, rule := range viewer.Permissions {
		if rule.Effect == "allow" && (rule.Action == "edit" || rule.Action == "shell") {
			t.Fatalf("viewer permissions retained blocked allow rule: %+v", viewer.Permissions)
		}
	}
	if len(viewer.Permissions) != 1 || viewer.Permissions[0].Effect != "deny" {
		t.Fatalf("viewer permissions = %+v", viewer.Permissions)
	}

	committer, err := ApplyAgentRole(base, AgentRoleCommitter)
	if err != nil {
		t.Fatalf("ApplyAgentRole committer: %v", err)
	}
	if committer.ToolProfile != ToolProfileReadWrite || !committer.Publish.Enabled || committer.Publish.BranchPrefix != "bot/" {
		t.Fatalf("committer project = %+v", committer)
	}
	if len(committer.Permissions) != len(base.Permissions) {
		t.Fatalf("committer permissions = %+v", committer.Permissions)
	}
	if _, err := ApplyAgentRole(base, AgentRoleEditor); err == nil {
		t.Fatal("ApplyAgentRole editor must fail")
	}
}

func TestValidateWorkdir(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "repo")
	for _, ok := range []string{"", "repo", "team/repo", "repo-one", abs} {
		if err := ValidateWorkdir(ok); err != nil {
			t.Errorf("ValidateWorkdir(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{".", "..", "../escape", "a/../../escape"} {
		if err := ValidateWorkdir(bad); err == nil {
			t.Errorf("ValidateWorkdir(%q) accepted traversal", bad)
		}
	}
	if err := ValidateWorkdir("bad\x00name"); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Errorf("NUL byte check = %v", err)
	}
}

func TestNormalizeWorkflowConfigDefaultsAndValidation(t *testing.T) {
	out, err := NormalizeWorkflowConfig(&WorkflowConfig{
		Enabled: true, ParticipantsOnly: true,
		Design: &DesignWorkflowConfig{},
		PR:     &PRWorkflowConfig{AutoMerge: true, Cleanup: true},
	})
	if err != nil {
		t.Fatalf("NormalizeWorkflowConfig: %v", err)
	}
	if !out.Enabled || !out.ParticipantsOnly || out.Design == nil || out.PR == nil {
		t.Fatalf("workflow = %+v", out)
	}
	if out.Design.InProgressLabel != DefaultDesignInProgressLabel || out.Design.ReviewLabel != DefaultDesignReviewLabel || out.Design.ApprovedLabel != DefaultDesignApprovedLabel {
		t.Fatalf("design defaults = %+v", out.Design)
	}
	if out.PR.ReviewLabel != DefaultPRReviewLabel || out.PR.MergeMethod != "squash" || out.PR.AutoMergeDelay != DefaultPRAutoMergeDelay {
		t.Fatalf("pr defaults = %+v", out.PR)
	}
	if _, err := NormalizeWorkflowConfig(&WorkflowConfig{PR: &PRWorkflowConfig{AutoMergeDelay: "-1s"}}); err == nil {
		t.Fatal("expected negative auto_merge_delay rejection")
	}
	if _, err := NormalizeWorkflowConfig(&WorkflowConfig{PR: &PRWorkflowConfig{AutoMergeDelay: "25h"}}); err == nil {
		t.Fatal("expected >24h auto_merge_delay rejection")
	}
	if out, err := NormalizeWorkflowConfig(&WorkflowConfig{PR: &PRWorkflowConfig{AutoMergeDelay: "0s"}}); err != nil || out.PR.AutoMergeDelay != "0s" {
		t.Fatalf("auto_merge_delay 0s = %+v err=%v", out, err)
	}
	if len(out.PR.HighRiskPaths) == 0 || len(out.PR.MergeCommands) == 0 {
		t.Fatalf("pr defaults missing paths/commands: %+v", out.PR)
	}
	if _, err := NormalizeWorkflowConfig(&WorkflowConfig{Design: &DesignWorkflowConfig{InProgressLabel: "x", ReviewLabel: "X"}}); err == nil {
		t.Fatal("expected duplicate design label error")
	}
	if _, err := NormalizeWorkflowConfig(&WorkflowConfig{PR: &PRWorkflowConfig{MergeMethod: "fast-forward"}}); err == nil {
		t.Fatal("expected invalid merge method error")
	}
	if nilOut, err := NormalizeWorkflowConfig(nil); err != nil || nilOut != nil {
		t.Fatalf("nil workflow = %+v, %v", nilOut, err)
	}
}

func TestNormalizeWorkflowConfigImplementation(t *testing.T) {
	out, err := NormalizeWorkflowConfig(&WorkflowConfig{
		Enabled:        true,
		Design:         &DesignWorkflowConfig{},
		Implementation: &ImplementationWorkflowConfig{ClaimLabel: "  ", Prompt: " implement "},
	})
	if err != nil {
		t.Fatalf("NormalizeWorkflowConfig: %v", err)
	}
	if out.Implementation == nil || out.Implementation.ClaimLabel != DefaultImplementationClaimLabel || out.Implementation.Prompt != "implement" {
		t.Fatalf("implementation defaults = %+v", out.Implementation)
	}
	if _, err := NormalizeWorkflowConfig(&WorkflowConfig{
		Design:         &DesignWorkflowConfig{},
		Implementation: &ImplementationWorkflowConfig{Enabled: true, ClaimLabel: DefaultDesignApprovedLabel},
	}); err == nil {
		t.Fatal("implementation claim label must not collide with design labels")
	}
}

func TestNormalizeMCPConfig(t *testing.T) {
	cfg, err := NormalizeMCPConfig(&MCPConfig{Enabled: true, URL: " http://127.0.0.1:18080/mcp "})
	if err != nil {
		t.Fatalf("NormalizeMCPConfig: %v", err)
	}
	if cfg.ServerName != DefaultMCPServerName || cfg.URL != "http://127.0.0.1:18080/mcp" || len(cfg.AllowedTools) == 0 {
		t.Fatalf("normalized mcp = %+v", cfg)
	}
	if _, err := NormalizeMCPConfig(&MCPConfig{Enabled: true, URL: "file:///tmp/x"}); err == nil {
		t.Fatal("non-http mcp url accepted")
	}
	if _, err := NormalizeMCPConfig(&MCPConfig{Enabled: true}); err == nil {
		t.Fatal("enabled mcp without url accepted")
	}
	if _, err := NormalizeMCPConfig(&MCPConfig{Enabled: true, URL: "http://x/mcp", ServerName: "bad name"}); err == nil {
		t.Fatal("invalid mcp server name accepted")
	}
	raw := AgentSettings{Projects: []string{"demo"}, Role: AgentRoleViewer, MCP: &MCPConfig{Enabled: true, URL: "http://x/mcp", Token: " secret ", AllowedTools: []string{" issue_read ", "issue_read", ""}}}
	ws, err := NormalizeAgentSettings(raw)
	if err != nil || ws.MCP == nil || ws.MCP.Token != "secret" || len(ws.MCP.AllowedTools) != 1 || ws.MCP.AllowedTools[0] != "issue_read" {
		t.Fatalf("NormalizeAgentSettings mcp = %+v err=%v", ws.MCP, err)
	}
}
