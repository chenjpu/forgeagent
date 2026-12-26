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
}
