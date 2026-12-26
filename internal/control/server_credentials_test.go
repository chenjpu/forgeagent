package control

import (
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestResolveWebhookGiteaTokenFallback(t *testing.T) {
	t.Run("operator token wins", func(t *testing.T) {
		p := settings.Project{Token: "operator-literal", BotToken: "bot-literal"}
		got, err := resolveWebhookGiteaToken(p)
		if err != nil || got != "operator-literal" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("operator env resolves", func(t *testing.T) {
		t.Setenv("TEST_OPERATOR_TOKEN", "operator-env")
		p := settings.Project{TokenEnv: "TEST_OPERATOR_TOKEN", BotToken: "bot-literal"}
		got, err := resolveWebhookGiteaToken(p)
		if err != nil || got != "operator-env" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("empty operator env falls back to bot token", func(t *testing.T) {
		t.Setenv("TEST_EMPTY_OPERATOR_TOKEN", "")
		p := settings.Project{TokenEnv: "TEST_EMPTY_OPERATOR_TOKEN", BotToken: "bot-literal"}
		got, err := resolveWebhookGiteaToken(p)
		if err != nil || got != "bot-literal" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("empty operator env falls back to bot env", func(t *testing.T) {
		t.Setenv("TEST_EMPTY_OPERATOR_TOKEN", "")
		t.Setenv("TEST_BOT_TOKEN", "bot-env")
		p := settings.Project{TokenEnv: "TEST_EMPTY_OPERATOR_TOKEN", BotTokenEnv: "TEST_BOT_TOKEN"}
		got, err := resolveWebhookGiteaToken(p)
		if err != nil || got != "bot-env" {
			t.Fatalf("got %q err=%v", got, err)
		}
	})
	t.Run("no fallback reports operator env error", func(t *testing.T) {
		t.Setenv("TEST_EMPTY_OPERATOR_TOKEN", "")
		p := settings.Project{TokenEnv: "TEST_EMPTY_OPERATOR_TOKEN"}
		_, err := resolveWebhookGiteaToken(p)
		if err == nil || !strings.Contains(err.Error(), "env TEST_EMPTY_OPERATOR_TOKEN is empty") {
			t.Fatalf("unexpected err: %v", err)
		}
	})
}
