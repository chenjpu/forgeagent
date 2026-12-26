package database

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func openTestSQLite(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "forgeagent.db")
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	st, err := Open(context.Background(), Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("Open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestStoreUsersAgentsAndSnapshotsSQLite(t *testing.T) {
	st := openTestSQLite(t)
	if st.Driver() != "sqlite" {
		t.Fatalf("driver = %q", st.Driver())
	}

	// Users CRUD.
	if err := st.PutUser(state.UserAccount{Username: "admin", DisplayName: "Admin", PasswordHash: "hash", Role: "owner"}); err != nil {
		t.Fatalf("PutUser insert: %v", err)
	}
	u, found, err := st.GetUser("admin")
	if err != nil || !found || u.Role != "owner" || u.CreatedAt == "" {
		t.Fatalf("GetUser = %+v found=%v err=%v", u, found, err)
	}
	u.DisplayName = "Root"
	u.Role = "owner"
	if err := st.PutUser(u); err != nil {
		t.Fatalf("PutUser update: %v", err)
	}
	users, err := st.ListUsers()
	if err != nil || len(users) != 1 || users[0].DisplayName != "Root" {
		t.Fatalf("ListUsers = %+v err=%v", users, err)
	}
	if err := st.DeleteUser("admin"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.GetUser("admin"); found {
		t.Fatal("user should be deleted")
	}

	// Agents CRUD + token lookup.
	rec := state.AgentRecord{WorkerID: "0001", Name: "Agent", TokenHash: "hash-1", CreatedBy: "admin"}
	if err := st.PutAgent(rec); err != nil {
		t.Fatalf("PutAgent insert: %v", err)
	}
	got, found, err := st.GetAgent("0001")
	if err != nil || !found || got.TokenHash != "hash-1" {
		t.Fatalf("GetAgent = %+v found=%v err=%v", got, found, err)
	}
	byHash, found, err := st.GetAgentByTokenHash("hash-1")
	if err != nil || !found || byHash.WorkerID != "0001" {
		t.Fatalf("GetAgentByTokenHash = %+v found=%v err=%v", byHash, found, err)
	}
	rec.RotatedAt = "2026-12-26T10:00:00Z"
	rec.TokenHash = "hash-2"
	rec.Disabled = true
	if err := st.PutAgent(rec); err != nil {
		t.Fatalf("PutAgent update: %v", err)
	}
	got, _, _ = st.GetAgent("0001")
	if got.TokenHash != "hash-2" || !got.Disabled || got.RotatedAt == "" {
		t.Fatalf("updated agent = %+v", got)
	}
	if err := st.DeleteAgent("0001"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.GetAgent("0001"); found {
		t.Fatal("agent should be deleted")
	}

	// Platform snapshots + audit + usage.
	doc := settings.Document{Projects: []settings.Project{{ID: "demo", GiteaURL: "https://git.example", Repo: "o/r"}}}
	if _, err := st.SavePlatformSnapshot(doc); err != nil {
		t.Fatalf("SavePlatformSnapshot 1: %v", err)
	}
	doc.Projects[0].Name = "Renamed"
	saved, err := st.SavePlatformSnapshot(doc)
	if err != nil || saved.Revision != 2 {
		t.Fatalf("SavePlatformSnapshot 2 = %+v err=%v", saved, err)
	}
	latest, found, err := st.LatestPlatformConfig()
	if err != nil || !found || latest.Revision != 2 || latest.Projects[0].Name != "Renamed" {
		t.Fatalf("LatestPlatformConfig = %+v found=%v err=%v", latest, found, err)
	}
	revs, err := st.ListPlatformRevisions(10)
	if err != nil || len(revs) != 2 || revs[0].Revision != 2 {
		t.Fatalf("ListPlatformRevisions = %+v err=%v", revs, err)
	}
	if err := st.AddAudit(AuditRecord{Actor: "admin", Action: "update_project", Resource: "demo"}); err != nil {
		t.Fatal(err)
	}
	audits, err := st.ListAudit(10)
	if err != nil || len(audits) != 1 || audits[0].Action != "update_project" {
		t.Fatalf("ListAudit = %+v err=%v", audits, err)
	}
	// QueryAudit filters by exact actor/action and returns newest first.
	if err := st.AddAudit(AuditRecord{Actor: "alice", Action: "user.create", Resource: "user:bob"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddAudit(AuditRecord{Actor: "alice", Action: "agent.update", Resource: "agent:0001"}); err != nil {
		t.Fatal(err)
	}
	byActor, err := st.QueryAudit(AuditFilter{Actor: "alice"}, 10)
	if err != nil || len(byActor) != 2 || byActor[0].Action != "agent.update" || byActor[1].Action != "user.create" {
		t.Fatalf("QueryAudit actor = %+v err=%v", byActor, err)
	}
	byAction, err := st.QueryAudit(AuditFilter{Action: "user.create"}, 10)
	if err != nil || len(byAction) != 1 || byAction[0].Actor != "alice" || byAction[0].Resource != "user:bob" {
		t.Fatalf("QueryAudit action = %+v err=%v", byAction, err)
	}
	limited, err := st.QueryAudit(AuditFilter{Actor: "alice"}, 1)
	if err != nil || len(limited) != 1 || limited[0].Action != "agent.update" {
		t.Fatalf("QueryAudit limit = %+v err=%v", limited, err)
	}
	none, err := st.QueryAudit(AuditFilter{Actor: "nobody"}, 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("QueryAudit missing = %+v err=%v", none, err)
	}
	if err := st.AddUsage(UsageRecord{Project: "demo", WorkerID: "0001", Delivery: "d-1", SessionID: "s-1", Model: "m/x", InputTokens: 10, OutputTokens: 20, DurationMS: 100}); err != nil {
		t.Fatal(err)
	}
	// Retry of the same (worker_id, delivery) updates in place instead of duplicating.
	if err := st.AddUsage(UsageRecord{Project: "demo", WorkerID: "0001", Delivery: "d-1", SessionID: "s-1", Model: "m/x", InputTokens: 12, OutputTokens: 25, DurationMS: 150}); err != nil {
		t.Fatal(err)
	}
	usage, err := st.ListUsage(10)
	if err != nil || len(usage) != 1 || usage[0].OutputTokens != 25 || usage[0].Model != "m/x" || usage[0].DurationMS != 150 {
		t.Fatalf("ListUsage = %+v err=%v", usage, err)
	}
	// QueryUsage filters rows and aggregates totals over the whole match.
	if err := st.AddUsage(UsageRecord{Project: "demo", WorkerID: "0002", Delivery: "d-2", InputTokens: 5, OutputTokens: 7, DurationMS: 100}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddUsage(UsageRecord{Project: "other", WorkerID: "0001", Delivery: "d-3", InputTokens: 8, OutputTokens: 9, DurationMS: 50}); err != nil {
		t.Fatal(err)
	}
	rows, totals, err := st.QueryUsage(UsageFilter{Project: "demo"}, 1)
	if err != nil || len(rows) != 1 || rows[0].Delivery != "d-2" ||
		totals.Records != 2 || totals.InputTokens != 17 || totals.OutputTokens != 32 || totals.DurationMS != 250 {
		t.Fatalf("QueryUsage project = %+v totals=%+v err=%v", rows, totals, err)
	}
	rows, totals, err = st.QueryUsage(UsageFilter{WorkerID: "0001"}, 10)
	if err != nil || len(rows) != 2 || rows[0].Delivery != "d-3" || rows[1].Delivery != "d-1" ||
		totals.Records != 2 || totals.InputTokens != 20 || totals.OutputTokens != 34 || totals.DurationMS != 200 {
		t.Fatalf("QueryUsage worker = %+v totals=%+v err=%v", rows, totals, err)
	}
	rows, totals, err = st.QueryUsage(UsageFilter{}, 10)
	if err != nil || len(rows) != 3 || totals.Records != 3 || totals.InputTokens != 25 || totals.OutputTokens != 41 || totals.DurationMS != 300 {
		t.Fatalf("QueryUsage all = %+v totals=%+v err=%v", rows, totals, err)
	}
	rows, totals, err = st.QueryUsage(UsageFilter{Project: "missing"}, 10)
	if err != nil || len(rows) != 0 || totals.Records != 0 || totals.InputTokens != 0 {
		t.Fatalf("QueryUsage missing = %+v totals=%+v err=%v", rows, totals, err)
	}
}

func TestStoreSyncPlatformConfigSQLite(t *testing.T) {
	st := openTestSQLite(t)
	doc := settings.Document{
		Revision: 5,
		Projects: []settings.Project{{
			ID: "demo", Name: "Demo", Provider: "gitea", GiteaURL: "https://git.example", Repo: "o/r",
			BotUsername: "bot", Agent: "general", Workdir: "work", ToolProfile: "read_only", Model: "p/m",
			Token: "operator-secret", BotToken: "bot-secret", WebhookSecret: "hook-secret", Paused: true,
			Permissions: []settings.PermissionRule{{Action: "read", Resource: "*", Effect: "allow"}},
			Publish:     settings.PublishConfig{Enabled: true, BaseBranch: "main", BranchPrefix: "fa/"},
			Guardrails:  &settings.GuardrailsConfig{MaxConcurrentTurns: 1},
			Triggers:    settings.Triggers{MentionNames: []string{"@agent"}, Labels: []string{"ai"}},
		}},
		Workers: map[string]settings.WorkerSettings{
			"0001": {Projects: []string{"demo"}, Model: "p/m", Role: "committer", Guardrails: &settings.GuardrailsConfig{MaxTriggersPerDay: 100}},
		},
	}
	if err := st.SyncPlatformConfig(doc); err != nil {
		t.Fatalf("SyncPlatformConfig: %v", err)
	}
	projects, err := st.ListProjectConfigs()
	if err != nil || len(projects) != 1 {
		t.Fatalf("ListProjectConfigs = %+v err=%v", projects, err)
	}
	p := projects[0]
	if p.ProjectID != "demo" || p.Name != "Demo" || p.Provider != "gitea" || p.Repo != "o/r" || p.Paused != true ||
		p.Revision != 5 || !p.TokenSet || !p.BotTokenSet || !p.WebhookSecretSet || p.Model != "p/m" ||
		!strings.Contains(p.TriggersJSON, "@agent") || !strings.Contains(p.PermissionsJSON, "read") ||
		!strings.Contains(p.PublishJSON, `"enabled":true`) || !strings.Contains(p.GuardrailsJSON, `"max_concurrent_turns":1`) {
		t.Fatalf("project config row = %+v", p)
	}
	if rendered := fmt.Sprintf("%+v", p); strings.Contains(rendered, "operator-secret") || strings.Contains(rendered, "bot-secret") || strings.Contains(rendered, "hook-secret") {
		t.Fatalf("project config row leaked secret: %+v", p)
	}
	agents, err := st.ListAgentConfigs()
	if err != nil || len(agents) != 1 {
		t.Fatalf("ListAgentConfigs = %+v err=%v", agents, err)
	}
	a := agents[0]
	if a.WorkerID != "0001" || a.Revision != 5 || a.Model != "p/m" || a.Role != "committer" ||
		!strings.Contains(a.ProjectsJSON, "demo") || !strings.Contains(a.GuardrailsJSON, `"max_triggers_per_day":100`) {
		t.Fatalf("agent config row = %+v", a)
	}
	// A later sync replaces stale rows and removes deleted projects/agents.
	doc.Revision = 6
	doc.Projects[0].Name = "Renamed"
	doc.Projects[0].Paused = false
	doc.Projects[0].BotToken = ""
	doc.Workers = nil
	if err := st.SyncPlatformConfig(doc); err != nil {
		t.Fatalf("SyncPlatformConfig second: %v", err)
	}
	projects, _ = st.ListProjectConfigs()
	if len(projects) != 1 || projects[0].Name != "Renamed" || projects[0].Paused || projects[0].BotTokenSet || projects[0].Revision != 6 {
		t.Fatalf("updated project configs = %+v", projects)
	}
	if agents, err := st.ListAgentConfigs(); err != nil || len(agents) != 0 {
		t.Fatalf("agent configs after clear = %+v err=%v", agents, err)
	}
}

func TestStoreIdempotentSnapshotRevisions(t *testing.T) {
	st := openTestSQLite(t)
	doc := settings.Document{Revision: 7, Projects: []settings.Project{{ID: "demo"}}}
	if _, err := st.SavePlatformSnapshot(doc); err != nil {
		t.Fatalf("first explicit snapshot: %v", err)
	}
	// Re-saving the same explicit revision must be idempotent, not allocate 8.
	if saved, err := st.SavePlatformSnapshot(doc); err != nil || saved.Revision != 7 {
		t.Fatalf("second explicit snapshot = %+v err=%v", saved, err)
	}
	revs, err := st.ListPlatformRevisions(10)
	if err != nil || len(revs) != 1 || revs[0].Revision != 7 {
		t.Fatalf("revisions = %+v err=%v", revs, err)
	}
	// Revision 0 allocates the next revision.
	gen, err := st.SavePlatformSnapshot(settings.Document{})
	if err != nil || gen.Revision != 8 {
		t.Fatalf("generated snapshot = %+v err=%v", gen, err)
	}
}

func TestStoreSessionsSQLite(t *testing.T) {
	st := openTestSQLite(t)
	now := time.Now().UTC()
	future := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)

	if err := st.PutSession("hash-a", state.SessionRecord{Username: "alice", ExpiresAt: future}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	if err := st.PutSession("hash-b", state.SessionRecord{Username: "bob", ExpiresAt: future}); err != nil {
		t.Fatalf("PutSession b: %v", err)
	}
	if rec, found, err := st.GetSession("hash-a"); err != nil || !found || rec.Username != "alice" || rec.ExpiresAt == "" {
		t.Fatalf("GetSession = %+v found=%v err=%v", rec, found, err)
	}
	// Update existing session.
	if err := st.PutSession("hash-a", state.SessionRecord{Username: "alice2", ExpiresAt: future}); err != nil {
		t.Fatalf("PutSession update: %v", err)
	}
	if rec, found, _ := st.GetSession("hash-a"); !found || rec.Username != "alice2" {
		t.Fatalf("updated session = %+v found=%v", rec, found)
	}
	// Expired session is rejected and lazily deleted.
	if err := st.PutSession("hash-old", state.SessionRecord{Username: "old", ExpiresAt: past}); err != nil {
		t.Fatalf("PutSession expired: %v", err)
	}
	if _, found, err := st.GetSession("hash-old"); err != nil || found {
		t.Fatalf("expired GetSession found=%v err=%v", found, err)
	}
	if n, err := st.CountSessions(); err != nil || n != 2 {
		t.Fatalf("CountSessions = %d err=%v", n, err)
	}
	// Periodic sweep removes expired rows.
	if err := st.PutSession("hash-expired", state.SessionRecord{Username: "eve", ExpiresAt: past}); err != nil {
		t.Fatalf("PutSession expired 2: %v", err)
	}
	if n, err := st.DeleteExpiredSessions(now); err != nil || n != 1 {
		t.Fatalf("DeleteExpiredSessions = %d err=%v", n, err)
	}
	if err := st.DeleteUserSessions("alice2"); err != nil {
		t.Fatalf("DeleteUserSessions: %v", err)
	}
	if _, found, _ := st.GetSession("hash-a"); found {
		t.Fatal("alice session should be revoked")
	}
	if _, found, _ := st.GetSession("hash-b"); !found {
		t.Fatal("bob session should remain")
	}
	if err := st.DeleteSession("hash-b"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if n, err := st.CountSessions(); err != nil || n != 0 {
		t.Fatalf("final CountSessions = %d err=%v", n, err)
	}
}

// TestStorePostgresOptional exercises the PostgreSQL dialect against a real
// database when FORGEAGENT_TEST_POSTGRES_DSN is set. Without it the test is
// explicitly skipped (a skip is not a pass).
func TestStorePostgresOptional(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("FORGEAGENT_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set FORGEAGENT_TEST_POSTGRES_DSN to run the PostgreSQL integration test")
	}
	st, err := Open(context.Background(), Config{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("Open postgres: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if st.Driver() != "postgres" {
		t.Fatalf("driver = %q", st.Driver())
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	username := "pg-user-" + suffix
	workerID := "pg-agent-" + suffix
	if err := st.PutUser(state.UserAccount{Username: username, PasswordHash: "hash", Role: "viewer"}); err != nil {
		t.Fatalf("PutUser: %v", err)
	}
	if u, found, err := st.GetUser(username); err != nil || !found || u.Role != "viewer" {
		t.Fatalf("GetUser = %+v found=%v err=%v", u, found, err)
	}
	if err := st.DeleteUser(username); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	rec := state.AgentRecord{WorkerID: workerID, Name: "Postgres Agent", TokenHash: "hash-" + suffix}
	if err := st.PutAgent(rec); err != nil {
		t.Fatalf("PutAgent: %v", err)
	}
	if a, found, err := st.GetAgent(workerID); err != nil || !found || a.TokenHash != rec.TokenHash {
		t.Fatalf("GetAgent = %+v found=%v err=%v", a, found, err)
	}
	if err := st.DeleteAgent(workerID); err != nil {
		t.Fatalf("DeleteAgent: %v", err)
	}
	sessionHash := "pg-session-" + suffix
	if err := st.PutSession(sessionHash, state.SessionRecord{Username: username, ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	if _, found, err := st.GetSession(sessionHash); err != nil || !found {
		t.Fatalf("GetSession found=%v err=%v", found, err)
	}
	if err := st.DeleteSession(sessionHash); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := st.AddAudit(AuditRecord{Actor: "test", Action: "pg_integration", Resource: workerID}); err != nil {
		t.Fatalf("AddAudit: %v", err)
	}
	pgAction := "pg_integration_" + suffix
	if err := st.AddAudit(AuditRecord{Actor: "pg-actor-" + suffix, Action: pgAction, Resource: workerID}); err != nil {
		t.Fatalf("AddAudit filtered: %v", err)
	}
	pgAudits, err := st.QueryAudit(AuditFilter{Actor: "pg-actor-" + suffix, Action: pgAction}, 10)
	if err != nil || len(pgAudits) != 1 || pgAudits[0].Action != pgAction || pgAudits[0].Resource != workerID {
		t.Fatalf("QueryAudit = %+v err=%v", pgAudits, err)
	}
	if err := st.AddUsage(UsageRecord{Project: "pg", WorkerID: workerID, Delivery: suffix, Model: "m/pg", InputTokens: 1}); err != nil {
		t.Fatalf("AddUsage: %v", err)
	}
	if err := st.AddUsage(UsageRecord{Project: "pg", WorkerID: workerID, Delivery: suffix, Model: "m/pg", InputTokens: 2}); err != nil {
		t.Fatalf("AddUsage retry: %v", err)
	}
	usage, err := st.ListUsage(10)
	if err != nil {
		t.Fatalf("ListUsage: %v", err)
	}
	foundUsage := false
	for _, u := range usage {
		if u.WorkerID == workerID && u.Delivery == suffix {
			foundUsage = true
			if u.InputTokens != 2 || u.Model != "m/pg" {
				t.Fatalf("updated usage = %+v", u)
			}
		}
	}
	if !foundUsage {
		t.Fatal("usage row not found")
	}
	if err := st.AddUsage(UsageRecord{Project: "pg-filter", WorkerID: workerID, Delivery: suffix + "-b", InputTokens: 5, OutputTokens: 7, DurationMS: 9}); err != nil {
		t.Fatalf("AddUsage filtered: %v", err)
	}
	pgRows, pgTotals, err := st.QueryUsage(UsageFilter{Project: "pg-filter", WorkerID: workerID}, 10)
	if err != nil || len(pgRows) != 1 || pgRows[0].Delivery != suffix+"-b" ||
		pgTotals.Records != 1 || pgTotals.InputTokens != 5 || pgTotals.OutputTokens != 7 || pgTotals.DurationMS != 9 {
		t.Fatalf("QueryUsage = %+v totals=%+v err=%v", pgRows, pgTotals, err)
	}
	projectID := "pg-project-" + suffix
	cfgDoc := settings.Document{
		Revision: 9001,
		Projects: []settings.Project{{ID: projectID, GiteaURL: "https://git.example", Repo: "o/r", Token: "pg-secret"}},
		Workers:  map[string]settings.WorkerSettings{workerID: {Projects: []string{projectID}, Role: "viewer"}},
	}
	if err := st.SyncPlatformConfig(cfgDoc); err != nil {
		t.Fatalf("SyncPlatformConfig: %v", err)
	}
	projects, err := st.ListProjectConfigs()
	if err != nil || len(projects) != 1 || projects[0].ProjectID != projectID || !projects[0].TokenSet || projects[0].Revision != 9001 {
		t.Fatalf("ListProjectConfigs = %+v err=%v", projects, err)
	}
	agents, err := st.ListAgentConfigs()
	if err != nil || len(agents) != 1 || agents[0].WorkerID != workerID || agents[0].Role != "viewer" {
		t.Fatalf("ListAgentConfigs = %+v err=%v", agents, err)
	}
	snap, err := st.SavePlatformSnapshot(settings.Document{
		UpdatedAt: "2026-12-25T00:00:00Z",
		Projects:  []settings.Project{{ID: projectID, Name: "PG", Token: "pg-secret"}},
		Workers:   map[string]settings.WorkerSettings{workerID: {Projects: []string{projectID}, Role: "viewer"}},
	})
	if err != nil || snap.Revision <= 0 {
		t.Fatalf("SavePlatformSnapshot = %+v err=%v", snap, err)
	}
	pgRevs, err := st.ListPlatformRevisions(50)
	if err != nil {
		t.Fatalf("ListPlatformRevisions: %v", err)
	}
	foundRev := false
	for _, r := range pgRevs {
		if r.Revision == snap.Revision {
			foundRev = true
		}
	}
	if !foundRev {
		t.Fatalf("ListPlatformRevisions missing revision %d: %+v", snap.Revision, pgRevs)
	}
}

func TestDatabaseConfigSQLiteDefaultAndEnv(t *testing.T) {
	cfg := Config{Driver: "sqlite"}
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("sqlite default: %v", err)
	}
	if !strings.Contains(cfg.DSNValue(), "foreign_keys(1)") || !strings.Contains(cfg.DSNValue(), "_txlock=immediate") {
		t.Fatalf("sqlite default dsn = %q", cfg.DSNValue())
	}
	t.Setenv("TEST_DB_DSN", "postgres://user@127.0.0.1/db")
	pg := Config{Driver: "postgresql", DSNEnv: "TEST_DB_DSN"}
	if err := pg.Normalize(); err != nil || pg.Driver != "postgres" || pg.DSNValue() == "" {
		t.Fatalf("postgres env normalize = %+v err=%v", pg, err)
	}
	missing := Config{Driver: "postgres"}
	if err := missing.Normalize(); err == nil {
		t.Fatal("postgres without dsn should fail")
	}
}
