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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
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
	events, err := s.coord.ListEvents(10)
	if err != nil || len(events) != 1 {
		t.Fatalf("paused audit events = %+v err=%v", events, err)
	}
	ev := events[0]
	if ev.Status != "ignored" || ev.Reason != "project paused" || ev.Domain != "issue" ||
		ev.Number != 12 || ev.Actor != "alice" || ev.Kind != "comment" || ev.Action != "created" ||
		ev.URL != "https://git.example/chenjpu/demo/issues/12#issuecomment-5" {
		t.Fatalf("paused audit metadata incomplete: %+v", ev)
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
	if b.Key() != "gitea/demo/issue/12" || b.Delivery != "d-1" || b.Actor != "alice" || b.TriggerCommentID != 5 {
		t.Fatalf("unexpected event: %+v", b)
	}
	// Same delivery again: accepted but not republished.
	rr = doHook(s, "demo", "d-1", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusOK || pub.published != 1 {
		t.Fatalf("duplicate status=%d published=%d", rr.Code, pub.published)
	}
}

func TestHookPausedMentionRepliesInGitea(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)
	var mu sync.Mutex
	var comments []gitea.Comment
	posts := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/chenjpu/demo/issues/12/comments":
			mu.Lock()
			out := append([]gitea.Comment(nil), comments...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/chenjpu/demo/issues/12/comments":
			var in struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			posts++
			c := gitea.Comment{ID: int64(500 + posts), Body: in.Body, User: gitea.User{Login: "agent-bot"}}
			comments = append(comments, c)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(c)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	if err := s.ApplyProjects([]ProjectConfig{{
		ID: "paused", GiteaURL: gh.URL, Repo: "chenjpu/demo",
		WebhookSecret: testSecret, BotUsername: "agent-bot", BotToken: "bot-token",
		Triggers: settings.Triggers{MentionNames: []string{"@agent-bot"}},
		Paused:   true,
	}}); err != nil {
		t.Fatal(err)
	}
	payload := `{"action":"created","number":12,"repository":{"id":99,"full_name":"chenjpu/demo"},"sender":{"login":"alice"},"issue":{"number":12,"title":"Bug"},"comment":{"id":5,"body":"@agent-bot 请处理"}}`
	rr := doHook(s, "paused", "paused-mention-1", "issue_comment", testSecret, payload)
	if rr.Code != http.StatusOK || pub.published != 0 {
		t.Fatalf("paused mention status=%d published=%d body=%s", rr.Code, pub.published, rr.Body.String())
	}
	mu.Lock()
	gotPosts, firstComment := posts, gitea.Comment{}
	if len(comments) > 0 {
		firstComment = comments[0]
	}
	mu.Unlock()
	if gotPosts != 1 || !strings.Contains(firstComment.Body, "项目当前处于暂停状态") ||
		!strings.Contains(firstComment.Body, "建议：") || !strings.Contains(firstComment.Body, "delivery=paused-mention-1 ") {
		t.Fatalf("paused mention reply posts=%d comment=%+v", gotPosts, firstComment)
	}
	// Duplicate delivery/retry does not post a second reply.
	rr = doHook(s, "paused", "paused-mention-1", "issue_comment", testSecret, payload)
	if rr.Code != http.StatusOK {
		t.Fatalf("paused mention duplicate status=%d body=%s", rr.Code, rr.Body.String())
	}
	mu.Lock()
	gotPosts = posts
	mu.Unlock()
	if gotPosts != 1 {
		t.Fatalf("paused mention duplicate posts = %d, want 1", gotPosts)
	}
}

func TestHookCommitStatusResolvesPRAndCaches(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)
	var mu sync.Mutex
	pullsCalls := 0
	failLookup := false
	var authSeen string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/chenjpu/demo/pulls" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		pullsCalls++
		fail := failLookup
		authSeen = r.Header.Get("Authorization")
		mu.Unlock()
		if fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if authSeen != "token bot-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 36, "state": "open", "head": map[string]any{"sha": "4f1b87bd0d7a9907f5fcc543e091cdc72057e510"}},
		})
	}))
	defer gh.Close()
	if err := s.ApplyProjects([]ProjectConfig{{
		ID: "demo", GiteaURL: gh.URL, Repo: "chenjpu/demo",
		WebhookSecret: testSecret, BotUsername: "agent-bot",
		BotToken: "bot-token", Token: "token",
	}}); err != nil {
		t.Fatal(err)
	}
	statusPayload := func(delivery, sha, state, sender string) string {
		return `{"sha":"` + sha + `","state":"` + state + `","context":"CI / test",` +
			`"repository":{"id":99,"full_name":"chenjpu/demo"},"sender":{"login":"` + sender + `"}}`
	}
	sha := "4f1b87bd0d7a9907f5fcc543e091cdc72057e510"

	// The bot sender is intentional: CI may report statuses with the bot token
	// and must not be dropped by the generic bot-account ignore rule.
	rr := doHook(s, "demo", "st-1", "status", testSecret, statusPayload("st-1", sha, "success", "agent-bot"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status hook = %d body=%s", rr.Code, rr.Body.String())
	}
	if pub.published != 1 || pub.subjects[0] != "evt.forgeagent.gitea.demo.pr.36.status.success" {
		t.Fatalf("published=%d subjects=%v", pub.published, pub.subjects)
	}
	var b event.Event
	if err := json.Unmarshal(pub.payloads[0], &b); err != nil {
		t.Fatal(err)
	}
	if b.Domain != event.DomainPR || b.Number != 36 || b.Kind != "status" || b.Action != "success" ||
		b.Actor != "agent-bot" || b.URL != gh.URL+"/chenjpu/demo/pulls/36" {
		t.Fatalf("status event = %+v", b)
	}
	// A second context/status for the same head uses the cached PR lookup.
	rr = doHook(s, "demo", "st-2", "status", testSecret, statusPayload("st-2", sha, "failure", "gitea-actions"))
	if rr.Code != http.StatusOK || pub.published != 2 || pub.subjects[1] != "evt.forgeagent.gitea.demo.pr.36.status.failure" {
		t.Fatalf("second status code=%d published=%d subjects=%v body=%s", rr.Code, pub.published, pub.subjects, rr.Body.String())
	}
	mu.Lock()
	callsAfterCache := pullsCalls
	mu.Unlock()
	if callsAfterCache != 1 || authSeen != "token bot-token" {
		t.Fatalf("pulls calls=%d auth=%q, want cached single call", callsAfterCache, authSeen)
	}

	// A repeated status for the same commit/context/state is suppressed.
	rr = doHook(s, "demo", "st-dup", "status", testSecret, statusPayload("st-dup", sha, "success", "gitea-actions"))
	if rr.Code != http.StatusOK || pub.published != 2 || !bytes.Contains(rr.Body.Bytes(), []byte("duplicate commit status")) {
		t.Fatalf("duplicate status code=%d published=%d body=%s", rr.Code, pub.published, rr.Body.String())
	}

	// Pending statuses are ignored without hitting Gitea.
	rr = doHook(s, "demo", "st-pending", "status", testSecret, statusPayload("st-pending", sha, "pending", "gitea-actions"))
	if rr.Code != http.StatusOK || pub.published != 2 || !bytes.Contains(rr.Body.Bytes(), []byte("pending commit status")) {
		t.Fatalf("pending status code=%d published=%d body=%s", rr.Code, pub.published, rr.Body.String())
	}
	// Unknown commit (no open PR) is ignored.
	rr = doHook(s, "demo", "st-none", "status", testSecret, statusPayload("st-none", "deadbeef", "success", "gitea-actions"))
	if rr.Code != http.StatusOK || pub.published != 2 || !bytes.Contains(rr.Body.Bytes(), []byte("no open pull request")) {
		t.Fatalf("no-pr status code=%d published=%d body=%s", rr.Code, pub.published, rr.Body.String())
	}
	// Gitea lookup failure returns 502 so the webhook can be retried.
	mu.Lock()
	failLookup = true
	mu.Unlock()
	rr = doHook(s, "demo", "st-fail", "status", testSecret, statusPayload("st-fail", "cafebabe", "success", "gitea-actions"))
	if rr.Code != http.StatusBadGateway || pub.published != 2 {
		t.Fatalf("lookup failure code=%d published=%d body=%s", rr.Code, pub.published, rr.Body.String())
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

func TestWorkerHeartbeatVersionCompatibility(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{
		"listen": "127.0.0.1:0",
		"nats_url": "nats://127.0.0.1:4222",
		"min_worker_version": "0.6.0-rc.0",
		"projects": [{
			"id": "demo", "gitea_url": "https://git.example", "repo": "chenjpu/demo",
			"webhook_secret": "very-secret", "bot_username": "agent-bot"
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(cfg, &fakePublisher{}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	coord := s.coord.(*memoryCoord)
	coord.putAgent(state.AgentRecord{WorkerID: "worker-old", TokenHash: auth.HashSessionToken("token-old")})
	coord.putAgent(state.AgentRecord{WorkerID: "worker-bad", TokenHash: auth.HashSessionToken("token-bad")})
	coord.putAgent(state.AgentRecord{WorkerID: "worker-observe", TokenHash: auth.HashSessionToken("token-observe")})
	fixed := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }

	post := func(workerID, token, workerVersion string) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"worker_id":"` + workerID + `","hostname":"host","version":"` + workerVersion + `","interval_seconds":5}`
		req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, req)
		return rr
	}
	postObserve := func(workerID, token, workerVersion string) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"worker_id":"` + workerID + `","hostname":"host","version":"` + workerVersion + `","observe_only":true,"interval_seconds":5}`
		req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, req)
		return rr
	}

	// Outdated within the same compatibility line stays online/available with a
	// warning returned to the worker.
	rr := post("worker-old", "token-old", "0.6.0-rc.1")
	if rr.Code != http.StatusOK {
		t.Fatalf("outdated heartbeat status=%d body=%s", rr.Code, rr.Body.String())
	}
	var ack map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if ack["version_status"] != version.StatusOutdated || ack["version_warning"] == "" ||
		ack["server_version"] != version.Version || ack["min_worker_version"] != "0.6.0-rc.0" {
		t.Fatalf("outdated heartbeat response = %+v", ack)
	}

	// A different compatibility line is rejected with 403 so old workers stop,
	// and a non-online snapshot is retained for console visibility.
	rr = post("worker-bad", "token-bad", "0.7.0")
	if rr.Code != http.StatusForbidden {
		t.Fatalf("unsupported heartbeat status=%d body=%s", rr.Code, rr.Body.String())
	}
	var errBody map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if errBody["code"] != "unsupported_version" || errBody["server_version"] != version.Version ||
		errBody["min_worker_version"] != "0.6.0-rc.0" || errBody["error"] == "" {
		t.Fatalf("unsupported heartbeat body = %+v", errBody)
	}

	// An observe-only incompatible worker is accepted so it can stay online
	// and show unavailable in the console without claiming any work.
	rr = postObserve("worker-observe", "token-observe", "0.7.0")
	if rr.Code != http.StatusOK {
		t.Fatalf("observe-only heartbeat status=%d body=%s", rr.Code, rr.Body.String())
	}
	var observeAck map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &observeAck); err != nil {
		t.Fatal(err)
	}
	if observeAck["version_status"] != version.StatusUnsupported || observeAck["observe_only"] != true {
		t.Fatalf("observe-only heartbeat response = %+v", observeAck)
	}

	list, err := s.coord.ListWorkers(fixed)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]WorkerStatus{}
	for _, w := range list {
		byID[w.WorkerID] = w
	}
	old := byID["worker-old"]
	if old.VersionStatus != version.StatusOutdated || !old.Online || !old.Compatible || !old.Available || old.VersionWarning == "" {
		t.Fatalf("outdated worker status = %+v", old)
	}
	bad := byID["worker-bad"]
	if bad.VersionStatus != version.StatusUnsupported || bad.Online || bad.Compatible || bad.Available ||
		bad.VersionWarning == "" || bad.ServerVersion != version.Version {
		t.Fatalf("unsupported worker status = %+v", bad)
	}
	observe := byID["worker-observe"]
	if observe.VersionStatus != version.StatusUnsupported || !observe.Online || observe.Compatible || observe.Available ||
		!observe.ObserveOnly || observe.VersionWarning == "" {
		t.Fatalf("observe-only worker status = %+v", observe)
	}
}

func TestWorkerOfflineMarksImmediatelyAndHeartbeatRestores(t *testing.T) {
	const token = "offline-token"
	s := newTestServer(t, &fakePublisher{})
	s.coord.(*memoryCoord).putAgent(state.AgentRecord{WorkerID: "worker-a", TokenHash: auth.HashSessionToken(token)})
	fixed := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }

	post := func(path, body, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, req)
		return rr
	}
	heartbeatBody := `{"worker_id":"worker-a","hostname":"host","version":"` + version.Version + `","interval_seconds":5}`
	if rr := post("/api/workers/heartbeat", heartbeatBody, token); rr.Code != http.StatusOK {
		t.Fatalf("heartbeat = %d %s", rr.Code, rr.Body.String())
	}
	list, _ := s.coord.ListWorkers(fixed)
	if len(list) != 1 || !list[0].Online {
		t.Fatalf("workers before offline = %+v", list)
	}
	if rr := post("/api/workers/offline", `{"worker_id":"worker-a"}`, "wrong-token"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("offline wrong token = %d, want 401", rr.Code)
	}
	if rr := post("/api/workers/offline", `{"worker_id":"worker-b"}`, token); rr.Code != http.StatusForbidden {
		t.Fatalf("offline mismatched worker = %d, want 403", rr.Code)
	}
	if rr := post("/api/workers/offline", `{"worker_id":"worker-a"}`, token); rr.Code != http.StatusOK {
		t.Fatalf("offline = %d %s", rr.Code, rr.Body.String())
	}
	list, _ = s.coord.ListWorkers(fixed)
	if len(list) != 1 || list[0].Online || !list[0].Offline || list[0].Available {
		t.Fatalf("workers after offline = %+v", list)
	}
	// The next heartbeat from a still-running process makes it online again.
	if rr := post("/api/workers/heartbeat", heartbeatBody, token); rr.Code != http.StatusOK {
		t.Fatalf("heartbeat restore = %d %s", rr.Code, rr.Body.String())
	}
	list, _ = s.coord.ListWorkers(fixed)
	if len(list) != 1 || !list[0].Online || list[0].Offline {
		t.Fatalf("workers after restored heartbeat = %+v", list)
	}
}

func TestWorkerHeartbeatAndStatus(t *testing.T) {
	s := newTestServer(t, &fakePublisher{})
	s.coord.(*memoryCoord).putAgent(state.AgentRecord{
		WorkerID: "worker-a", TokenHash: auth.HashSessionToken("worker-a-token"),
	})
	fixed := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }

	body := `{"worker_id":"worker-a","hostname":"host1","version":"` + version.Version + `","projects":["demo"],"interval_seconds":5}`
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
