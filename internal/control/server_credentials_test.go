package control

import (
	"os"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestMain(m *testing.M) {
	// Keep tests deterministic even when the developer shell exports a global
	// GITEA_TOKEN; individual tests opt in with t.Setenv.
	_ = os.Unsetenv(defaultGiteaTokenEnv)
	os.Exit(m.Run())
}

func TestResolveWebhookGiteaTokenFallback(t *testing.T) {
	t.Setenv("GITEA_TOKEN", "")
	t.Run("operator token wins", func(t *testing.T) {
		p := settings.Project{Token: "operator-literal", BotToken: "bot-literal"}
		got, err := resolveWebhookGiteaToken(p)
		if err != nil || got != "operator-literal" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("empty operator falls back to bot token", func(t *testing.T) {
		p := settings.Project{BotToken: "bot-literal"}
		got, err := resolveWebhookGiteaToken(p)
		if err != nil || got != "bot-literal" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("both empty reports clear error", func(t *testing.T) {
		_, err := resolveWebhookGiteaToken(settings.Project{})
		if err == nil || !strings.Contains(err.Error(), "token is required") {
			t.Fatalf("unexpected err: %v", err)
		}
	})
	t.Run("deployment env GITEA_TOKEN fallback", func(t *testing.T) {
		t.Setenv("GITEA_TOKEN", "env-token")
		got, err := resolveWebhookGiteaToken(settings.Project{})
		if err != nil || got != "env-token" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("deployment env GITEA_TOKEN overrides stored project token", func(t *testing.T) {
		t.Setenv("GITEA_TOKEN", "env-token")
		got, err := resolveWebhookGiteaToken(settings.Project{Token: "old-project-token"})
		if err != nil || got != "env-token" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
}
