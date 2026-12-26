package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/opencode"
)

func TestPromptOpenCodeTreatsDurableConflictAsAlreadySent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prompt"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"_tag":"ConflictError","message":"Prompt message ID conflicts with an existing durable record"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
			_, _ = w.Write([]byte(`{"data":[{"id":"m1","type":"assistant","content":[{"type":"text","text":"existing reply"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logs []string
	sup := &Supervisor{
		oc:  opencode.NewClient(srv.URL, "", "general"),
		cfg: &Config{waitTimeout: 5 * time.Second},
		logf: func(format string, args ...any) {
			logs = append(logs, format)
		},
	}
	got, _, err := sup.promptOpenCode(context.Background(), "ses_1", "msg_1", "hello")
	if err != nil {
		t.Fatalf("promptOpenCode: %v", err)
	}
	if got != "existing reply" {
		t.Fatalf("reply = %q", got)
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "already durable") {
		t.Fatalf("expected conflict log, got %v", logs)
	}
}
