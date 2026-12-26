package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

type fakePublisher struct {
	mu        sync.Mutex
	subjects  []string
	payloads  [][]byte
	err       error
	published int
}

func (f *fakePublisher) Publish(_ context.Context, subject string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.subjects = append(f.subjects, subject)
	f.payloads = append(f.payloads, append([]byte(nil), data...))
	f.published++
	return nil
}

const testSecret = "very-secret"

func testRelayConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := ParseConfig([]byte(`{
		"listen": "127.0.0.1:0",
		"nats_url": "nats://127.0.0.1:4222",
		"dedupe_ttl": "1h",
		"projects": [{
			"id": "demo",
			"gitea_url": "https://git.example",
			"repo": "chenjpu/demo",
			"webhook_secret": "very-secret",
			"bot_username": "agent-bot"
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Projects[0].WebhookSecret != testSecret {
		t.Fatal("secret not parsed")
	}
	return cfg
}

func newTestServer(t *testing.T, pub Publisher) *Server {
	t.Helper()
	s, err := NewServer(testRelayConfig(t), pub, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const commentPayload = `{"action":"created","number":12,"repository":{"id":99,"full_name":"chenjpu/demo"},"sender":{"login":"alice"},"issue":{"number":12,"title":"Bug"},"comment":{"id":5,"body":"/agent hi"}}`

func doHook(s *Server, project, delivery, event, secret, payload string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/hooks/"+project, bytes.NewBufferString(payload))
	req.Header.Set("X-Gitea-Delivery", delivery)
	req.Header.Set("X-Gitea-Event", event)
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("X-Gitea-Signature", gitea.Sign(secret, []byte(payload)))
	}
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	return rr
}

func TestApplyProjectsSkipsInvalidProject(t *testing.T) {
	s := newTestServer(t, &fakePublisher{})
	err := s.ApplyProjects([]ProjectConfig{
		{ID: "valid", GiteaURL: "https://git.example", Repo: "o/r", WebhookSecret: "secret"},
		{ID: "broken", GiteaURL: "https://git.example", Repo: "o/r2"},
	})
	if err != nil {
		t.Fatalf("ApplyProjects: %v", err)
	}
	if s.ProjectCount() != 1 {
		t.Fatalf("project count = %d, want 1", s.ProjectCount())
	}
	if _, ok := s.project("valid"); !ok {
		t.Fatal("valid project should remain active")
	}
	if _, ok := s.project("broken"); ok {
		t.Fatal("invalid project should be skipped")
	}
}

func TestHookPausedProjectIgnored(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)
	if err := s.ApplyProjects([]ProjectConfig{{
		ID: "paused", GiteaURL: "https://git.example", Repo: "chenjpu/demo",
		WebhookSecret: testSecret, Paused: true,
	}}); err != nil {
		t.Fatal(err)
	}
	rr := doHook(s, "paused", "paused-1", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusOK || pub.published != 0 {
		t.Fatalf("paused hook status=%d published=%d body=%s", rr.Code, pub.published, rr.Body.String())
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("project paused")) {
		t.Fatalf("paused hook body = %s", rr.Body.String())
	}
}

func TestHookAcceptedPublishesEventAndDedupes(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)

	rr := doHook(s, "demo", "d-1", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if pub.published != 1 || pub.subjects[0] != "evt.forgeagent.gitea.demo.issue.12.comment.created" {
		t.Fatalf("published=%d subjects=%v", pub.published, pub.subjects)
	}
	var b event.Event
	if err := json.Unmarshal(pub.payloads[0], &b); err != nil {
		t.Fatal(err)
	}
	if b.Key() != "gitea/demo/issue/12" || b.Delivery != "d-1" || b.Actor != "alice" {
		t.Fatalf("unexpected event: %+v", b)
	}
	// Same delivery again: accepted but not republished.
	rr = doHook(s, "demo", "d-1", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusOK || pub.published != 1 {
		t.Fatalf("duplicate status=%d published=%d", rr.Code, pub.published)
	}
}

func TestHookRejectsBadRequests(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)
	if rr := doHook(s, "unknown", "d-1", "issue_comment", testSecret, commentPayload); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown project status = %d", rr.Code)
	}
	if rr := doHook(s, "demo", "d-2", "issue_comment", "wrong", commentPayload); rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status = %d", rr.Code)
	}
	if rr := doHook(s, "demo", "d-3", "issue_comment", "", commentPayload); rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature status = %d", rr.Code)
	}
	if rr := doHook(s, "demo", "", "issue_comment", testSecret, commentPayload); rr.Code != http.StatusBadRequest {
		t.Fatalf("missing delivery status = %d", rr.Code)
	}
	if rr := doHook(s, "demo", "d-4", "issue_comment", testSecret, `{bad`); rr.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d", rr.Code)
	}
	// Repo mismatch must not publish.
	other := `{"action":"created","number":1,"repository":{"full_name":"evil/other"},"sender":{"login":"a"},"issue":{"number":1}}`
	if rr := doHook(s, "demo", "d-5", "issue_comment", testSecret, other); rr.Code != http.StatusBadRequest {
		t.Fatalf("repo mismatch status = %d", rr.Code)
	}
	if pub.published != 0 {
		t.Fatalf("published = %d, want 0", pub.published)
	}
}

func TestHookIgnoresBotAndUnsupportedEvents(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)
	bot := `{"action":"created","number":1,"repository":{"full_name":"chenjpu/demo"},"sender":{"login":"agent-bot"},"issue":{"number":1}}`
	if rr := doHook(s, "demo", "b-1", "issue_comment", testSecret, bot); rr.Code != http.StatusOK {
		t.Fatalf("bot status = %d", rr.Code)
	}
	push := `{"repository":{"full_name":"chenjpu/demo"},"sender":{"login":"alice"},"ref":"refs/heads/main"}`
	if rr := doHook(s, "demo", "p-1", "push", testSecret, push); rr.Code != http.StatusOK {
		t.Fatalf("push status = %d", rr.Code)
	}
	if pub.published != 0 {
		t.Fatalf("published = %d, want 0", pub.published)
	}
}

func TestHookPublishFailureIsRetryable(t *testing.T) {
	pub := &fakePublisher{err: context.DeadlineExceeded}
	s := newTestServer(t, pub)
	rr := doHook(s, "demo", "d-9", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", rr.Code)
	}
	// Failed publish must not be marked deduped: a retry publishes successfully.
	pub.err = nil
	rr = doHook(s, "demo", "d-9", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusOK || pub.published != 1 {
		t.Fatalf("retry status=%d published=%d", rr.Code, pub.published)
	}
	pub.err = errors.New("nats down")
	rr = doHook(s, "demo", "d-10", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}
}

func TestWorkerHeartbeatAndStatus(t *testing.T) {
	s := newTestServer(t, &fakePublisher{})
	s.coord.(*memoryCoord).putAgent(state.AgentRecord{
		WorkerID: "worker-a", TokenHash: auth.HashSessionToken("worker-a-token"),
	})
	fixed := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }

	body := `{"worker_id":"worker-a","hostname":"host1","version":"test","projects":["demo"],"interval_seconds":5}`
	req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer worker-a-token")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d body=%s", rr.Code, rr.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/workers", nil)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	var resp struct {
		Workers []WorkerStatus `json:"workers"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Workers) != 1 || resp.Workers[0].WorkerID != "worker-a" || !resp.Workers[0].Online {
		t.Fatalf("workers = %+v", resp.Workers)
	}
	// After TTL (max(60s, 3*interval)) the worker is offline.
	fixed = fixed.Add(2 * time.Minute)
	req = httptest.NewRequest(http.MethodGet, "/api/workers", nil)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	resp.Workers = nil
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if len(resp.Workers) != 1 || resp.Workers[0].Online {
		t.Fatalf("expected offline worker, got %+v", resp.Workers)
	}
}
