package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

// ---- fakes ----

type memBackend struct {
	mu        sync.Mutex
	doc       settings.Document
	hasDoc    bool
	workers   []state.WorkerStatus
	events    []state.HookEvent
	replies   []state.ReplyRecord
	processed map[string]state.ProcessedDelivery
	resources map[string]state.ResourceState
	pending   map[string][]state.PendingEvent
	dlq       map[string]state.DLQRecord
	users     map[string]state.UserAccount
	sessions  map[string]state.SessionRecord
	agents    map[string]state.AgentRecord
}

func newMemBackend() *memBackend {
	return &memBackend{
		resources: map[string]state.ResourceState{}, pending: map[string][]state.PendingEvent{},
		dlq: map[string]state.DLQRecord{}, users: map[string]state.UserAccount{},
		sessions:  map[string]state.SessionRecord{},
		agents:    map[string]state.AgentRecord{},
		processed: map[string]state.ProcessedDelivery{},
	}
}

func (m *memBackend) LoadPlatformConfig() (settings.Document, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.doc, m.hasDoc, nil
}

func (m *memBackend) SavePlatformConfig(doc settings.Document) (settings.Document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc.Revision++
	doc.UpdatedAt = "2026-12-25T00:00:00Z"
	m.doc = doc
	m.hasDoc = true
	return doc, nil
}

func (m *memBackend) ProjectPlatformConfig(doc settings.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.doc = doc
	m.hasDoc = true
	return nil
}

func (m *memBackend) AddEvent(ev state.HookEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	return nil
}

func (m *memBackend) ListEvents(limit int) ([]state.HookEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.HookEvent, 0, len(m.events))
	for i := len(m.events) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.events[i])
	}
	return out, nil
}

func (m *memBackend) GetProcessedDelivery(delivery string) (state.ProcessedDelivery, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.processed[delivery]
	return rec, ok, nil
}

func (m *memBackend) ListWorkers(time.Time) ([]state.WorkerStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]state.WorkerStatus(nil), m.workers...), nil
}

func (m *memBackend) UpsertWorker(hb state.WorkerHeartbeat, remote string, ttl time.Duration, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := state.WorkerStatus{
		WorkerHeartbeat: hb,
		Online:          hb.VersionStatus != version.StatusUnsupported || hb.ObserveOnly,
		LastSeen:        now.UTC().Format(time.RFC3339),
		RemoteAddr:      remote,
		StaleAfterSecs:  int(ttl.Seconds()),
	}
	status.Compatible = hb.VersionStatus != version.StatusUnsupported
	status.Available = status.Online && status.Compatible && !hb.ObserveOnly
	for i := range m.workers {
		if m.workers[i].WorkerID == hb.WorkerID {
			m.workers[i] = status
			return nil
		}
	}
	m.workers = append(m.workers, status)
	return nil
}

func (m *memBackend) DeleteWorker(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var kept []state.WorkerStatus
	for _, w := range m.workers {
		if w.WorkerID != id {
			kept = append(kept, w)
		}
	}
	m.workers = kept
	return nil
}

func (m *memBackend) ListReplies(limit int) ([]state.ReplyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.ReplyRecord, 0, len(m.replies))
	for i := len(m.replies) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.replies[i])
	}
	return out, nil
}

func (m *memBackend) FindReplyByDelivery(delivery string) (state.ReplyRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best state.ReplyRecord
	bestRank, found := 0, false
	for _, rec := range m.replies {
		rank := 0
		switch {
		case rec.Delivery == delivery && rec.CommentID > 0:
			rank = 3
		case rec.ReplayOf == delivery && rec.CommentID > 0:
			rank = 2
		case rec.Delivery == delivery:
			rank = 1
		default:
			continue
		}
		if !found || rank > bestRank || (rank == bestRank && rec.Time > best.Time) {
			best, bestRank, found = rec, rank, true
		}
	}
	return best, found, nil
}

func (m *memBackend) Resources() (map[string]state.ResourceState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]state.ResourceState, len(m.resources))
	for k, v := range m.resources {
		out[k] = v
	}
	return out, nil
}

func (m *memBackend) PendingByKey() (map[string][]state.PendingEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string][]state.PendingEvent, len(m.pending))
	for k, v := range m.pending {
		out[k] = append([]state.PendingEvent(nil), v...)
	}
	return out, nil
}

func (m *memBackend) ResetSession(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.resources[key]
	if !ok {
		return nil
	}
	rec.SessionID = ""
	rec.Title = ""
	m.resources[key] = rec
	return nil
}

func (m *memBackend) ListUsers() ([]state.UserAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.UserAccount, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, u)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1].Username > out[j].Username; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out, nil
}

func (m *memBackend) GetUser(username string) (state.UserAccount, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[strings.TrimSpace(username)]
	return u, ok, nil
}

func (m *memBackend) PutUser(user state.UserAccount) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users[user.Username] = user
	return nil
}

func (m *memBackend) DeleteUser(username string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.users, strings.TrimSpace(username))
	return nil
}

func (m *memBackend) PutSession(tokenHash string, rec state.SessionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[tokenHash] = rec
	return nil
}

func (m *memBackend) GetSession(tokenHash string) (state.SessionRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.sessions[tokenHash]
	return rec, ok, nil
}

func (m *memBackend) DeleteSession(tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

func (m *memBackend) ListSessions() (map[string]state.SessionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]state.SessionRecord, len(m.sessions))
	for k, v := range m.sessions {
		out[k] = v
	}
	return out, nil
}

func (m *memBackend) DeleteUserSessions(username string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, rec := range m.sessions {
		if rec.Username == username {
			delete(m.sessions, k)
		}
	}
	return nil
}

func (m *memBackend) ListAgents() ([]state.AgentRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.AgentRecord, 0, len(m.agents))
	for _, a := range m.agents {
		out = append(out, a)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1].WorkerID > out[j].WorkerID; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out, nil
}

func (m *memBackend) GetAgent(workerID string) (state.AgentRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.agents[strings.TrimSpace(workerID)]
	return a, ok, nil
}

func (m *memBackend) PutAgent(rec state.AgentRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec.WorkerID = strings.TrimSpace(rec.WorkerID)
	m.agents[rec.WorkerID] = rec
	return nil
}

func (m *memBackend) DeleteAgent(workerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.agents, strings.TrimSpace(workerID))
	return nil
}

func (m *memBackend) GetAgentByTokenHash(tokenHash string) (state.AgentRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.agents {
		if a.TokenHash == tokenHash && tokenHash != "" {
			return a, true, nil
		}
	}
	return state.AgentRecord{}, false, nil
}

func (m *memBackend) DeleteProjectState(project string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := "gitea/" + project + "/"
	n := 0
	for k := range m.resources {
		if strings.HasPrefix(k, prefix) {
			delete(m.resources, k)
			n++
		}
	}
	for k := range m.pending {
		if strings.HasPrefix(k, prefix) {
			delete(m.pending, k)
			n++
		}
	}
	for id, rec := range m.dlq {
		if rec.Project == project || rec.Event.Project == project {
			delete(m.dlq, id)
			n++
		}
	}
	return n, nil
}

func (m *memBackend) ListDLQ(limit int) ([]state.DLQRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.DLQRecord, 0, len(m.dlq))
	for _, rec := range m.dlq {
		out = append(out, rec)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memBackend) GetDLQ(id string) (state.DLQRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.dlq[id]
	return rec, ok, nil
}

func (m *memBackend) DeleteDLQ(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.dlq, id)
	return nil
}

type fakePublisher struct {
	mu       sync.Mutex
	subjects []string
	payloads [][]byte
	err      error
}

func (p *fakePublisher) Publish(_ context.Context, subject string, data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.subjects = append(p.subjects, subject)
	p.payloads = append(p.payloads, append([]byte(nil), data...))
	return nil
}

type fakeHook struct {
	ID     int64          `json:"id"`
	Type   string         `json:"type"`
	Active bool           `json:"active"`
	Events []string       `json:"events"`
	Config map[string]any `json:"config"`
}

type fakeGiteaHooks struct {
	mu         sync.Mutex
	token      string
	hooks      []fakeHook
	nextID     int64
	lastSecret string
}

func newFakeGiteaHooks(t *testing.T, token string) (*fakeGiteaHooks, *httptest.Server) {
	t.Helper()
	f := &fakeGiteaHooks{token: token}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token "+f.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		const prefix = "/api/v1/repos/o/r/hooks"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
		f.mu.Lock()
		defer f.mu.Unlock()
		write := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch {
		case rest == "" && r.Method == http.MethodGet:
			write(http.StatusOK, f.hooks)
		case rest == "" && r.Method == http.MethodPost:
			var in fakeHook
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			f.nextID++
			if s, ok := in.Config["secret"].(string); ok {
				f.lastSecret = s
			}
			// Echo config without the secret, like Gitea's sanitized response.
			cfg := map[string]any{"url": in.Config["url"], "content_type": in.Config["content_type"]}
			h := fakeHook{ID: f.nextID, Type: in.Type, Active: in.Active, Events: in.Events, Config: cfg}
			f.hooks = append(f.hooks, h)
			write(http.StatusCreated, h)
		case rest != "" && r.Method == http.MethodPatch:
			var in fakeHook
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			for i := range f.hooks {
				if f.hooks[i].ID == f.nextID || rest == strconvID(f.hooks[i].ID) {
					if s, ok := in.Config["secret"].(string); ok {
						f.lastSecret = s
					}
					f.hooks[i].Active = in.Active
					f.hooks[i].Events = in.Events
					f.hooks[i].Config["url"] = in.Config["url"]
					f.hooks[i].Config["content_type"] = in.Config["content_type"]
					write(http.StatusOK, f.hooks[i])
					return
				}
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

func strconvID(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

// ---- tests ----

func doReq(t *testing.T, method, url string, body any, auth bool) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.SetBasicAuth("admin", "test-password")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, data
}

func TestControlAuthProjectsAndHotDoc(t *testing.T) {
	mem := newMemBackend()
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local", Listen: "127.0.0.1:0", NATSURL: "nats://127.0.0.1:4222", KVPrefix: "forgeagent"}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Public health, protected UI/API.
	if resp, _ := doReq(t, "GET", ts.URL+"/healthz", nil, false); resp.StatusCode != 200 {
		t.Fatalf("healthz = %d", resp.StatusCode)
	}
	if resp, _ := doReq(t, "GET", ts.URL+"/api/projects", nil, false); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated projects = %d, want 401", resp.StatusCode)
	}
	if resp, body := doReq(t, "GET", ts.URL+"/", nil, true); resp.StatusCode != 200 || !strings.Contains(string(body), "event control") {
		t.Fatalf("UI status=%d len=%d", resp.StatusCode, len(body))
	}

	const token = "super-secret-token-123"
	const secret = "super-secret-hook-456"
	p := settings.Project{
		ID: "demo", Name: "Demo", GiteaURL: "https://git.example.com/", Repo: "o/r",
		BotUsername: "bot", Token: token, WebhookSecret: secret,
		Triggers: settings.Triggers{
			MentionNames: []string{"@Agent", "agent"}, SlashCommands: []string{"Agent"},
			Labels: []string{"AI-Assist", "ai-assist"}, OnAssign: true,
			LabelPrompts: map[string]string{" AI-Assist ": "Do the task."},
		},
	}
	resp, body := doReq(t, "PUT", ts.URL+"/api/projects/demo", p, true)
	if resp.StatusCode != 200 {
		t.Fatalf("put project = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), secret) {
		t.Fatalf("PUT response leaked a secret: %s", body)
	}
	var putResp struct {
		Project  projectView `json:"project"`
		Revision int64       `json:"revision"`
	}
	if err := json.Unmarshal(body, &putResp); err != nil {
		t.Fatal(err)
	}
	if putResp.Revision != 1 || !putResp.Project.TokenSet || !putResp.Project.WebhookSecretSet {
		t.Fatalf("put response = %s", body)
	}
	if got := putResp.Project.Triggers.MentionNames; len(got) != 1 || got[0] != "@agent" {
		t.Fatalf("mentions = %v", got)
	}
	if got := putResp.Project.Triggers.SlashCommands; len(got) != 1 || got[0] != "/agent" {
		t.Fatalf("slash commands = %v", got)
	}
	if got := putResp.Project.Triggers.Labels; len(got) != 1 || got[0] != "AI-Assist" {
		t.Fatalf("labels = %v", got)
	}
	if putResp.Project.Triggers.LabelPrompts["ai-assist"] != "Do the task." {
		t.Fatalf("label prompts = %v", putResp.Project.Triggers.LabelPrompts)
	}
	// The stored document keeps the resolved literal secrets for workers/relay.
	if doc := mem.doc; len(doc.Projects) != 1 || doc.Projects[0].Token != token || doc.Projects[0].WebhookSecret != secret {
		t.Fatalf("stored doc = %+v", doc.Projects)
	}

	// Updating without secrets must preserve the old ones.
	upd := p
	upd.Token = ""
	upd.WebhookSecret = ""
	upd.Triggers.MentionNames = []string{"@helper"}
	resp, body = doReq(t, "PUT", ts.URL+"/api/projects/demo", upd, true)
	if resp.StatusCode != 200 {
		t.Fatalf("update project = %d: %s", resp.StatusCode, body)
	}
	if doc := mem.doc; doc.Projects[0].Token != token || doc.Projects[0].WebhookSecret != secret {
		t.Fatalf("secrets were lost on update: %+v", doc.Projects[0])
	}
	if doc := mem.doc; doc.Revision != 2 || doc.Projects[0].Triggers.MentionNames[0] != "@helper" {
		t.Fatalf("doc after update = %+v", doc)
	}

	// Invalid project is rejected.
	bad := p
	bad.ID = "bad"
	bad.Repo = "not-a-repo"
	if resp, _ := doReq(t, "PUT", ts.URL+"/api/projects/bad", bad, true); resp.StatusCode != 400 {
		t.Fatalf("invalid project = %d, want 400", resp.StatusCode)
	}

	// List responses are redacted.
	resp, body = doReq(t, "GET", ts.URL+"/api/projects", nil, true)
	if resp.StatusCode != 200 || strings.Contains(string(body), token) || strings.Contains(string(body), secret) {
		t.Fatalf("list projects status=%d leaked or failed: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"token_set":true`) || !strings.Contains(string(body), `"webhook_secret_set":true`) {
		t.Fatalf("list missing secret flags: %s", body)
	}
}

func TestPutProjectRequiresLiteralCredentials(t *testing.T) {
	t.Setenv("GITEA_TOKEN", "")
	mem := newMemBackend()
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	p := settings.Project{
		ID: "demo", Name: "Demo", GiteaURL: "https://git.example.com", Repo: "o/r",
		Token: "op-token", WebhookSecret: "hook-secret", BotUsername: "agent-bot",
	}
	resp, body := doReq(t, "PUT", ts.URL+"/api/projects/demo", p, true)
	if resp.StatusCode != 200 {
		t.Fatalf("put literal project = %d: %s", resp.StatusCode, body)
	}
	if got := mem.doc.Projects[0]; got.Token != "op-token" || got.WebhookSecret != "hook-secret" || got.Provider != "gitea" {
		t.Fatalf("stored project = %+v", got)
	}
	if strings.Contains(string(body), "op-token") || strings.Contains(string(body), "hook-secret") {
		t.Fatalf("response leaked literals: %s", body)
	}
	missing := p
	missing.ID = "missing"
	missing.Token = ""
	missing.BotToken = ""
	if resp, _ := doReq(t, "PUT", ts.URL+"/api/projects/missing", missing, true); resp.StatusCode != 400 {
		t.Fatalf("missing token = %d, want 400", resp.StatusCode)
	}

	// A deployment-level GITEA_TOKEN in control .env fills the internal token
	// projection even when the project form leaves it blank, and overrides old
	// stored values.
	t.Setenv("GITEA_TOKEN", "env-default-token")
	fromEnv := p
	fromEnv.ID = "fromenv"
	fromEnv.Token = ""
	fromEnv.BotToken = ""
	resp, body = doReq(t, "PUT", ts.URL+"/api/projects/fromenv", fromEnv, true)
	if resp.StatusCode != 200 {
		t.Fatalf("env default project = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "env-default-token") {
		t.Fatalf("env default response leaked token: %s", body)
	}
	updateOld := p
	updateOld.ID = "demo"
	updateOld.Token = ""
	resp, body = doReq(t, "PUT", ts.URL+"/api/projects/demo", updateOld, true)
	if resp.StatusCode != 200 {
		t.Fatalf("env override old project = %d: %s", resp.StatusCode, body)
	}
	tokens := map[string]string{}
	for i := range mem.doc.Projects {
		tokens[mem.doc.Projects[i].ID] = mem.doc.Projects[i].Token
	}
	if tokens["fromenv"] != "env-default-token" || tokens["demo"] != "env-default-token" {
		t.Fatalf("env default token not stored: %+v", tokens)
	}
}

func TestControlWebhookRegistrationAndReplay(t *testing.T) {
	mem := newMemBackend()
	gh, giteaTS := newFakeGiteaHooks(t, "gitea-token")
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", GiteaURL: giteaTS.URL, Repo: "o/r", Token: "gitea-token", WebhookSecret: "hook-secret",
		Triggers: settings.Triggers{MentionNames: []string{"@agent"}},
	}}}
	mem.hasDoc = true
	pub := &fakePublisher{}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local", Listen: "127.0.0.1:0"}
	srv, _ := NewServer(cfg, mem, pub, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Check before registration.
	resp, body := doReq(t, "GET", ts.URL+"/api/projects/demo/webhook", nil, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"configured":false`) {
		t.Fatalf("hook check = %d: %s", resp.StatusCode, body)
	}
	// Register creates the hook with the project secret and relay URL.
	resp, body = doReq(t, "POST", ts.URL+"/api/projects/demo/webhook", map[string]any{}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("register hook = %d: %s", resp.StatusCode, body)
	}
	var reg struct {
		Action string   `json:"action"`
		Hook   hookView `json:"hook"`
	}
	if err := json.Unmarshal(body, &reg); err != nil {
		t.Fatal(err)
	}
	if reg.Action != "created" || reg.Hook.ID != 1 || reg.Hook.URL != "http://relay.local/hooks/demo" || !reg.Hook.Active {
		t.Fatalf("register response = %s", body)
	}
	if len(reg.Hook.Events) != len(defaultHookEvents) {
		t.Fatalf("registered events = %v", reg.Hook.Events)
	}
	hasStatusEvent := false
	for _, ev := range reg.Hook.Events {
		if ev == "status" {
			hasStatusEvent = true
		}
	}
	if !hasStatusEvent {
		t.Fatalf("registered events missing status: %v", reg.Hook.Events)
	}
	gh.mu.Lock()
	secretSeen, hookCount := gh.lastSecret, len(gh.hooks)
	gh.mu.Unlock()
	if secretSeen != "hook-secret" || hookCount != 1 {
		t.Fatalf("gitea secret=%q hooks=%d", secretSeen, hookCount)
	}
	// Registering again updates the same hook instead of duplicating it.
	resp, body = doReq(t, "POST", ts.URL+"/api/projects/demo/webhook", map[string]any{}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"action":"updated"`) {
		t.Fatalf("re-register = %d: %s", resp.StatusCode, body)
	}
	gh.mu.Lock()
	if len(gh.hooks) != 1 {
		t.Fatalf("hooks after update = %d, want 1", len(gh.hooks))
	}
	gh.mu.Unlock()
	resp, body = doReq(t, "GET", ts.URL+"/api/projects/demo/webhook", nil, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"configured":true`) {
		t.Fatalf("hook check after register = %d: %s", resp.StatusCode, body)
	}

	// Replay by resource metadata.
	resp, body = doReq(t, "POST", ts.URL+"/api/replay", replayRequest{Project: "demo", Domain: "issue", Number: 7, Kind: "comment", Action: "created", Actor: "alice"}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("replay = %d: %s", resp.StatusCode, body)
	}
	var rep struct {
		Status   string `json:"status"`
		Delivery string `json:"delivery"`
		Subject  string `json:"subject"`
	}
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Status != "published" || rep.Subject != "evt.forgeagent.gitea.demo.issue.7.comment.created" || !strings.HasPrefix(rep.Delivery, "replay-") {
		t.Fatalf("replay response = %s", body)
	}
	pub.mu.Lock()
	if len(pub.subjects) != 1 || pub.subjects[0] != rep.Subject {
		t.Fatalf("published subjects = %v", pub.subjects)
	}
	var replayed map[string]any
	if err := json.Unmarshal(pub.payloads[0], &replayed); err != nil {
		t.Fatal(err)
	}
	pub.mu.Unlock()
	if replayed["project"] != "demo" || replayed["repo"] != "o/r" || replayed["delivery"] != rep.Delivery || replayed["replay"] != true {
		t.Fatalf("replayed event = %v", replayed)
	}
	if len(mem.events) != 1 || mem.events[0].Event != "replay" || mem.events[0].Status != "accepted" {
		t.Fatalf("replay audit events = %+v", mem.events)
	}

	// Replay by original event delivery.
	mem.events = append(mem.events, state.HookEvent{
		Project: "demo", Delivery: "orig-99", Event: "issue_comment",
		Kind: "comment", Action: "created", Domain: "issue", Number: 12, Actor: "bob",
	})
	resp, body = doReq(t, "POST", ts.URL+"/api/replay", map[string]string{"delivery": "orig-99"}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"subject":"evt.forgeagent.gitea.demo.issue.12.comment.created"`) {
		t.Fatalf("replay by delivery = %d: %s", resp.StatusCode, body)
	}
	// Unknown project or bad kind is rejected.
	if resp, _ := doReq(t, "POST", ts.URL+"/api/replay", replayRequest{Project: "nope", Number: 1}, true); resp.StatusCode != 400 {
		t.Fatalf("unknown project replay = %d", resp.StatusCode)
	}
	if resp, _ := doReq(t, "POST", ts.URL+"/api/replay", replayRequest{Project: "demo", Number: 1, Kind: "Bad Kind!"}, true); resp.StatusCode != 400 {
		t.Fatalf("bad kind replay = %d", resp.StatusCode)
	}
}

func TestControlReplayCarriesOriginalReplyTarget(t *testing.T) {
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", GiteaURL: "https://git.example.com", Repo: "o/r",
		Token: "gitea-token", WebhookSecret: "hook-secret",
	}}}
	mem.hasDoc = true
	origEvent := event.Event{
		Schema: event.SchemaV1, Delivery: "orig-1", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 12,
		Kind: "comment", Action: "created", Actor: "alice",
	}
	mem.events = append(mem.events, state.HookEvent{
		Time: "2026-12-25T00:00:00Z", Project: "demo", Delivery: "orig-1", Event: "issue_comment",
		Status: "accepted", Subject: origEvent.Subject(), Actor: "alice",
		Kind: "comment", Action: "created", Domain: event.DomainIssue, Number: 12,
	})
	mem.replies = append(mem.replies, state.ReplyRecord{
		Time: "2026-12-25T00:00:01Z", Project: "demo", Key: "gitea/demo/issue/12",
		Domain: event.DomainIssue, Number: 12, Delivery: "orig-1", CommentID: 77,
		SessionID: "ses_1", Bytes: 10, Excerpt: "reply",
	})
	// A superseded replay record for the same root also resolves the comment
	// when the original record is still present; newest CommentID wins by rank.
	mem.replies = append(mem.replies, state.ReplyRecord{
		Time: "2026-12-25T00:00:02Z", Project: "demo", Key: "gitea/demo/issue/12",
		Domain: event.DomainIssue, Number: 12, Delivery: "replay-a", ReplayOf: "orig-1",
		CommentID: 77, SessionID: "ses_1", Bytes: 10, Excerpt: "updated",
	})

	dlqID := state.DLQKey("demo", "orig-2")
	dlqEvent := event.Event{
		Schema: event.SchemaV1, Delivery: "orig-2", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 13,
		Kind: "comment", Action: "created", Actor: "bob",
	}
	mem.dlq[dlqID] = state.DLQRecord{
		ID: dlqID, Delivery: "orig-2", Project: "demo", Key: dlqEvent.Key(),
		Domain: event.DomainIssue, Number: 13, Kind: "comment", Action: "created",
		Reason: "max_deliver_exceeded", Event: dlqEvent, FailedAt: "2026-12-25T01:00:00Z",
	}
	mem.replies = append(mem.replies, state.ReplyRecord{
		Time: "2026-12-25T00:00:03Z", Project: "demo", Key: "gitea/demo/issue/13",
		Domain: event.DomainIssue, Number: 13, Delivery: "orig-2", CommentID: 88,
		SessionID: "ses_2", Bytes: 10, Excerpt: "reply",
	})

	pub := &fakePublisher{}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, mem, pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doReq(t, "POST", ts.URL+"/api/replay", map[string]string{"delivery": "orig-1"}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("replay by delivery = %d: %s", resp.StatusCode, body)
	}
	var rep struct {
		Status string      `json:"status"`
		Event  event.Event `json:"event"`
	}
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Event.Replay || rep.Event.ReplayOf != "orig-1" || rep.Event.ReplyCommentID != 77 || rep.Event.Delivery == "orig-1" {
		t.Fatalf("replay event target = %+v", rep.Event)
	}
	var published event.Event
	pub.mu.Lock()
	if err := json.Unmarshal(pub.payloads[0], &published); err != nil {
		pub.mu.Unlock()
		t.Fatal(err)
	}
	pub.mu.Unlock()
	if !published.Replay || published.ReplayOf != "orig-1" || published.ReplyCommentID != 77 {
		t.Fatalf("published replay event = %+v", published)
	}

	resp, body = doReq(t, "POST", ts.URL+"/api/dlq/"+url.PathEscape(dlqID)+"/replay", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("replay dlq = %d: %s", resp.StatusCode, body)
	}
	rep.Status, rep.Event = "", event.Event{}
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Event.Replay || rep.Event.ReplayOf != "orig-2" || rep.Event.ReplyCommentID != 88 {
		t.Fatalf("dlq replay event target = %+v", rep.Event)
	}

	// Connect ReplayEvent resolves the same target and ListReplies exposes the
	// comment ID / replay_of audit fields.
	mem.events = append(mem.events, state.HookEvent{
		Time: "2026-12-25T00:00:04Z", Project: "demo", Delivery: "orig-3", Event: "issue_comment",
		Status: "accepted", Actor: "carol", Kind: "comment", Action: "created", Domain: event.DomainIssue, Number: 14,
	})
	mem.replies = append(mem.replies, state.ReplyRecord{
		Time: "2026-12-25T00:00:05Z", Project: "demo", Key: "gitea/demo/issue/14",
		Domain: event.DomainIssue, Number: 14, Delivery: "orig-3", CommentID: 99,
		SessionID: "ses_3", Bytes: 12, Excerpt: "reply",
	})
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.EventService/ReplayEvent", map[string]any{"delivery": "orig-3"}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("connect replay = %d: %s", resp.StatusCode, body)
	}
	var connectRep struct {
		Event map[string]any `json:"event"`
	}
	if err := json.Unmarshal(body, &connectRep); err != nil {
		t.Fatal(err)
	}
	// Connect protojson encodes int64 as a string and uses camelCase field names.
	if connectRep.Event["replay"] != true || connectRep.Event["replayOf"] != "orig-3" ||
		connectRep.Event["replyCommentId"] != "99" {
		t.Fatalf("connect replay event target = %+v", connectRep.Event)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.ReplyService/ListReplies", map[string]any{"limit": 10}, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"commentId":"99"`) ||
		!strings.Contains(string(body), `"replayOf":"orig-1"`) {
		t.Fatalf("connect list replies = %d: %s", resp.StatusCode, body)
	}
}

func TestControlViewsAndProjectDeletion(t *testing.T) {
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 3, Projects: []settings.Project{{ID: "demo", GiteaURL: "https://git.example.com", Repo: "o/r", Token: "t", WebhookSecret: "s"}}}
	mem.hasDoc = true
	mem.workers = []state.WorkerStatus{
		{WorkerHeartbeat: state.WorkerHeartbeat{WorkerID: "w1", Summary: &state.WorkerSummary{LastReconcileAt: "2026-12-25T01:00:00Z", LastReconcileChecked: 4, LastReconcileSubmitted: 1}}, Online: true, LastSeen: "2026-12-25T01:00:00Z"},
		{WorkerHeartbeat: state.WorkerHeartbeat{WorkerID: "w2"}, Online: false, LastSeen: "2026-12-24T01:00:00Z"},
	}
	mem.resources["gitea/demo/issue/7"] = state.ResourceState{SessionID: "ses_1", Title: "Demo task", Deliveries: 2, LastCommentID: 5, UpdatedAt: "2026-12-25T00:00:00Z"}
	mem.pending["gitea/demo/pr/8"] = []state.PendingEvent{{Event: eventForTest("d-1"), Seq: 1, ReceivedAt: "2026-12-25T00:00:01Z"}}
	mem.replies = []state.ReplyRecord{{Time: "2026-12-25T00:00:02Z", Project: "demo", Key: "gitea/demo/issue/7", Delivery: "d-0", SessionID: "ses_1", Bytes: 42, Excerpt: "hello"}}
	mem.events = []state.HookEvent{{Project: "demo", Delivery: "d-0", Event: "issue_comment", Status: "accepted"}}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, _ := NewServer(cfg, mem, &fakePublisher{}, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	var overview map[string]any
	_, body := doReq(t, "GET", ts.URL+"/api/overview", nil, true)
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatal(err)
	}
	if overview["projects"] != float64(1) || overview["workers_total"] != float64(2) || overview["workers_online"] != float64(1) ||
		overview["pending"] != float64(1) || overview["resources"] != float64(1) ||
		overview["last_reconcile_checked"] != float64(4) || overview["last_reconcile_submitted"] != float64(1) {
		t.Fatalf("overview = %v", overview)
	}

	var st struct {
		Resources []resourceView `json:"resources"`
		Pending   []pendingView  `json:"pending"`
	}
	_, body = doReq(t, "GET", ts.URL+"/api/state", nil, true)
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Resources) != 1 || st.Resources[0].SessionID != "ses_1" || st.Resources[0].Project != "demo" || st.Resources[0].Number != 7 {
		t.Fatalf("state resources = %+v", st.Resources)
	}
	if len(st.Pending) != 1 || st.Pending[0].Delivery != "d-1" || st.Pending[0].Domain != "pr" || st.Pending[0].Number != 8 {
		t.Fatalf("state pending = %+v", st.Pending)
	}

	// Reset session mapping.
	resp, body := doReq(t, "POST", ts.URL+"/api/resources/reset-session", map[string]any{"key": "gitea/demo/issue/7"}, true)
	if resp.StatusCode != 200 || mem.resources["gitea/demo/issue/7"].SessionID != "" {
		t.Fatalf("reset session = %d %s (session=%q)", resp.StatusCode, body, mem.resources["gitea/demo/issue/7"].SessionID)
	}
	if resp, _ := doReq(t, "POST", ts.URL+"/api/resources/reset-session", map[string]any{"key": "bad/key"}, true); resp.StatusCode != 400 {
		t.Fatalf("invalid reset key = %d, want 400", resp.StatusCode)
	}

	// Worker forget, replies and events.
	if resp, _ := doReq(t, "DELETE", ts.URL+"/api/workers/w2", nil, true); resp.StatusCode != 200 {
		t.Fatalf("delete worker = %d", resp.StatusCode)
	}
	_, body = doReq(t, "GET", ts.URL+"/api/workers", nil, true)
	if strings.Contains(string(body), `"w2"`) || !strings.Contains(string(body), `"w1"`) {
		t.Fatalf("workers after delete = %s", body)
	}
	_, body = doReq(t, "GET", ts.URL+"/api/replies?limit=10", nil, true)
	if !strings.Contains(string(body), `"excerpt":"hello"`) {
		t.Fatalf("replies = %s", body)
	}
	_, body = doReq(t, "GET", ts.URL+"/api/events?limit=10", nil, true)
	if !strings.Contains(string(body), `"delivery":"d-0"`) {
		t.Fatalf("events = %s", body)
	}

	// Delete project with state purge.
	resp, body = doReq(t, "DELETE", ts.URL+"/api/projects/demo?purge=1", nil, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"purged_keys":2`) {
		t.Fatalf("delete project = %d: %s", resp.StatusCode, body)
	}
	if len(mem.doc.Projects) != 0 || len(mem.resources) != 0 || len(mem.pending) != 0 {
		t.Fatalf("project not purged: doc=%+v resources=%v pending=%v", mem.doc.Projects, mem.resources, mem.pending)
	}
	if resp, _ := doReq(t, "DELETE", ts.URL+"/api/projects/demo", nil, true); resp.StatusCode != 404 {
		t.Fatalf("delete missing project = %d, want 404", resp.StatusCode)
	}
}

func eventForTest(delivery string) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainPR, Number: 8,
		Kind: "comment", Action: "created",
	}
}

func TestControlDLQListReplayDelete(t *testing.T) {
	const token = "gitea-token-secret-value"
	const hookSecret = "webhook-secret-value"
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", GiteaURL: "https://git.example.com", Repo: "o/r", Token: token, WebhookSecret: hookSecret,
	}}}
	mem.hasDoc = true
	dlqEvent := event.Event{
		Schema: event.SchemaV1, Delivery: "orig-1", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 12,
		Kind: "comment", Action: "created", Actor: "alice",
	}
	dlqID := state.DLQKey("demo", "orig-1")
	mem.dlq[dlqID] = state.DLQRecord{
		ID: dlqID, Delivery: "orig-1", Project: "demo", Key: dlqEvent.Key(),
		Domain: event.DomainIssue, Number: 12, Kind: "comment", Action: "created",
		Reason: "ttl_expired", Error: "event stream TTL elapsed before the event was processed",
		Event: dlqEvent, FailedAt: "2026-12-25T01:00:00Z",
	}
	ghostEvent := dlqEvent
	ghostEvent.Project = "ghost"
	ghostEvent.Delivery = "ghost-1"
	ghostID := state.DLQKey("ghost", "ghost-1")
	mem.dlq[ghostID] = state.DLQRecord{
		ID: ghostID, Delivery: "ghost-1", Project: "ghost", Domain: event.DomainIssue, Number: 3,
		Kind: "comment", Action: "created", Reason: "max_deliver_exceeded", Event: ghostEvent,
		FailedAt: "2026-12-25T01:05:00Z",
	}

	pub := &fakePublisher{}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, mem, pub, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Basic auth is enforced on every DLQ endpoint.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/dlq"},
		{"GET", "/api/dlq/" + url.PathEscape(dlqID)},
		{"DELETE", "/api/dlq/" + url.PathEscape(dlqID)},
		{"POST", "/api/dlq/" + url.PathEscape(dlqID) + "/replay"},
	} {
		resp, _ := doReq(t, tc.method, ts.URL+tc.path, nil, false)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s without auth = %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}

	resp, body := doReq(t, "GET", ts.URL+"/api/dlq", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("list dlq = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), hookSecret) {
		t.Fatalf("list dlq leaked project secret: %s", body)
	}
	var list struct {
		Records   []state.DLQRecord `json:"records"`
		Supported bool              `json:"supported"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if !list.Supported || len(list.Records) != 2 {
		t.Fatalf("list dlq = %+v", list)
	}

	resp, body = doReq(t, "GET", ts.URL+"/api/dlq/"+url.PathEscape(dlqID), nil, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"reason":"ttl_expired"`) {
		t.Fatalf("get dlq = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), hookSecret) {
		t.Fatalf("get dlq leaked project secret: %s", body)
	}
	if resp, _ := doReq(t, "GET", ts.URL+"/api/dlq/missing-id", nil, true); resp.StatusCode != 404 {
		t.Fatalf("get missing dlq = %d, want 404", resp.StatusCode)
	}

	// Overview counts dead letters.
	_, body = doReq(t, "GET", ts.URL+"/api/overview", nil, true)
	var overview map[string]any
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatal(err)
	}
	if overview["dlq"] != float64(2) {
		t.Fatalf("overview dlq = %v, want 2", overview["dlq"])
	}

	// Replay publishes a fresh replay delivery under the prefixed subject and
	// records a dlq_replay audit event; the original DLQ record is retained.
	resp, body = doReq(t, "POST", ts.URL+"/api/dlq/"+url.PathEscape(dlqID)+"/replay", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("replay dlq = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), hookSecret) {
		t.Fatalf("replay dlq leaked project secret: %s", body)
	}
	var rep struct {
		Status   string      `json:"status"`
		Delivery string      `json:"delivery"`
		Subject  string      `json:"subject"`
		Event    event.Event `json:"event"`
	}
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Status != "published" || rep.Subject != "evt.forgeagent.gitea.demo.issue.12.comment.created" ||
		!strings.HasPrefix(rep.Delivery, "replay-") || rep.Delivery == "orig-1" || !rep.Event.Replay ||
		rep.Event.Project != "demo" || rep.Event.Number != 12 || rep.Event.Actor != "alice" {
		t.Fatalf("replay dlq response = %s", body)
	}
	pub.mu.Lock()
	if len(pub.subjects) != 1 || pub.subjects[0] != rep.Subject {
		t.Fatalf("published subjects = %v", pub.subjects)
	}
	pub.mu.Unlock()
	if _, ok := mem.dlq[dlqID]; !ok {
		t.Fatal("dlq replay must retain the original dead-letter record")
	}
	foundReplayAudit := false
	for _, ev := range mem.events {
		if ev.Event == "dlq_replay" && ev.Status == "accepted" && ev.Delivery == rep.Delivery {
			foundReplayAudit = true
		}
	}
	if !foundReplayAudit {
		t.Fatalf("missing dlq_replay audit event: %+v", mem.events)
	}

	// Replay of a dead letter for an unconfigured project is rejected.
	if resp, _ := doReq(t, "POST", ts.URL+"/api/dlq/"+url.PathEscape(ghostID)+"/replay", nil, true); resp.StatusCode != 400 {
		t.Fatalf("replay unconfigured project dlq = %d, want 400", resp.StatusCode)
	}
	if resp, _ := doReq(t, "POST", ts.URL+"/api/dlq/missing-id/replay", nil, true); resp.StatusCode != 404 {
		t.Fatalf("replay missing dlq = %d, want 404", resp.StatusCode)
	}

	// Publish failures map to 502/504 and are audited as errors.
	pub.mu.Lock()
	pub.err = errors.New("nats down")
	pub.mu.Unlock()
	resp, _ = doReq(t, "POST", ts.URL+"/api/dlq/"+url.PathEscape(dlqID)+"/replay", nil, true)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("replay publish error = %d, want 502", resp.StatusCode)
	}
	pub.mu.Lock()
	pub.err = fmt.Errorf("publish: %w", context.DeadlineExceeded)
	pub.mu.Unlock()
	resp, _ = doReq(t, "POST", ts.URL+"/api/replay", replayRequest{Project: "demo", Number: 12}, true)
	if resp.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("replay publish timeout = %d, want 504", resp.StatusCode)
	}
	errorAudits := 0
	for _, ev := range mem.events {
		if (ev.Event == "dlq_replay" || ev.Event == "replay") && ev.Status == "error" {
			errorAudits++
		}
	}
	if errorAudits != 2 {
		t.Fatalf("error audits = %d, want 2 (%+v)", errorAudits, mem.events)
	}

	// Delete removes the dead letter.
	resp, body = doReq(t, "DELETE", ts.URL+"/api/dlq/"+url.PathEscape(dlqID), nil, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"deleted"`) {
		t.Fatalf("delete dlq = %d: %s", resp.StatusCode, body)
	}
	if _, ok := mem.dlq[dlqID]; ok {
		t.Fatal("dlq record still present after delete")
	}
	if resp, _ := doReq(t, "GET", ts.URL+"/api/dlq/"+url.PathEscape(dlqID), nil, true); resp.StatusCode != 404 {
		t.Fatalf("get deleted dlq = %d, want 404", resp.StatusCode)
	}
}

type plainBackend struct {
	Backend
}

func TestControlWithoutDLQBackend(t *testing.T) {
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{ID: "demo", GiteaURL: "https://git.example.com", Repo: "o/r", Token: "t", WebhookSecret: "s"}}}
	mem.hasDoc = true
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, plainBackend{mem}, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, body := doReq(t, "GET", ts.URL+"/api/dlq", nil, true)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"supported":false`) || !strings.Contains(string(body), `"records":[]`) {
		t.Fatalf("unsupported list dlq = %d: %s", resp.StatusCode, body)
	}
	if resp, _ := doReq(t, "GET", ts.URL+"/api/dlq/x", nil, true); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("unsupported get dlq = %d, want 501", resp.StatusCode)
	}
	if resp, _ := doReq(t, "DELETE", ts.URL+"/api/dlq/x", nil, true); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("unsupported delete dlq = %d, want 501", resp.StatusCode)
	}
	if resp, _ := doReq(t, "POST", ts.URL+"/api/dlq/x/replay", nil, true); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("unsupported replay dlq = %d, want 501", resp.StatusCode)
	}
}

func TestControlBotAccountAndCredentialMasking(t *testing.T) {
	const (
		opToken    = "operator-secret-token-value"
		botToken   = "bot-secret-token-value"
		hookSecret = "hook-secret-value"
	)
	logins := map[string]string{
		opToken:  "operator-user",
		botToken: "agent-bot",
	}
	giteaTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/user" {
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		login := ""
		if strings.HasPrefix(auth, "token ") {
			login = logins[strings.TrimPrefix(auth, "token ")]
		}
		if login == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "login": login})
	}))
	defer giteaTS.Close()

	mem := newMemBackend()
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	p := settings.Project{
		ID: "demo", Name: "Demo", GiteaURL: giteaTS.URL, Repo: "o/r",
		BotUsername: "@agent-bot", Token: opToken, BotToken: botToken, WebhookSecret: hookSecret,
		Triggers: settings.Triggers{MentionNames: []string{"@agent"}},
	}
	resp, body := doReq(t, "PUT", ts.URL+"/api/projects/demo", p, true)
	if resp.StatusCode != 200 {
		t.Fatalf("put project = %d: %s", resp.StatusCode, body)
	}
	for _, secret := range []string{opToken, botToken, hookSecret} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("PUT response leaked %q", secret)
		}
	}
	if !strings.Contains(string(body), `"bot_token_set":true`) {
		t.Fatalf("PUT response missing bot_token_set: %s", body)
	}
	stored := mem.doc.Projects[0]
	if stored.Token != opToken || stored.BotToken != botToken || stored.BotUsername != "agent-bot" {
		t.Fatalf("stored credentials = %+v", stored)
	}

	// The bot endpoint verifies the dedicated bot token, not the operator token.
	resp, body = doReq(t, "GET", ts.URL+"/api/projects/demo/bot", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("check bot = %d: %s", resp.StatusCode, body)
	}
	for _, secret := range []string{opToken, botToken, hookSecret} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("bot check leaked %q", secret)
		}
	}
	var bot botAccountView
	if err := json.Unmarshal(body, &bot); err != nil {
		t.Fatal(err)
	}
	if bot.Login != "agent-bot" || bot.BotUsername != "agent-bot" || bot.Source != "bot_token" || !bot.Matches || bot.Mention != "@agent-bot" {
		t.Fatalf("bot view = %+v", bot)
	}
	if resp, _ := doReq(t, "GET", ts.URL+"/api/projects/demo/bot", nil, false); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated bot check = %d, want 401", resp.StatusCode)
	}

	// Omitting the bot token keeps the stored literal.
	upd := p
	upd.Token, upd.BotToken, upd.WebhookSecret = "", "", ""
	upd.Name = "Renamed"
	resp, body = doReq(t, "PUT", ts.URL+"/api/projects/demo", upd, true)
	if resp.StatusCode != 200 {
		t.Fatalf("preserve update = %d: %s", resp.StatusCode, body)
	}
	if got := mem.doc.Projects[0]; got.Token != opToken || got.BotToken != botToken || got.WebhookSecret != hookSecret {
		t.Fatalf("secrets lost on update: %+v", got)
	}

	// Legacy projects without a dedicated bot token fall back to operator token.
	legacy := settings.Project{
		ID: "legacy", GiteaURL: giteaTS.URL, Repo: "o/r",
		BotUsername: "operator-user", Token: opToken, WebhookSecret: hookSecret,
	}
	if resp, body := doReq(t, "PUT", ts.URL+"/api/projects/legacy", legacy, true); resp.StatusCode != 200 {
		t.Fatalf("put legacy = %d: %s", resp.StatusCode, body)
	}
	resp, body = doReq(t, "GET", ts.URL+"/api/projects/legacy/bot", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("legacy bot check = %d: %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &bot); err != nil {
		t.Fatal(err)
	}
	if bot.Login != "operator-user" || bot.Source != "operator_token" || !bot.Matches {
		t.Fatalf("legacy bot view = %+v", bot)
	}

	// Mismatched bot username is reported without failing the check.
	mismatch := legacy
	mismatch.ID = "mismatch"
	mismatch.BotUsername = "someone-else"
	if resp, body := doReq(t, "PUT", ts.URL+"/api/projects/mismatch", mismatch, true); resp.StatusCode != 200 {
		t.Fatalf("put mismatch = %d: %s", resp.StatusCode, body)
	}
	resp, body = doReq(t, "GET", ts.URL+"/api/projects/mismatch/bot", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("mismatch bot check = %d: %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &bot); err != nil {
		t.Fatal(err)
	}
	if bot.Login != "operator-user" || bot.Matches {
		t.Fatalf("mismatch bot view = %+v", bot)
	}

	// Gitea rejects an invalid credential: 502 and no secret in the response.
	bad := legacy
	bad.ID = "bad"
	bad.Token = "invalid-token-value"
	if resp, body := doReq(t, "PUT", ts.URL+"/api/projects/bad", bad, true); resp.StatusCode != 200 {
		t.Fatalf("put bad = %d: %s", resp.StatusCode, body)
	}
	resp, body = doReq(t, "GET", ts.URL+"/api/projects/bad/bot", nil, true)
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(string(body), "invalid-token-value") {
		t.Fatalf("bad bot check = %d body=%s", resp.StatusCode, body)
	}
}

func TestSeedIfEmpty(t *testing.T) {
	mem := newMemBackend()
	path := filepath.Join(t.TempDir(), "platform.json")
	raw := `{"projects":[{"id":"demo","gitea_url":"https://git.example.com","repo":"o/r","name":"Demo","token":"tok","webhook_secret":"sec","triggers":{"mention_names":["Agent"]}}]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	seeded, err := SeedIfEmpty(mem, path)
	if err != nil || !seeded {
		t.Fatalf("seed = %v, %v", seeded, err)
	}
	if mem.doc.Revision != 1 || len(mem.doc.Projects) != 1 || mem.doc.Projects[0].ID != "demo" || mem.doc.Projects[0].Triggers.MentionNames[0] != "@agent" {
		t.Fatalf("seeded doc = %+v", mem.doc)
	}
	seeded, err = SeedIfEmpty(mem, path)
	if err != nil || seeded {
		t.Fatalf("second seed = %v, %v (want false, nil)", seeded, err)
	}
}
