package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/database"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func TestDBBackendMigrationAndHybridWrites(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "control.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })

	kv := newMemBackend()
	kv.hasDoc = true
	kv.doc = settings.Document{Revision: 3, Projects: []settings.Project{{ID: "demo", GiteaURL: "https://git.example", Repo: "o/r"}}}
	kv.users["admin"] = state.UserAccount{Username: "admin", PasswordHash: "hash", Role: "owner"}
	kv.agents["0001"] = state.AgentRecord{WorkerID: "0001", Name: "Agent", TokenHash: "token-hash"}
	kv.sessions["session-live"] = state.SessionRecord{Username: "admin", ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
	kv.sessions["session-expired"] = state.SessionRecord{Username: "admin", ExpiresAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)}

	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.MigrateFromKV(); err != nil {
		t.Fatalf("MigrateFromKV: %v", err)
	}
	// Idempotent second migration.
	if err := backend.MigrateFromKV(); err != nil {
		t.Fatalf("second MigrateFromKV: %v", err)
	}
	if u, found, err := backend.GetUser("admin"); err != nil || !found || u.Role != "owner" {
		t.Fatalf("migrated user = %+v found=%v err=%v", u, found, err)
	}
	if a, found, err := backend.GetAgent("0001"); err != nil || !found || a.TokenHash != "token-hash" {
		t.Fatalf("migrated agent = %+v found=%v err=%v", a, found, err)
	}
	if doc, found, err := backend.LoadPlatformConfig(); err != nil || !found || doc.Revision != 3 {
		t.Fatalf("migrated doc = %+v found=%v err=%v", doc, found, err)
	}
	revs, err := dbStore.ListPlatformRevisions(10)
	if err != nil || len(revs) != 1 || revs[0].Revision != 3 {
		t.Fatalf("revisions after migration = %+v err=%v", revs, err)
	}
	if rec, found, err := backend.GetSession("session-live"); err != nil || !found || rec.Username != "admin" {
		t.Fatalf("migrated session = %+v found=%v err=%v", rec, found, err)
	}
	if _, found, _ := backend.GetSession("session-expired"); found {
		t.Fatal("expired KV session should not be migrated")
	}
	if len(kv.sessions) != 0 {
		t.Fatalf("KV sessions should be purged after migration: %+v", kv.sessions)
	}

	// Migration backfilled normalized config rows from the migrated snapshot.
	if projects, err := dbStore.ListProjectConfigs(); err != nil || len(projects) != 1 || projects[0].ProjectID != "demo" || projects[0].Revision != 3 {
		t.Fatalf("migrated project configs = %+v err=%v", projects, err)
	}

	// Platform save updates KV projection, appends DB snapshot and syncs
	// normalized project/agent config rows.
	doc := kv.doc
	doc.Projects[0].Name = "Renamed"
	doc.Workers = map[string]settings.WorkerSettings{
		"0001": {Projects: []string{"demo"}, Role: "committer"},
	}
	saved, err := backend.SavePlatformConfig(doc)
	if err != nil || saved.Revision != 4 {
		t.Fatalf("SavePlatformConfig = %+v err=%v", saved, err)
	}
	// DB is authoritative; the KV runtime cache converges asynchronously.
	if err := backend.SyncPlatformProjection(); err != nil {
		t.Fatalf("SyncPlatformProjection: %v", err)
	}
	if got, _, _ := kv.LoadPlatformConfig(); got.Projects[0].Name != "Renamed" || got.Revision != 4 {
		t.Fatalf("KV projection = %+v", got)
	}
	// KV is only a derived cache: stale/divergent KV content never leaks back
	// into DB reads.
	kv.mu.Lock()
	kv.doc = settings.Document{Revision: 99, Projects: []settings.Project{{ID: "stale", Name: "Stale"}}}
	kv.mu.Unlock()
	if got, found, err := backend.LoadPlatformConfig(); err != nil || !found || got.Revision != 4 || got.Projects[0].Name != "Renamed" {
		t.Fatalf("DB-primary LoadPlatformConfig = %+v found=%v err=%v", got, found, err)
	}
	if latest, found, err := dbStore.LatestPlatformConfig(); err != nil || !found || latest.Revision != 4 || latest.Projects[0].Name != "Renamed" {
		t.Fatalf("DB latest = %+v found=%v err=%v", latest, found, err)
	}
	if projects, err := dbStore.ListProjectConfigs(); err != nil || len(projects) != 1 || projects[0].Name != "Renamed" || projects[0].Revision != 4 {
		t.Fatalf("normalized projects = %+v err=%v", projects, err)
	}
	if agents, err := dbStore.ListAgentConfigs(); err != nil || len(agents) != 1 || agents[0].WorkerID != "0001" || agents[0].Role != "committer" || agents[0].Revision != 4 {
		t.Fatalf("normalized agents = %+v err=%v", agents, err)
	}

	// New agent is written to DB and mirrored to KV for relay heartbeat auth.
	agent := state.AgentRecord{WorkerID: "0002", Name: "Agent 2", TokenHash: "hash-0002"}
	if err := backend.PutAgent(agent); err != nil {
		t.Fatalf("PutAgent: %v", err)
	}
	if a, found, _ := kv.GetAgent("0002"); !found || a.TokenHash != "hash-0002" {
		t.Fatalf("KV agent mirror = %+v found=%v", a, found)
	}
	if a, found, err := backend.GetAgentByTokenHash("hash-0002"); err != nil || !found || a.WorkerID != "0002" {
		t.Fatalf("DB agent token lookup = %+v found=%v err=%v", a, found, err)
	}
	if err := backend.DeleteAgent("0002"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := kv.GetAgent("0002"); found {
		t.Fatal("KV agent mirror not deleted")
	}
	if _, found, _ := backend.GetAgent("0002"); found {
		t.Fatal("DB agent not deleted")
	}
}

func TestDBBackendSessionsAndAuditViaHTTP(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "control.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	kv := newMemBackend()
	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, backend, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Login persists the session in DB (not KV) and returns a bearer token.
	resp, body := connectPost(t, ts.URL, "/forgeagent.v1.AuthService/Login", map[string]any{
		"username": "admin", "password": "test-password",
	}, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d %s", resp.StatusCode, body)
	}
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &login); err != nil || login.Token == "" {
		t.Fatalf("decode login token: %v body=%s", err, body)
	}
	if n, err := dbStore.CountSessions(); err != nil || n != 1 {
		t.Fatalf("DB sessions = %d err=%v", n, err)
	}
	if len(kv.sessions) != 0 {
		t.Fatalf("KV should not hold DB-mode sessions: %+v", kv.sessions)
	}

	// Bearer session authenticates Me and Logout deletes it from DB.
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/forgeagent.v1.AuthService/Me", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+login.Token)
	meResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	meBody, _ := io.ReadAll(meResp.Body)
	_ = meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK || !strings.Contains(string(meBody), `"admin"`) {
		t.Fatalf("session me = %d %s", meResp.StatusCode, meBody)
	}
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/forgeagent.v1.AuthService/Logout", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+login.Token)
	logoutResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusOK {
		t.Fatalf("logout status = %d", logoutResp.StatusCode)
	}
	if n, err := dbStore.CountSessions(); err != nil || n != 0 {
		t.Fatalf("DB sessions after logout = %d err=%v", n, err)
	}

	// Mutating handlers record audit rows with the authenticated actor.
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.ProjectService/PutProject", map[string]any{
		"project": map[string]any{
			"id": "remote", "name": "Remote", "giteaUrl": "https://git.example.com", "repo": "o/r",
			"botUsername": "bot", "token": "operator-secret", "botToken": "bot-secret", "webhookSecret": "hook-secret",
		},
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put project = %d %s", resp.StatusCode, body)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.UserService/CreateUser", map[string]any{
		"username": "alice", "password": "alice-password-123", "role": "viewer",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create user = %d %s", resp.StatusCode, body)
	}
	audits, err := dbStore.ListAudit(20)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	got := map[string]database.AuditRecord{}
	for _, a := range audits {
		got[a.Action] = a
		if a.Actor != "admin" {
			t.Fatalf("audit actor = %q action=%s", a.Actor, a.Action)
		}
		for _, secret := range []string{"test-password", "operator-secret", "bot-secret", "hook-secret", "alice-password-123"} {
			if strings.Contains(a.Detail, secret) {
				t.Fatalf("audit detail leaked secret %q: %+v", secret, a)
			}
		}
	}
	if _, ok := got["project.save"]; !ok {
		t.Fatalf("missing project.save audit: %+v", audits)
	}
	if row, ok := got["user.create"]; !ok || row.Resource != "user:alice" || row.Detail != "role=viewer" {
		t.Fatalf("user.create audit = %+v", got["user.create"])
	}

	// AuditService.ListAudit exposes persisted rows over Connect with filters.
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", map[string]any{
		"actor": "admin", "action": "project.save", "limit": 10,
	}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) ||
		!strings.Contains(string(body), `"action":"project.save"`) ||
		strings.Contains(string(body), `"action":"user.create"`) ||
		strings.Contains(string(body), `"actor":"alice"`) {
		t.Fatalf("list audit = %d %s", resp.StatusCode, body)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", map[string]any{
		"action": "missing.action",
	}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) ||
		strings.Contains(string(body), `"records":[{`) {
		t.Fatalf("list audit empty = %d %s", resp.StatusCode, body)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", map[string]any{
		"actor": strings.Repeat("a", 129),
	}, true)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"invalid_argument"`) {
		t.Fatalf("list audit too long = %d %s", resp.StatusCode, body)
	}
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.AuditService/ListAudit", map[string]any{}, false)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("list audit unauth = %d %s", resp.StatusCode, body)
	}
}

type flakyProjectionBackend struct {
	*memBackend
	fail  bool
	calls int
}

func (f *flakyProjectionBackend) ProjectPlatformConfig(doc settings.Document) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail {
		return errors.New("kv projection unavailable")
	}
	f.doc = doc
	f.hasDoc = true
	return nil
}

func TestDBBackendPlatformProjectionRetryRebuildAndWake(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "projection.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	kv := newMemBackend()
	flaky := &flakyProjectionBackend{memBackend: kv, fail: true}
	backend, err := NewDBBackend(flaky, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := settings.Document{Projects: []settings.Project{{ID: "demo", Name: "Demo", GiteaURL: "https://git.example", Repo: "o/r"}}}
	saved, err := backend.SavePlatformConfig(first)
	if err != nil || saved.Revision != 1 {
		t.Fatalf("SavePlatformConfig = %+v err=%v", saved, err)
	}
	// The DB commit succeeds without touching KV; the projection cursor stays
	// pending until the projector succeeds.
	if _, found, _ := kv.LoadPlatformConfig(); found {
		t.Fatal("SavePlatformConfig must not dual-write KV directly")
	}
	if desired, found, err := dbStore.PlatformProjectionDesired(); err != nil || !found || desired != 1 {
		t.Fatalf("projection desired = %d found=%v err=%v", desired, found, err)
	}
	if err := backend.SyncPlatformProjection(); err == nil {
		t.Fatal("expected projection failure while KV is unavailable")
	}
	flaky.mu.Lock()
	flaky.fail = false
	flaky.mu.Unlock()
	if err := backend.SyncPlatformProjection(); err != nil {
		t.Fatalf("SyncPlatformProjection: %v", err)
	}
	got, found, err := kv.LoadPlatformConfig()
	if err != nil || !found || got.Revision != 1 || len(got.Projects) != 1 || got.Projects[0].Name != "Demo" {
		t.Fatalf("KV projection = %+v found=%v err=%v", got, found, err)
	}
	// KV cache loss is rebuilt from the DB snapshot/cursor.
	flaky.mu.Lock()
	flaky.doc = settings.Document{}
	flaky.hasDoc = false
	flaky.mu.Unlock()
	if err := backend.SyncPlatformProjection(); err != nil {
		t.Fatalf("rebuild projection: %v", err)
	}
	if got, found, _ := kv.LoadPlatformConfig(); !found || got.Revision != 1 || got.Projects[0].Name != "Demo" {
		t.Fatalf("rebuilt KV projection = %+v found=%v", got, found)
	}
	// Same DB revision is a projection no-op.
	flaky.mu.Lock()
	before := flaky.calls
	flaky.mu.Unlock()
	if err := backend.SyncPlatformProjection(); err != nil {
		t.Fatalf("idempotent SyncPlatformProjection: %v", err)
	}
	flaky.mu.Lock()
	after := flaky.calls
	flaky.mu.Unlock()
	if after != before {
		t.Fatalf("matching KV revision should skip projection: calls %d -> %d", before, after)
	}

	// Background projector wakes immediately on save and converges.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go backend.RunPlatformProjector(ctx, time.Hour)
	second := settings.Document{Projects: []settings.Project{{ID: "demo2", Name: "Demo2", GiteaURL: "https://git.example", Repo: "o/r"}}}
	saved2, err := backend.SavePlatformConfig(second)
	if err != nil || saved2.Revision != 2 {
		t.Fatalf("second SavePlatformConfig = %+v err=%v", saved2, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, found, err = kv.LoadPlatformConfig()
		if err == nil && found && got.Revision == 2 && len(got.Projects) == 1 && got.Projects[0].ID == "demo2" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("projector did not converge: found=%v doc=%+v err=%v", found, got, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDBBackendConfigRevisionsViaHTTP(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "revisions.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	kv := newMemBackend()
	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	const (
		operatorSecret = "tok-secret-value"
		botSecret      = "bot-secret-value"
		hookSecret     = "hook-secret-value"
	)
	first := settings.Document{
		Projects: []settings.Project{{
			ID: "demo", Name: "Demo", Repo: "o/r", BotUsername: "bot", Agent: "0001",
			Model: "p/m", Paused: true,
			Token: operatorSecret, BotToken: botSecret, WebhookSecret: hookSecret,
		}},
		Workers: map[string]settings.WorkerSettings{
			"0002": {Projects: []string{"demo"}, Model: "w/m2", Role: "viewer"},
			"0001": {Projects: []string{"demo"}, Model: "w/m1", Role: "committer"},
		},
	}
	saved1, err := backend.SavePlatformConfig(first)
	if err != nil || saved1.Revision != 1 {
		t.Fatalf("save revision 1 = %+v err=%v", saved1, err)
	}
	second := first
	second.Revision = saved1.Revision
	second.Projects[0].Name = "Demo Renamed"
	saved2, err := backend.SavePlatformConfig(second)
	if err != nil || saved2.Revision != 2 {
		t.Fatalf("save revision 2 = %+v err=%v", second, err)
	}

	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, backend, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", ownerAuth, map[string]any{"limit": 10})
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(string(body), `"available":true`) ||
		!strings.Contains(string(body), `"revision":"2"`) ||
		!strings.Contains(string(body), `"name":"Demo Renamed"`) ||
		!strings.Contains(string(body), `"tokenSet":true`) ||
		!strings.Contains(string(body), `"botTokenSet":true`) ||
		!strings.Contains(string(body), `"webhookSecretSet":true`) ||
		!strings.Contains(string(body), `"paused":true`) ||
		!strings.Contains(string(body), `"workerId":"0001"`) ||
		!strings.Contains(string(body), `"role":"committer"`) ||
		!strings.Contains(string(body), `"updatedAt":"`) {
		t.Fatalf("list config revisions = %d %s", resp.StatusCode, body)
	}
	// Newest snapshot first and secrets never echoed.
	if strings.Index(string(body), `"revision":"2"`) > strings.Index(string(body), `"revision":"1"`) {
		t.Fatalf("revisions not newest first: %s", body)
	}
	for _, secret := range []string{operatorSecret, botSecret, hookSecret} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("config revisions leaked secret %q: %s", secret, body)
		}
	}
	// Limit truncates to the newest snapshots.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", ownerAuth, map[string]any{"limit": 1})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"revision":"2"`) || strings.Contains(string(body), `"revision":"1"`) {
		t.Fatalf("list config revisions limit = %d %s", resp.StatusCode, body)
	}

	// Viewer is denied; unauthenticated is rejected.
	resp, body = connectPost(t, ts.URL, "/forgeagent.v1.UserService/CreateUser", map[string]any{
		"username": "viewer1", "password": "viewer-pass-1", "role": "viewer",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create viewer = %d %s", resp.StatusCode, body)
	}
	viewerAuth := "Bearer " + loginTestUser(t, ts.URL, "viewer1", "viewer-pass-1")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", viewerAuth, map[string]any{})
	expectConnectCode(t, resp, body, "permission_denied")
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ConfigService/ListConfigRevisions", "", map[string]any{})
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("list config revisions unauth = %d %s", resp.StatusCode, body)
	}

	// A snapshot written without credentials still sanitizes to *_set=false.
	if _, err := dbStore.SavePlatformSnapshot(settings.Document{Revision: 3, Projects: []settings.Project{{ID: "bad", Token: "hidden-secret"}}}); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}
	rows, err := backend.QueryConfigRevisions(5)
	if err != nil || len(rows) != 3 || rows[0].Revision != 3 {
		t.Fatalf("QueryConfigRevisions = %+v err=%v", rows, err)
	}
	if rows[0].Projects[0].TokenSet != true {
		t.Fatalf("revision 3 token flag = %+v", rows[0].Projects)
	}
}

func TestDBBackendProjectGuardViaHTTP(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "guard.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	const workerToken = "worker-guard-token"
	if err := dbStore.PutAgent(state.AgentRecord{
		WorkerID: "0001", Name: "Agent", TokenHash: auth.HashSessionToken(workerToken),
	}); err != nil {
		t.Fatalf("PutAgent: %v", err)
	}
	kv := newMemBackend()
	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, backend, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	workerAuth := "Bearer " + workerToken
	policy := map[string]any{
		"maxConcurrentTurns": 1, "minTriggerInterval": "30s",
		"maxTriggersPerMinute": 2, "maxTriggersPerDay": 10,
		"maxConsecutiveFailures": 2, "cooldown": "1m",
	}
	admit := func(authHeader, workerID, delivery string) (*http.Response, []byte, string) {
		t.Helper()
		resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/AdmitProjectGuard", authHeader, map[string]any{
			"workerId": workerID, "project": "demo", "resourceKey": "gitea/demo/issue/" + delivery,
			"delivery": delivery, "policy": policy, "slotTtlMs": 60000,
		})
		var parsed struct {
			SlotID string `json:"slotId"`
		}
		_ = json.Unmarshal(body, &parsed)
		return resp, body, parsed.SlotID
	}

	// First admission reserves a slot; the second new delivery is blocked by
	// the shared project concurrency limit.
	resp, body, slotID := admit(workerAuth, "0001", "d-1")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) ||
		!strings.Contains(string(body), `"allowed":true`) || !strings.HasPrefix(slotID, "d-1:") {
		t.Fatalf("admit d-1 = %d %s slot=%q", resp.StatusCode, body, slotID)
	}
	resp, body, _ = admit(workerAuth, "0001", "d-2")
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"allowed":true`) ||
		!strings.Contains(string(body), `"reason":"project_concurrency"`) {
		t.Fatalf("admit d-2 blocked = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/ReleaseProjectGuard", workerAuth, map[string]any{
		"workerId": "0001", "project": "demo", "slotId": slotID,
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) {
		t.Fatalf("release guard = %d %s", resp.StatusCode, body)
	}
	// Retry of the already admitted delivery is allowed again after release.
	resp, body, retrySlot := admit(workerAuth, "0001", "d-1")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"allowed":true`) || retrySlot == "" {
		t.Fatalf("retry admit d-1 = %d %s slot=%q", resp.StatusCode, body, retrySlot)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/ReleaseProjectGuard", workerAuth, map[string]any{
		"workerId": "0001", "project": "demo", "slotId": retrySlot,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("release retry slot = %d %s", resp.StatusCode, body)
	}

	// Two failures trip the shared circuit breaker; subsequent admission is
	// denied with circuit_open until cooldown expires.
	fail := func() (*http.Response, []byte) {
		t.Helper()
		return rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/RecordProjectGuardFailure", workerAuth, map[string]any{
			"workerId": "0001", "project": "demo", "maxConsecutiveFailures": 2, "cooldownMs": 60000,
		})
	}
	resp, body = fail()
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"tripped":true`) ||
		!strings.Contains(string(body), `"available":true`) {
		t.Fatalf("first failure = %d %s", resp.StatusCode, body)
	}
	resp, body = fail()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"tripped":true`) {
		t.Fatalf("second failure = %d %s", resp.StatusCode, body)
	}
	resp, body, _ = admit(workerAuth, "0001", "d-3")
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"allowed":true`) ||
		!strings.Contains(string(body), `"reason":"circuit_open"`) {
		t.Fatalf("admit circuit open = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/RecordProjectGuardSuccess", workerAuth, map[string]any{
		"workerId": "0001", "project": "demo",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) {
		t.Fatalf("record success = %d %s", resp.StatusCode, body)
	}

	// Worker auth binding and policy validation.
	resp, body, _ = admit(workerAuth, "0002", "d-4")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), `"permission_denied"`) {
		t.Fatalf("mismatched worker = %d %s", resp.StatusCode, body)
	}
	resp, body, _ = admit("Bearer wrong-token", "0001", "d-4")
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("bad worker token = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/AdmitProjectGuard", workerAuth, map[string]any{
		"workerId": "0001", "project": "demo", "delivery": "d-5",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"invalid_argument"`) {
		t.Fatalf("missing policy = %d %s", resp.StatusCode, body)
	}

	// Bootstrap directs workers to the database-backed guardrail RPCs.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.WorkerService/Bootstrap", workerAuth, map[string]any{"workerId": "0001"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"guardrailsBackend":"database"`) {
		t.Fatalf("bootstrap guardrails backend = %d %s", resp.StatusCode, body)
	}
}

func TestDBBackendReportUsageHTTP(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "usage.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })
	const workerToken = "worker-usage-token"
	if err := dbStore.PutAgent(state.AgentRecord{
		WorkerID: "0001", Name: "Agent", TokenHash: auth.HashSessionToken(workerToken),
	}); err != nil {
		t.Fatalf("PutAgent: %v", err)
	}
	kv := newMemBackend()
	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}
	srv, err := NewServer(cfg, backend, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	call := func(token string, body any) (*http.Response, []byte) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/forgeagent.v1.WorkerService/ReportUsage", strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, data
	}
	report := map[string]any{
		"workerId": "0001", "project": "demo", "delivery": "d-1", "sessionId": "s-1",
		"model": "agnes/agnes-2.0-flash", "inputTokens": 120, "outputTokens": 34, "durationMs": 1500,
	}
	resp, body := call(workerToken, report)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"recorded":true`) {
		t.Fatalf("report usage = %d %s", resp.StatusCode, body)
	}
	// Retry with the same delivery updates in place.
	report["inputTokens"] = 130
	report["outputTokens"] = 40
	resp, body = call(workerToken, report)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry report usage = %d %s", resp.StatusCode, body)
	}
	rows, err := dbStore.ListUsage(10)
	if err != nil {
		t.Fatalf("ListUsage: %v", err)
	}
	if len(rows) != 1 || rows[0].WorkerID != "0001" || rows[0].Project != "demo" || rows[0].Delivery != "d-1" ||
		rows[0].SessionID != "s-1" || rows[0].Model != "agnes/agnes-2.0-flash" ||
		rows[0].InputTokens != 130 || rows[0].OutputTokens != 40 || rows[0].DurationMS != 1500 {
		t.Fatalf("usage rows = %+v", rows)
	}
	// Worker ID must match the token binding.
	mismatch := map[string]any{"workerId": "0002", "project": "demo"}
	if resp, body := call(workerToken, mismatch); resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), `"permission_denied"`) {
		t.Fatalf("mismatch worker_id = %d %s", resp.StatusCode, body)
	}
	if resp, body := call("wrong-token", report); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("bad token = %d %s", resp.StatusCode, body)
	}
	if resp, body := call(workerToken, map[string]any{"workerId": "0001"}); resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"invalid_argument"`) {
		t.Fatalf("missing project = %d %s", resp.StatusCode, body)
	}
	// The console queries persisted usage through UsageService.ListUsage.
	ownerToken := loginTestUser(t, ts.URL, "admin", "test-password")
	ownerAuth := "Bearer " + ownerToken
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UsageService/ListUsage", ownerAuth, map[string]any{
		"limit": 10, "project": "demo", "workerId": "0001",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) ||
		!strings.Contains(string(body), `"model":"agnes/agnes-2.0-flash"`) ||
		!strings.Contains(string(body), `"delivery":"d-1"`) ||
		!strings.Contains(string(body), `"inputTokens":"130"`) ||
		!strings.Contains(string(body), `"records":"1"`) {
		t.Fatalf("list usage = %d %s", resp.StatusCode, body)
	}
	// Filters that match no rows return totals zero rather than failing.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UsageService/ListUsage", ownerAuth, map[string]any{
		"project": "other",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"available":true`) ||
		strings.Contains(string(body), `"delivery":"d-1"`) || strings.Contains(string(body), `"records":[]`) {
		t.Fatalf("list usage filter = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.UsageService/ListUsage", "", map[string]any{})
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"unauthenticated"`) {
		t.Fatalf("list usage unauth = %d %s", resp.StatusCode, body)
	}
}
