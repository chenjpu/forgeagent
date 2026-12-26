package worker

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestParseConfigResolvesEnvAndDefaults(t *testing.T) {
	t.Setenv("TEST_OC_PASSWORD", "oc-secret")

	raw := `{
		"opencode": {"url": "http://127.0.0.1:28894", "password_env": "TEST_OC_PASSWORD"},
		"projects": [{
			"id": "demo",
			"gitea_url": "https://git.example.com/",
			"repo": "owner/repo",
			"token": "token-value",
			"triggers": {
				"mention_names": ["Bot", "@bot"],
				"slash_commands": ["agent", "/agent"],
				"labels": ["ai-assist", "AI-Assist"],
				"label_prompts": {"AI-Assist": "  Do the task.  "}
			}
		}]
	}`
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.NATSURL != "nats://127.0.0.1:4222" {
		t.Errorf("NATSURL = %q", cfg.NATSURL)
	}
	if cfg.WorkerID != "" {
		t.Errorf("WorkerID from ParseConfig = %q, want empty until LoadConfig resolves identity", cfg.WorkerID)
	}
	if cfg.HeartbeatPeriod() != 15*time.Second || cfg.WaitTimeout() != 3*time.Minute || cfg.RetryBackoff() != 2*time.Second {
		t.Errorf("unexpected defaults: hb=%s wait=%s backoff=%s", cfg.HeartbeatPeriod(), cfg.WaitTimeout(), cfg.RetryBackoff())
	}
	if cfg.Retry.MaxAttempts != 3 {
		t.Errorf("MaxAttempts = %d, want 3", cfg.Retry.MaxAttempts)
	}
	if cfg.KVPrefix != "forgeagent" || cfg.DLQRetention() != 7*24*time.Hour || cfg.SweepPeriod() != 30*time.Second {
		t.Errorf("unexpected event stream defaults: prefix=%q dlq=%s sweep=%s", cfg.KVPrefix, cfg.DLQRetention(), cfg.SweepPeriod())
	}
	es := cfg.EventStreamConfig()
	if es.Prefix != "forgeagent" || es.EventTTL != 24*time.Hour || es.AckWait != 30*time.Second || es.MaxDeliver != 5 {
		t.Errorf("EventStreamConfig defaults = %+v", es)
	}
	if cfg.InflightTTL() != 48*time.Hour {
		t.Errorf("InflightTTL = %s, want 48h", cfg.InflightTTL())
	}
	if cfg.OpenCode.Password != "oc-secret" || cfg.OpenCode.Agent != "general" {
		t.Errorf("opencode config not resolved: %+v", cfg.OpenCode)
	}
	p := cfg.Projects[0]
	if p.Token != "token-value" || p.GiteaURL != "https://git.example.com" {
		t.Errorf("project secrets/url not resolved: token=%q url=%q", p.Token, p.GiteaURL)
	}
	if len(p.Triggers.MentionNames) != 1 || p.Triggers.MentionNames[0] != "@bot" {
		t.Errorf("mention names = %v", p.Triggers.MentionNames)
	}
	if len(p.Triggers.SlashCommands) != 1 || p.Triggers.SlashCommands[0] != "/agent" {
		t.Errorf("slash commands = %v", p.Triggers.SlashCommands)
	}
	if len(p.Triggers.Labels) != 1 || p.Triggers.Labels[0] != "ai-assist" {
		t.Errorf("labels = %v", p.Triggers.Labels)
	}
	if p.Triggers.LabelPrompts["ai-assist"] != "Do the task." {
		t.Errorf("label prompts = %v", p.Triggers.LabelPrompts)
	}
}

func TestParseConfigRejectsBadConfig(t *testing.T) {
	valid := `{
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t"}]
	}`
	if _, err := ParseConfig([]byte(valid)); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]string{
		"no projects":        `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[]}`,
		"missing token":      `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r"}]}`,
		"bad project id":     `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"Demo!","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"duplicate project":  `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"},{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"bad repo":           `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"nope","token":"t"}]}`,
		"missing gitea url":  `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","repo":"o/r","token":"t"}]}`,
		"ignored legacy env": `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token_env":"TEST_MISSING_ENV"}]}`,
		"bad heartbeat":      `{"heartbeat_interval":"nope","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"remote no password": `{"opencode":{"url":"https://opencode.example.com"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"bad worker id":      `{"worker_id":"bad,id","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(raw)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}

func TestParseConfigEventStreamOverridesAndValidation(t *testing.T) {
	base := func(extra string) string {
		return `{
			"kv_prefix": "demo",
			"event_ttl": "10s",
			"ack_wait": "2s",
			"max_deliver": 4,
			"dlq_ttl": "1h",
			"sweep_interval": "5s",
			"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
			"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t"}]` + extra + `}`
	}
	cfg, err := ParseConfig([]byte(base("")))
	if err != nil {
		t.Fatalf("ParseConfig overrides: %v", err)
	}
	es := cfg.EventStreamConfig()
	if es.Prefix != "demo" || es.EventTTL != 10*time.Second || es.AckWait != 2*time.Second || es.MaxDeliver != 4 {
		t.Fatalf("EventStreamConfig = %+v", es)
	}
	if cfg.InflightTTL() != 24*time.Hour+10*time.Second {
		t.Fatalf("InflightTTL = %s", cfg.InflightTTL())
	}
	if cfg.DLQRetention() != time.Hour || cfg.SweepPeriod() != 5*time.Second {
		t.Fatalf("dlq/sweep = %s/%s", cfg.DLQRetention(), cfg.SweepPeriod())
	}

	replace := func(old, new string) string {
		raw := base("")
		for i := 0; i+len(old) <= len(raw); i++ {
			if raw[i:i+len(old)] == old {
				return raw[:i] + new + raw[i+len(old):]
			}
		}
		t.Fatalf("substring %q not found", old)
		return ""
	}
	for name, raw := range map[string]string{
		"bad prefix":           replace(`"kv_prefix": "demo"`, `"kv_prefix": "bad prefix"`),
		"bad event_ttl":        replace(`"event_ttl": "10s"`, `"event_ttl": "0s"`),
		"parse event_ttl":      replace(`"event_ttl": "10s"`, `"event_ttl": "nope"`),
		"bad ack_wait":         replace(`"ack_wait": "2s"`, `"ack_wait": "-1s"`),
		"negative max_deliver": replace(`"max_deliver": 4`, `"max_deliver": -1`),
		"huge max_deliver":     replace(`"max_deliver": 4`, `"max_deliver": 1001`),
		"bad dlq_ttl":          replace(`"dlq_ttl": "1h"`, `"dlq_ttl": "0s"`),
		"bad sweep_interval":   replace(`"sweep_interval": "5s"`, `"sweep_interval": "nope"`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(raw)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}

func TestParseConfigRegistrationModeAndLegacyWarning(t *testing.T) {
	t.Setenv("TEST_AGENT_TOKEN", "agent-secret-token")
	raw := `{
		"control_url": " http://127.0.0.1:18788/ ",
		"worker_id": " worker-1 ",
		"worker_token_env": "TEST_AGENT_TOKEN",
		"worker_token": "literal-ignored",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": []
	}`
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig registration: %v", err)
	}
	if !cfg.IsRegistrationMode() || cfg.ControlURL != "http://127.0.0.1:18788" {
		t.Fatalf("registration mode = %v control_url=%q", cfg.IsRegistrationMode(), cfg.ControlURL)
	}
	if cfg.WorkerTokenValue() != "agent-secret-token" || cfg.WorkerID != "worker-1" {
		t.Fatalf("resolved worker identity/token = %q/%q", cfg.WorkerID, cfg.WorkerTokenValue())
	}
	if cfg.LegacyCompatWarning() != "" {
		t.Fatalf("registration mode warning = %q", cfg.LegacyCompatWarning())
	}
	if strings.Contains(cfg.LegacyCompatWarning(), "agent-secret-token") {
		t.Fatal("warning leaked worker token")
	}

	bad := map[string]string{
		"missing token":      `{"control_url":"http://127.0.0.1:18788","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[]}`,
		"empty env token":    `{"control_url":"http://127.0.0.1:18788","worker_token_env":"TEST_MISSING_AGENT_ENV","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[]}`,
		"bad control url":    `{"control_url":"not-a-url","worker_token":"t","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[]}`,
		"file store control": `{"control_url":"http://127.0.0.1:18788","worker_token":"t","state_store":"file","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[]}`,
	}
	for name, body := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(body)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}

	legacy, err := ParseConfig([]byte(`{
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t"}]
	}`))
	if err != nil {
		t.Fatalf("ParseConfig legacy: %v", err)
	}
	if legacy.IsRegistrationMode() {
		t.Fatal("legacy config should not be registration mode")
	}
	warning := legacy.LegacyCompatWarning()
	if warning == "" || !strings.Contains(warning, "legacy") || !strings.Contains(warning, "token") {
		t.Fatalf("legacy warning = %q", warning)
	}
}

func TestParseConfigBotAccountCredentials(t *testing.T) {
	raw := `{
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [
			{"id": "dedicated", "gitea_url": "https://g", "repo": "o/r",
			 "token": "operator-token", "bot_token": "bot-token",
			 "bot_username": "@Agent-Bot"},
			{"id": "botonly", "gitea_url": "https://g", "repo": "o/r",
			 "bot_token": "literal-bot-token", "bot_username": "literal-bot"},
			{"id": "fallback", "gitea_url": "https://g", "repo": "o/r",
			 "token": "fallback-token"}
		]
	}`
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	byID := map[string]ProjectConfig{}
	for _, p := range cfg.Projects {
		byID[p.ID] = p
	}
	ded := byID["dedicated"]
	if ded.Token != "operator-token" || ded.BotToken != "bot-token" || ded.BotUsername != "Agent-Bot" {
		t.Fatalf("dedicated credentials = %+v", ded)
	}
	if workerGiteaToken(&ded) != "bot-token" {
		t.Fatalf("worker token should prefer bot token, got %q", workerGiteaToken(&ded))
	}
	only := byID["botonly"]
	if only.Token != "" || only.BotToken != "literal-bot-token" || workerGiteaToken(&only) != "literal-bot-token" {
		t.Fatalf("bot-only credentials = %+v", only)
	}
	fb := byID["fallback"]
	if fb.BotToken != "fallback-token" || workerGiteaToken(&fb) != "fallback-token" {
		t.Fatalf("fallback credentials = %+v", fb)
	}
}

func TestParseConfigGuardrailsDefaultsAndValidation(t *testing.T) {
	base := `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]`
	cfg, err := ParseConfig([]byte(base + `}`))
	if err != nil {
		t.Fatalf("ParseConfig defaults: %v", err)
	}
	if cfg.guardrails.maxConcurrent != 2 || cfg.guardrails.minTriggerInterval != 30*time.Second ||
		cfg.guardrails.maxPerMinute != 30 || cfg.guardrails.maxPerDay != 500 ||
		cfg.guardrails.maxFailures != 5 || cfg.guardrails.cooldown != 10*time.Minute {
		t.Fatalf("unexpected guardrail defaults: %+v", cfg.guardrails)
	}
	custom := base + `,"guardrails":{"max_concurrent_turns":4,"min_trigger_interval":"5s","max_triggers_per_minute":10,"max_triggers_per_day":100,"max_consecutive_failures":3,"cooldown":"2m"}}`
	cfg, err = ParseConfig([]byte(custom))
	if err != nil {
		t.Fatalf("ParseConfig custom: %v", err)
	}
	if cfg.guardrails.maxConcurrent != 4 || cfg.guardrails.minTriggerInterval != 5*time.Second ||
		cfg.guardrails.maxPerMinute != 10 || cfg.guardrails.maxPerDay != 100 ||
		cfg.guardrails.maxFailures != 3 || cfg.guardrails.cooldown != 2*time.Minute {
		t.Fatalf("unexpected custom guardrails: %+v", cfg.guardrails)
	}
	for name, raw := range map[string]string{
		"bad concurrency": base + `,"guardrails":{"max_concurrent_turns":100}}`,
		"bad interval":    base + `,"guardrails":{"min_trigger_interval":"nope"}}`,
		"negative rate":   base + `,"guardrails":{"max_triggers_per_minute":-1}}`,
		"bad cooldown":    base + `,"guardrails":{"cooldown":"0s"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(raw)); err == nil {
				t.Fatal("expected guardrails validation error")
			}
		})
	}
	disabled, err := ParseConfig([]byte(base + `,"guardrails":{"disable":true}}`))
	if err != nil || !disabled.guardrails.disable {
		t.Fatalf("disabled guardrails = %+v, %v", disabled.guardrails, err)
	}
}

func TestParseConfigWorkspaceAndPermissions(t *testing.T) {
	raw := `{
		"workspace_root": "  ./var/workspaces  ",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw",
			"permissions": [{"action": "*", "resource": "*", "effect": "DENY"}, {"action": "read", "resource": "*", "effect": "allow"}]},
		"projects": [{
			"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t",
			"workdir": "team/repo",
			"permissions": [{"action": "edit", "resource": "*", "effect": "allow"}]
		}]
	}`
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if !filepath.IsAbs(cfg.WorkspaceRootPath()) || filepath.Base(cfg.WorkspaceRootPath()) != "workspaces" {
		t.Fatalf("workspace root = %q", cfg.WorkspaceRootPath())
	}
	if len(cfg.OpenCode.Permissions) != 2 || cfg.OpenCode.Permissions[0].Effect != "deny" {
		t.Fatalf("opencode permissions = %+v", cfg.OpenCode.Permissions)
	}
	p := cfg.Projects[0]
	if p.Workdir != "team/repo" || len(p.Permissions) != 1 || p.Permissions[0].Action != "edit" {
		t.Fatalf("project workspace config = %+v", p)
	}

	withoutRoot := `{
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t", "workdir": "rel"}]
	}`
	if _, err := ParseConfig([]byte(withoutRoot)); err == nil {
		t.Fatal("expected relative workdir without workspace_root to be rejected")
	}
	cases := map[string]string{
		"dotdot workdir": `{"workspace_root":"./ws","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","workdir":"../escape"}]}`,
		"ask project":    `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","permissions":[{"action":"shell","resource":"*","effect":"ask"}]}]}`,
		"ask global":     `{"opencode":{"url":"http://127.0.0.1:1","password":"pw","permissions":[{"action":"shell","resource":"*","effect":"ask"}]},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"bad effect":     `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","permissions":[{"action":"shell","resource":"*","effect":"grant"}]}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(body)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}

func TestParseConfigToolProfiles(t *testing.T) {
	raw := `{
		"workspace_root": "./ws",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw",
			"tool_profile": " Read_Only ",
			"permissions": [{"action": "read", "resource": "*.env", "effect": "deny"}]},
		"projects": [{
			"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t",
			"tool_profile": "read_write",
			"permissions": [{"action": "shell", "resource": "git status *", "effect": "allow"}]
		}]
	}`
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.OpenCode.ToolProfile != settings.ToolProfileReadOnly || len(cfg.OpenCode.Permissions) != 1 || cfg.OpenCode.Permissions[0].Effect != "deny" {
		t.Fatalf("global tool policy = %q %+v", cfg.OpenCode.ToolProfile, cfg.OpenCode.Permissions)
	}
	p := cfg.Projects[0]
	if p.ToolProfile != settings.ToolProfileReadWrite || len(p.Permissions) != 1 || p.Permissions[0].Action != "shell" {
		t.Fatalf("project tool policy = %+v", p)
	}

	for name, body := range map[string]string{
		"bad global profile":  `{"opencode":{"url":"http://127.0.0.1:1","password":"pw","tool_profile":"root"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"read_only shell":     `{"opencode":{"url":"http://127.0.0.1:1","password":"pw","tool_profile":"read_only","permissions":[{"action":"shell","resource":"*","effect":"allow"}]},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"project deny_all":    `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","tool_profile":"deny_all","permissions":[{"action":"read","resource":"*","effect":"allow"}]}]}`,
		"bad project profile": `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","tool_profile":"all"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(body)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}

func TestParseConfigPublishSettings(t *testing.T) {
	valid := `{
		"workspace_root": "./ws",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{
			"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t",
			"tool_profile": "read_write",
			"publish": {"enabled": true, "base_branch": "main", "branch_prefix": "bot/"}
		}]
	}`
	cfg, err := ParseConfig([]byte(valid))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	p := cfg.Projects[0]
	if !p.Publish.Enabled || p.Publish.BaseBranch != "main" || p.Publish.BranchPrefix != "bot/" {
		t.Fatalf("publish config = %+v", p.Publish)
	}
	custom := `{
		"workspace_root": "./ws",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{
			"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t",
			"permissions": [{"action": "edit", "resource": "*", "effect": "allow"}],
			"publish": {"enabled": true}
		}]
	}`
	if _, err := ParseConfig([]byte(custom)); err != nil {
		t.Fatalf("custom edit publish rejected: %v", err)
	}
	disabled := `{
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t"}]
	}`
	if _, err := ParseConfig([]byte(disabled)); err != nil {
		t.Fatalf("disabled publish config rejected: %v", err)
	}
	for name, body := range map[string]string{
		"read_only publish": `{"workspace_root":"./ws","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","tool_profile":"read_only","publish":{"enabled":true}}]}`,
		"no workspace":      `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","tool_profile":"read_write","publish":{"enabled":true}}]}`,
		"bad branch prefix": `{"workspace_root":"./ws","opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","tool_profile":"read_write","publish":{"enabled":true,"branch_prefix":"bad prefix"}}]}`,
		"read_only global":  `{"workspace_root":"./ws","opencode":{"url":"http://127.0.0.1:1","password":"pw","tool_profile":"read_only"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","publish":{"enabled":true}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(body)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}

func TestLoadConfigWorkerIdentityInLaunchDirectory(t *testing.T) {
	base := func(extra string) string {
		return `{
			"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
			"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t"}]` + extra + `}`
	}
	writeConfig := func(t *testing.T, dir, body string) string {
		t.Helper()
		path := filepath.Join(dir, "worker.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("generated and reused in startup directory", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		path := writeConfig(t, dir, base(""))
		first, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("first LoadConfig: %v", err)
		}
		idFile := filepath.Join(dir, WorkerIDFileName)
		if first.WorkerID == "" || first.WorkerIDFile != idFile {
			t.Fatalf("first identity = %q file=%q, want file %q", first.WorkerID, first.WorkerIDFile, idFile)
		}
		data, err := os.ReadFile(idFile)
		if err != nil {
			t.Fatalf("read id file: %v", err)
		}
		persisted := strings.TrimSpace(string(data))
		if persisted != first.WorkerID {
			t.Fatalf("persisted id = %q, want %q", persisted, first.WorkerID)
		}
		second, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("second LoadConfig: %v", err)
		}
		if second.WorkerID != first.WorkerID || second.WorkerIDFile != idFile {
			t.Fatalf("reloaded identity = %q file=%q, want %q", second.WorkerID, second.WorkerIDFile, first.WorkerID)
		}
	})

	t.Run("different startup directory gets a different id", func(t *testing.T) {
		dirA, dirB := t.TempDir(), t.TempDir()
		t.Chdir(dirA)
		a, err := LoadConfig(writeConfig(t, dirA, base("")))
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(dirB)
		b, err := LoadConfig(writeConfig(t, dirB, base("")))
		if err != nil {
			t.Fatal(err)
		}
		if a.WorkerID == b.WorkerID {
			t.Fatalf("independent directories reused worker id %q", a.WorkerID)
		}
	})

	t.Run("explicit worker_id overrides local file", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		path := writeConfig(t, dir, base(`, "worker_id": " my-worker "`))
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.WorkerID != "my-worker" || cfg.WorkerIDFile != "" {
			t.Fatalf("explicit identity = %q file=%q", cfg.WorkerID, cfg.WorkerIDFile)
		}
		if _, err := os.Stat(filepath.Join(dir, WorkerIDFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("identity file should not be created with explicit worker_id: %v", err)
		}
	})

	t.Run("invalid persisted id is rejected", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		if err := os.WriteFile(filepath.Join(dir, WorkerIDFileName), []byte("bad,id\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(writeConfig(t, dir, base(""))); err == nil {
			t.Fatal("expected invalid persisted worker id to fail")
		}
	})
}

func TestParseConfigModel(t *testing.T) {
	raw := `{
		"worker_id": "worker-1",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw", "model": " agnes/agnes-2.0-flash "},
		"projects": [{
			"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t",
			"model": "WorkBuddy2API/workbuddy/deepseek-v4.1-flash"
		}]
	}`
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.OpenCode.Model != "agnes/agnes-2.0-flash" {
		t.Fatalf("opencode.model = %q", cfg.OpenCode.Model)
	}
	p := cfg.Projects[0]
	if p.Model != "WorkBuddy2API/workbuddy/deepseek-v4.1-flash" {
		t.Fatalf("project model = %q", p.Model)
	}
	for name, body := range map[string]string{
		"bad opencode model": `{"opencode":{"url":"http://127.0.0.1:1","password":"pw","model":"nope"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t"}]}`,
		"bad project model":  `{"opencode":{"url":"http://127.0.0.1:1","password":"pw"},"projects":[{"id":"demo","gitea_url":"https://g","repo":"o/r","token":"t","model":"provider/"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(body)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}
