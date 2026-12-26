package database

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/skudra-go/ant"
	"github.com/skudra-go/ant/dialect/postgres"
	"github.com/skudra-go/ant/dialect/sqlite"
	"github.com/skudra-go/ant/migrate"

	// Database drivers.
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

//go:embed migrations
var migrationsFS embed.FS

// Store wraps the ant database context and exposes repository methods for the
// control plane's cold/warm data.
type Store struct {
	db     *AppDB
	driver string
	now    func() time.Time
}

// Open connects to SQLite or PostgreSQL, applies embedded migrations and
// returns the Store. The caller must Close it.
func Open(ctx context.Context, cfg Config) (*Store, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	if !cfg.Enabled() {
		return nil, errors.New("database is not configured")
	}
	d := sqlite.Dialect
	if cfg.Driver == "postgres" {
		d = postgres.Dialect
	}
	db, err := ant.Open[AppDB](ctx, d, cfg.DSNValue())
	if err != nil {
		return nil, fmt.Errorf("open %s database: %w", cfg.Driver, err)
	}
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open embedded migrations: %w", err)
	}
	if err := migrate.Up(ctx, db, migrate.Config{FS: sub, PerDialect: true}); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply database migrations: %w", err)
	}
	return &Store{db: db, driver: cfg.Driver, now: func() time.Time { return time.Now().UTC() }}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Driver returns the configured database driver.
func (s *Store) Driver() string { return s.driver }

// ---- users ----

func parseTime(raw string) time.Time {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	return time.Time{}
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func userFromModel(r *UserRecord) state.UserAccount {
	created := formatTime(r.CreatedAt)
	updated := formatTime(r.UpdatedAt)
	return state.UserAccount{
		Username: r.Username, DisplayName: r.DisplayName, PasswordHash: r.PasswordHash,
		Role: r.Role, Disabled: r.Disabled, CreatedAt: created, UpdatedAt: updated, CreatedBy: r.CreatedBy,
	}
}

func (s *Store) ListUsers() ([]state.UserAccount, error) {
	rows, err := s.db.Users.OrderBy(&Users.Username).All(context.Background())
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out := make([]state.UserAccount, 0, len(rows))
	for _, r := range rows {
		out = append(out, userFromModel(r))
	}
	return out, nil
}

func (s *Store) GetUser(username string) (state.UserAccount, bool, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return state.UserAccount{}, false, nil
	}
	row, err := s.db.Users.Where(ant.Eq(&Users.Username, username)).First(context.Background())
	if errors.Is(err, ant.ErrNotFound) {
		return state.UserAccount{}, false, nil
	}
	if err != nil {
		return state.UserAccount{}, false, fmt.Errorf("get user %s: %w", username, err)
	}
	return userFromModel(row), true, nil
}

func (s *Store) PutUser(u state.UserAccount) error {
	u.Username = strings.TrimSpace(u.Username)
	if u.Username == "" {
		return errors.New("user username is required")
	}
	ctx := context.Background()
	row, err := s.db.Users.Where(ant.Eq(&Users.Username, u.Username)).First(ctx)
	if errors.Is(err, ant.ErrNotFound) {
		row = &UserRecord{
			Username: u.Username, DisplayName: u.DisplayName, PasswordHash: u.PasswordHash,
			Role: u.Role, Disabled: u.Disabled, CreatedBy: u.CreatedBy,
		}
		row.CreatedAt = parseTime(u.CreatedAt)
		row.UpdatedAt = parseTime(u.UpdatedAt)
		if row.CreatedAt.IsZero() {
			row.CreatedAt = s.now()
		}
		if row.UpdatedAt.IsZero() {
			row.UpdatedAt = s.now()
		}
		if err := s.db.Users.Insert(ctx, row); err != nil {
			return fmt.Errorf("insert user %s: %w", u.Username, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get user %s: %w", u.Username, err)
	}
	updated := parseTime(u.UpdatedAt)
	if updated.IsZero() {
		updated = s.now()
	}
	_, err = s.db.Users.Where(ant.Eq(&Users.Username, u.Username)).Update(ctx,
		ant.Set(&Users.DisplayName, u.DisplayName),
		ant.Set(&Users.PasswordHash, u.PasswordHash),
		ant.Set(&Users.Role, u.Role),
		ant.Set(&Users.Disabled, u.Disabled),
		ant.Set(&Users.UpdatedAt, updated),
	)
	if err != nil {
		return fmt.Errorf("update user %s: %w", u.Username, err)
	}
	return nil
}

func (s *Store) DeleteUser(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil
	}
	_, err := s.db.Users.Where(ant.Eq(&Users.Username, username)).Delete(context.Background())
	if err != nil {
		return fmt.Errorf("delete user %s: %w", username, err)
	}
	return nil
}

// ---- agents ----

func agentFromModel(r *AgentRecord) state.AgentRecord {
	rec := state.AgentRecord{
		WorkerID: r.WorkerID, Name: r.Name, TokenHash: r.TokenHash, Disabled: r.Disabled,
		CreatedAt: formatTime(r.CreatedAt), UpdatedAt: formatTime(r.UpdatedAt), CreatedBy: r.CreatedBy,
	}
	if r.RotatedAt != nil {
		rec.RotatedAt = formatTime(*r.RotatedAt)
	}
	return rec
}

func (s *Store) ListAgents() ([]state.AgentRecord, error) {
	rows, err := s.db.Agents.OrderBy(&Agents.WorkerID).All(context.Background())
	if err != nil {
		return nil, fmt.Errorf("list agents: %w", err)
	}
	out := make([]state.AgentRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, agentFromModel(r))
	}
	return out, nil
}

func (s *Store) GetAgent(workerID string) (state.AgentRecord, bool, error) {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return state.AgentRecord{}, false, nil
	}
	row, err := s.db.Agents.Where(ant.Eq(&Agents.WorkerID, workerID)).First(context.Background())
	if errors.Is(err, ant.ErrNotFound) {
		return state.AgentRecord{}, false, nil
	}
	if err != nil {
		return state.AgentRecord{}, false, fmt.Errorf("get agent %s: %w", workerID, err)
	}
	return agentFromModel(row), true, nil
}

func (s *Store) PutAgent(rec state.AgentRecord) error {
	rec.WorkerID = strings.TrimSpace(rec.WorkerID)
	if rec.WorkerID == "" {
		return errors.New("agent worker_id is required")
	}
	if strings.TrimSpace(rec.TokenHash) == "" {
		return errors.New("agent token hash is required")
	}
	ctx := context.Background()
	_, err := s.db.Agents.Where(ant.Eq(&Agents.WorkerID, rec.WorkerID)).First(ctx)
	if errors.Is(err, ant.ErrNotFound) {
		r := &AgentRecord{
			WorkerID: rec.WorkerID, Name: rec.Name, TokenHash: rec.TokenHash,
			Disabled: rec.Disabled, CreatedBy: rec.CreatedBy,
		}
		r.CreatedAt = parseTime(rec.CreatedAt)
		r.UpdatedAt = parseTime(rec.UpdatedAt)
		if r.CreatedAt.IsZero() {
			r.CreatedAt = s.now()
		}
		if r.UpdatedAt.IsZero() {
			r.UpdatedAt = s.now()
		}
		if t := parseTime(rec.RotatedAt); !t.IsZero() {
			r.RotatedAt = &t
		}
		if err := s.db.Agents.Insert(ctx, r); err != nil {
			return fmt.Errorf("insert agent %s: %w", rec.WorkerID, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get agent %s: %w", rec.WorkerID, err)
	}
	updated := parseTime(rec.UpdatedAt)
	if updated.IsZero() {
		updated = s.now()
	}
	var rotated *time.Time
	if t := parseTime(rec.RotatedAt); !t.IsZero() {
		rotated = &t
	}
	_, err = s.db.Agents.Where(ant.Eq(&Agents.WorkerID, rec.WorkerID)).Update(ctx,
		ant.Set(&Agents.Name, rec.Name),
		ant.Set(&Agents.TokenHash, rec.TokenHash),
		ant.Set(&Agents.Disabled, rec.Disabled),
		ant.Set(&Agents.RotatedAt, rotated),
		ant.Set(&Agents.UpdatedAt, updated),
	)
	if err != nil {
		return fmt.Errorf("update agent %s: %w", rec.WorkerID, err)
	}
	return nil
}

func (s *Store) DeleteAgent(workerID string) error {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return nil
	}
	_, err := s.db.Agents.Where(ant.Eq(&Agents.WorkerID, workerID)).Delete(context.Background())
	if err != nil {
		return fmt.Errorf("delete agent %s: %w", workerID, err)
	}
	return nil
}

func (s *Store) GetAgentByTokenHash(tokenHash string) (state.AgentRecord, bool, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return state.AgentRecord{}, false, nil
	}
	row, err := s.db.Agents.Where(ant.Eq(&Agents.TokenHash, tokenHash)).First(context.Background())
	if errors.Is(err, ant.ErrNotFound) {
		return state.AgentRecord{}, false, nil
	}
	if err != nil {
		return state.AgentRecord{}, false, fmt.Errorf("get agent by token hash: %w", err)
	}
	return agentFromModel(row), true, nil
}

// ---- console sessions ----

func sessionFromModel(row *Session) state.SessionRecord {
	return state.SessionRecord{Username: row.Username, ExpiresAt: formatTime(row.ExpiresAt)}
}

func (s *Store) PutSession(tokenHash string, rec state.SessionRecord) error {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return errors.New("session token hash is required")
	}
	expires := parseTime(rec.ExpiresAt)
	ctx := context.Background()
	_, err := s.db.Sessions.Where(ant.Eq(&Sessions.TokenHash, tokenHash)).First(ctx)
	if errors.Is(err, ant.ErrNotFound) {
		row := &Session{TokenHash: tokenHash, Username: rec.Username, ExpiresAt: expires}
		row.CreatedAt = s.now()
		row.UpdatedAt = row.CreatedAt
		if err := s.db.Sessions.Insert(ctx, row); err != nil {
			return fmt.Errorf("insert session: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("get session: %w", err)
	}
	_, err = s.db.Sessions.Where(ant.Eq(&Sessions.TokenHash, tokenHash)).Update(ctx,
		ant.Set(&Sessions.Username, rec.Username),
		ant.Set(&Sessions.ExpiresAt, expires),
		ant.Set(&Sessions.UpdatedAt, s.now()),
	)
	if err != nil {
		return fmt.Errorf("update session: %w", err)
	}
	return nil
}

func (s *Store) GetSession(tokenHash string) (state.SessionRecord, bool, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return state.SessionRecord{}, false, nil
	}
	row, err := s.db.Sessions.Where(ant.Eq(&Sessions.TokenHash, tokenHash)).First(context.Background())
	if errors.Is(err, ant.ErrNotFound) {
		return state.SessionRecord{}, false, nil
	}
	if err != nil {
		return state.SessionRecord{}, false, fmt.Errorf("get session: %w", err)
	}
	if !row.ExpiresAt.IsZero() && !row.ExpiresAt.After(s.now()) {
		_ = s.DeleteSession(tokenHash)
		return state.SessionRecord{}, false, nil
	}
	return sessionFromModel(row), true, nil
}

func (s *Store) DeleteSession(tokenHash string) error {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return nil
	}
	if _, err := s.db.Sessions.Where(ant.Eq(&Sessions.TokenHash, tokenHash)).Delete(context.Background()); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *Store) DeleteUserSessions(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil
	}
	if _, err := s.db.Sessions.Where(ant.Eq(&Sessions.Username, username)).Delete(context.Background()); err != nil {
		return fmt.Errorf("delete sessions for user %s: %w", username, err)
	}
	return nil
}

func (s *Store) CountSessions() (int64, error) {
	n, err := s.db.Sessions.Count(context.Background())
	if err != nil {
		return 0, fmt.Errorf("count sessions: %w", err)
	}
	return n, nil
}

// DeleteExpiredSessions removes sessions whose ExpiresAt is at or before now.
// Sessions with a zero ExpiresAt never expire.
func (s *Store) DeleteExpiredSessions(now time.Time) (int64, error) {
	rows, err := s.db.Sessions.All(context.Background())
	if err != nil {
		return 0, fmt.Errorf("list sessions: %w", err)
	}
	var deleted int64
	for _, row := range rows {
		if row.ExpiresAt.IsZero() || row.ExpiresAt.After(now) {
			continue
		}
		if _, err := s.db.Sessions.Where(ant.Eq(&Sessions.TokenHash, row.TokenHash)).Delete(context.Background()); err != nil {
			return deleted, fmt.Errorf("delete expired session: %w", err)
		}
		deleted++
	}
	return deleted, nil
}

// ---- platform config snapshots ----

func (s *Store) LatestPlatformConfig() (settings.Document, bool, error) {
	row, err := s.db.PlatformRevisions.OrderByDesc(&PlatformRevisions.Revision).First(context.Background())
	if errors.Is(err, ant.ErrNotFound) {
		return settings.Document{}, false, nil
	}
	if err != nil {
		return settings.Document{}, false, fmt.Errorf("load platform config: %w", err)
	}
	var doc settings.Document
	if err := json.Unmarshal([]byte(row.Document), &doc); err != nil {
		return settings.Document{}, false, fmt.Errorf("decode platform config revision %d: %w", row.Revision, err)
	}
	return doc, true, nil
}

// SavePlatformSnapshot inserts an immutable platform config revision. If doc
// has Revision 0 it allocates latest+1. An explicit revision that already
// exists is treated as already persisted (idempotent); generated revisions
// retry on contention.
func (s *Store) SavePlatformSnapshot(doc settings.Document) (settings.Document, error) {
	ctx := context.Background()
	explicit := doc.Revision > 0
	for attempt := 0; attempt < 4; attempt++ {
		if doc.Revision <= 0 {
			latest, err := s.db.PlatformRevisions.OrderByDesc(&PlatformRevisions.Revision).First(ctx)
			if err == nil {
				doc.Revision = latest.Revision + 1
			} else if errors.Is(err, ant.ErrNotFound) {
				doc.Revision = 1
			} else {
				return doc, fmt.Errorf("load latest platform revision: %w", err)
			}
		}
		if doc.UpdatedAt == "" {
			doc.UpdatedAt = s.now().UTC().Format(time.RFC3339)
		}
		data, err := json.Marshal(doc)
		if err != nil {
			return doc, err
		}
		row := &PlatformRevision{Revision: doc.Revision, Document: string(data)}
		row.CreatedAt = s.now()
		row.UpdatedAt = row.CreatedAt
		if err := s.db.PlatformRevisions.Insert(ctx, row); err != nil {
			if ant.IsUniqueViolation(err) {
				if explicit {
					// Same revision was already backfilled/persisted; idempotent.
					return doc, nil
				}
				doc.Revision = 0
				continue
			}
			return doc, fmt.Errorf("save platform snapshot revision %d: %w", doc.Revision, err)
		}
		return doc, nil
	}
	return doc, errors.New("save platform snapshot: too much revision contention")
}

// ListPlatformRevisions returns revision history metadata newest first.
func (s *Store) ListPlatformRevisions(limit int) ([]PlatformRevision, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.PlatformRevisions.OrderByDesc(&PlatformRevisions.Revision).Limit(limit).All(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]PlatformRevision, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Revision > out[j].Revision })
	return out, nil
}

// ---- audit & usage ----

func (s *Store) AddAudit(a AuditRecord) error {
	a.CreatedAt = s.now()
	a.UpdatedAt = a.CreatedAt
	if err := s.db.AuditRecords.Insert(context.Background(), &a); err != nil {
		return fmt.Errorf("insert audit record: %w", err)
	}
	return nil
}

func (s *Store) ListAudit(limit int) ([]AuditRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.AuditRecords.OrderByDesc(&AuditRecords.ID).Limit(limit).All(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]AuditRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	return out, nil
}

// AddUsage persists one per-turn usage record. Reports are idempotent per
// (worker_id, delivery): a retry updates the existing row instead of creating
// a duplicate.
func (s *Store) AddUsage(u UsageRecord) error {
	ctx := context.Background()
	if strings.TrimSpace(u.WorkerID) != "" && strings.TrimSpace(u.Delivery) != "" {
		row, err := s.db.UsageRecords.Where(
			ant.Eq(&UsageRecords.WorkerID, u.WorkerID),
			ant.Eq(&UsageRecords.Delivery, u.Delivery),
		).First(ctx)
		if err == nil {
			_, err = s.db.UsageRecords.Where(ant.Eq(&UsageRecords.ID, row.ID)).Update(ctx,
				ant.Set(&UsageRecords.Project, u.Project),
				ant.Set(&UsageRecords.SessionID, u.SessionID),
				ant.Set(&UsageRecords.Model, u.Model),
				ant.Set(&UsageRecords.InputTokens, u.InputTokens),
				ant.Set(&UsageRecords.OutputTokens, u.OutputTokens),
				ant.Set(&UsageRecords.DurationMS, u.DurationMS),
				ant.Set(&UsageRecords.UpdatedAt, s.now()),
			)
			if err != nil {
				return fmt.Errorf("update usage record: %w", err)
			}
			return nil
		}
		if !errors.Is(err, ant.ErrNotFound) {
			return fmt.Errorf("lookup usage record: %w", err)
		}
	}
	u.CreatedAt = s.now()
	u.UpdatedAt = u.CreatedAt
	if err := s.db.UsageRecords.Insert(ctx, &u); err != nil {
		return fmt.Errorf("insert usage record: %w", err)
	}
	return nil
}

func (s *Store) ListUsage(limit int) ([]UsageRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.UsageRecords.OrderByDesc(&UsageRecords.ID).Limit(limit).All(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]UsageRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	return out, nil
}
