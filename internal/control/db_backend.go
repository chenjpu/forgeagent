package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/database"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

// DBBackend is the hybrid control-plane backend: cold/warm configuration data
// (platform config history, users, agents, audit/usage) lives in the relational
// DB; hot runtime state (events, workers, replies, resources, pending,
// sessions, DLQ, project guardrails) stays in JetStream KV. Platform config and
// agent records are mirrored to KV so relay/worker watchers and heartbeat auth
// keep working unchanged.
type DBBackend struct {
	kv  Backend
	db  *database.Store
	log func(string, ...any)
}

// NewDBBackend wraps kv with the relational DB store.
func NewDBBackend(kv Backend, db *database.Store, logf func(string, ...any)) (*DBBackend, error) {
	if kv == nil {
		return nil, errors.New("kv backend is nil")
	}
	if db == nil {
		return nil, errors.New("database store is nil")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &DBBackend{kv: kv, db: db, log: logf}, nil
}

// MigrateFromKV copies existing cold data from NATS KV into an empty DB. It is
// idempotent: collections that already have DB rows are left untouched.
func (b *DBBackend) MigrateFromKV() error {
	if users, err := b.db.ListUsers(); err != nil {
		return err
	} else if len(users) == 0 {
		kvUsers, err := b.kv.ListUsers()
		if err != nil {
			return fmt.Errorf("migrate users from KV: %w", err)
		}
		for _, u := range kvUsers {
			if err := b.db.PutUser(u); err != nil {
				return fmt.Errorf("migrate user %s: %w", u.Username, err)
			}
		}
		if len(kvUsers) > 0 {
			b.log("control: migrated %d user(s) from NATS KV to DB", len(kvUsers))
		}
	}
	if agents, err := b.db.ListAgents(); err != nil {
		return err
	} else if len(agents) == 0 {
		kvAgents, err := b.kv.ListAgents()
		if err != nil {
			return fmt.Errorf("migrate agents from KV: %w", err)
		}
		for _, a := range kvAgents {
			if err := b.db.PutAgent(a); err != nil {
				return fmt.Errorf("migrate agent %s: %w", a.WorkerID, err)
			}
		}
		if len(kvAgents) > 0 {
			b.log("control: migrated %d agent(s) from NATS KV to DB", len(kvAgents))
		}
	}
	if _, found, err := b.db.LatestPlatformConfig(); err != nil {
		return err
	} else if !found {
		if doc, ok, err := b.kv.LoadPlatformConfig(); err != nil {
			return fmt.Errorf("migrate platform config from KV: %w", err)
		} else if ok {
			if _, err := b.db.SavePlatformSnapshot(doc); err != nil {
				return fmt.Errorf("migrate platform config snapshot: %w", err)
			}
			b.log("control: migrated platform config revision %d from NATS KV to DB", doc.Revision)
		}
	}
	// Backfill normalized project/agent config projections from the latest DB
	// snapshot (covers upgrades from phase-1 snapshot-only databases).
	if doc, found, err := b.db.LatestPlatformConfig(); err != nil {
		return err
	} else if found {
		projects, err := b.db.ListProjectConfigs()
		if err != nil {
			return err
		}
		agents, err := b.db.ListAgentConfigs()
		if err != nil {
			return err
		}
		if len(projects) == 0 && len(agents) == 0 && (len(doc.Projects) > 0 || len(doc.Workers) > 0) {
			if err := b.db.SyncPlatformConfig(doc); err != nil {
				return fmt.Errorf("backfill normalized platform config: %w", err)
			}
			b.log("control: backfilled normalized project/agent config from platform revision %d", doc.Revision)
		}
	}
	// Sessions migrate once when the DB has none. KV sessions are purged after
	// migration so a logged-out session cannot be resurrected on a later boot.
	if count, err := b.db.CountSessions(); err != nil {
		return err
	} else if count == 0 {
		if lister, ok := b.kv.(SessionLister); ok {
			kvSessions, err := lister.ListSessions()
			if err != nil {
				return fmt.Errorf("migrate sessions from KV: %w", err)
			}
			now := time.Now().UTC()
			migrated := 0
			for tokenHash, rec := range kvSessions {
				if expires, err := time.Parse(time.RFC3339, rec.ExpiresAt); err == nil && !expires.After(now) {
					_ = b.kv.DeleteSession(tokenHash)
					continue
				}
				if err := b.db.PutSession(tokenHash, rec); err != nil {
					return fmt.Errorf("migrate session: %w", err)
				}
				migrated++
				if err := b.kv.DeleteSession(tokenHash); err != nil {
					return fmt.Errorf("purge migrated KV session: %w", err)
				}
			}
			if migrated > 0 {
				b.log("control: migrated %d session(s) from NATS KV to DB", migrated)
			}
		}
	}
	return nil
}

// ---- platform config ----

func (b *DBBackend) LoadPlatformConfig() (settings.Document, bool, error) {
	dbDoc, dbFound, err := b.db.LatestPlatformConfig()
	if err != nil {
		return settings.Document{}, false, err
	}
	kvDoc, kvFound, err := b.kv.LoadPlatformConfig()
	if err != nil {
		return settings.Document{}, false, err
	}
	// If DB is up to date (or newer), use it; if KV has a newer revision
	// (e.g. crash between KV projection write and DB snapshot insert), repair DB.
	if kvFound && (!dbFound || kvDoc.Revision > dbDoc.Revision) {
		if _, err := b.db.SavePlatformSnapshot(kvDoc); err != nil {
			b.log("control: backfill platform config snapshot failed: %v", err)
		} else if err := b.db.SyncPlatformConfig(kvDoc); err != nil {
			b.log("control: sync normalized platform config failed: %v", err)
		}
		return kvDoc, true, nil
	}
	return dbDoc, dbFound, nil
}

func (b *DBBackend) SavePlatformConfig(doc settings.Document) (settings.Document, error) {
	// Keep KV as the runtime projection for relay/worker watchers, then persist
	// the immutable snapshot in DB with the same revision.
	saved, err := b.kv.SavePlatformConfig(doc)
	if err != nil {
		return doc, err
	}
	if _, err := b.db.SavePlatformSnapshot(saved); err != nil {
		// Revision may already exist if DB was backfilled concurrently; treat a
		// duplicate as already-persisted.
		b.log("control: persist platform snapshot revision %d failed: %v", saved.Revision, err)
		return saved, fmt.Errorf("persist platform config snapshot: %w", err)
	}
	if err := b.db.SyncPlatformConfig(saved); err != nil {
		b.log("control: sync normalized platform config revision %d failed: %v", saved.Revision, err)
		return saved, fmt.Errorf("sync normalized platform config: %w", err)
	}
	return saved, nil
}

// ---- users (DB primary) ----

func (b *DBBackend) ListUsers() ([]state.UserAccount, error) { return b.db.ListUsers() }
func (b *DBBackend) GetUser(username string) (state.UserAccount, bool, error) {
	return b.db.GetUser(username)
}
func (b *DBBackend) PutUser(user state.UserAccount) error { return b.db.PutUser(user) }
func (b *DBBackend) DeleteUser(username string) error     { return b.db.DeleteUser(username) }

// ---- agents (DB primary, mirrored to KV for relay heartbeat auth) ----

func (b *DBBackend) ListAgents() ([]state.AgentRecord, error) { return b.db.ListAgents() }
func (b *DBBackend) GetAgent(workerID string) (state.AgentRecord, bool, error) {
	return b.db.GetAgent(workerID)
}
func (b *DBBackend) PutAgent(rec state.AgentRecord) error {
	if err := b.db.PutAgent(rec); err != nil {
		return err
	}
	if err := b.kv.PutAgent(rec); err != nil {
		return fmt.Errorf("mirror agent %s to KV: %w", rec.WorkerID, err)
	}
	return nil
}
func (b *DBBackend) DeleteAgent(workerID string) error {
	if err := b.db.DeleteAgent(workerID); err != nil {
		return err
	}
	if err := b.kv.DeleteAgent(workerID); err != nil {
		return fmt.Errorf("mirror agent %s delete to KV: %w", workerID, err)
	}
	return nil
}
func (b *DBBackend) GetAgentByTokenHash(tokenHash string) (state.AgentRecord, bool, error) {
	return b.db.GetAgentByTokenHash(tokenHash)
}

// ---- hot runtime state (KV delegation) ----

func (b *DBBackend) AddEvent(ev state.HookEvent) error               { return b.kv.AddEvent(ev) }
func (b *DBBackend) ListEvents(limit int) ([]state.HookEvent, error) { return b.kv.ListEvents(limit) }
func (b *DBBackend) ListWorkers(now time.Time) ([]state.WorkerStatus, error) {
	return b.kv.ListWorkers(now)
}
func (b *DBBackend) DeleteWorker(workerID string) error { return b.kv.DeleteWorker(workerID) }
func (b *DBBackend) ListReplies(limit int) ([]state.ReplyRecord, error) {
	return b.kv.ListReplies(limit)
}
func (b *DBBackend) Resources() (map[string]state.ResourceState, error) { return b.kv.Resources() }
func (b *DBBackend) PendingByKey() (map[string][]state.PendingEvent, error) {
	return b.kv.PendingByKey()
}
func (b *DBBackend) ResetSession(key string) error { return b.kv.ResetSession(key) }
func (b *DBBackend) DeleteProjectState(project string) (int, error) {
	n, err := b.kv.DeleteProjectState(project)
	if derr := b.db.DeleteProjectGuard(project); derr != nil {
		b.log("control: delete project guard state %s failed: %v", project, derr)
		if err == nil {
			err = derr
		}
	}
	return n, err
}
func (b *DBBackend) PutSession(tokenHash string, rec state.SessionRecord) error {
	return b.db.PutSession(tokenHash, rec)
}
func (b *DBBackend) GetSession(tokenHash string) (state.SessionRecord, bool, error) {
	return b.db.GetSession(tokenHash)
}
func (b *DBBackend) DeleteSession(tokenHash string) error { return b.db.DeleteSession(tokenHash) }
func (b *DBBackend) DeleteUserSessions(username string) error {
	return b.db.DeleteUserSessions(username)
}

// DeleteExpiredSessions removes expired console sessions from the DB.
func (b *DBBackend) DeleteExpiredSessions(now time.Time) (int64, error) {
	return b.db.DeleteExpiredSessions(now)
}

// AddAudit appends a control-plane audit record.
func (b *DBBackend) AddAudit(actor, action, resource, detail string) error {
	return b.db.AddAudit(database.AuditRecord{
		Actor: actor, Action: action, Resource: resource, Detail: detail,
	})
}

// QueryConfigRevisions returns sanitized metadata for the newest platform
// configuration snapshots. Secret values stay in the stored snapshot and are
// exposed only as per-project *_set flags.
func (b *DBBackend) QueryConfigRevisions(limit int) ([]ConfigRevisionRow, error) {
	rows, err := b.db.ListPlatformRevisions(limit)
	if err != nil {
		return nil, err
	}
	out := make([]ConfigRevisionRow, 0, len(rows))
	for _, row := range rows {
		var doc settings.Document
		if strings.TrimSpace(row.Document) != "" {
			if err := json.Unmarshal([]byte(row.Document), &doc); err != nil {
				return nil, fmt.Errorf("decode platform config revision %d: %w", row.Revision, err)
			}
		}
		updatedAt := strings.TrimSpace(doc.UpdatedAt)
		if updatedAt == "" {
			fallback := row.UpdatedAt
			if fallback.IsZero() {
				fallback = row.CreatedAt
			}
			if !fallback.IsZero() {
				updatedAt = fallback.UTC().Format(time.RFC3339)
			}
		}
		rev := ConfigRevisionRow{
			Revision:  row.Revision,
			UpdatedAt: updatedAt,
			Projects:  make([]ConfigRevisionProject, 0, len(doc.Projects)),
		}
		for _, p := range doc.Projects {
			rev.Projects = append(rev.Projects, ConfigRevisionProject{
				ID: p.ID, Name: p.Name, Repo: p.Repo, BotUsername: p.BotUsername,
				Agent: p.Agent, Model: p.Model, Paused: p.Paused,
				TokenSet: p.Token != "", BotTokenSet: p.BotToken != "", WebhookSecretSet: p.WebhookSecret != "",
			})
		}
		workerIDs := make([]string, 0, len(doc.Workers))
		for id := range doc.Workers {
			workerIDs = append(workerIDs, id)
		}
		sort.Strings(workerIDs)
		rev.Workers = make([]ConfigRevisionWorker, 0, len(workerIDs))
		for _, id := range workerIDs {
			ws := doc.Workers[id]
			rev.Workers = append(rev.Workers, ConfigRevisionWorker{
				WorkerID: id, Model: ws.Model, Role: ws.Role,
				Projects: append([]string(nil), ws.Projects...),
			})
		}
		out = append(out, rev)
	}
	return out, nil
}

// ---- shared project guardrails (DB) ----

// ProjectGuardsInDatabase marks this backend as able to serve shared project
// guardrail admission from the relational database via worker RPCs.
func (b *DBBackend) ProjectGuardsInDatabase() bool { return true }

func (b *DBBackend) AdmitProjectGuard(project, key, delivery string, policy state.ProjectGuardPolicy, now time.Time, slotTTL time.Duration) (string, bool, string, error) {
	return b.db.AdmitProjectGuard(project, key, delivery, policy, now, slotTTL)
}

func (b *DBBackend) ReleaseProjectGuard(project, slotID string) error {
	return b.db.ReleaseProjectGuard(project, slotID)
}

func (b *DBBackend) RecordProjectGuardSuccess(project string) error {
	return b.db.RecordProjectGuardSuccess(project)
}

func (b *DBBackend) RecordProjectGuardFailure(project string, now time.Time, maxFailures int, cooldown time.Duration) (bool, error) {
	return b.db.RecordProjectGuardFailure(project, now, maxFailures, cooldown)
}

// QueryAudit returns persisted audit rows newest first matching filter.
func (b *DBBackend) QueryAudit(filter AuditQuery, limit int) ([]AuditRow, error) {
	rows, err := b.db.QueryAudit(database.AuditFilter{
		Actor: filter.Actor, Action: filter.Action,
	}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]AuditRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, AuditRow{
			Time: r.CreatedAt.UTC().Format(time.RFC3339), Actor: r.Actor,
			Action: r.Action, Resource: r.Resource, Detail: r.Detail,
		})
	}
	return out, nil
}

// RecordUsage persists a worker-reported per-turn usage record.
func (b *DBBackend) RecordUsage(entry UsageEntry) error {
	return b.db.AddUsage(database.UsageRecord{
		Project: entry.Project, WorkerID: entry.WorkerID, Delivery: entry.Delivery,
		SessionID: entry.SessionID, Model: entry.Model,
		InputTokens: entry.InputTokens, OutputTokens: entry.OutputTokens, DurationMS: entry.DurationMS,
	})
}

// QueryUsage returns persisted usage rows and totals matching filter.
func (b *DBBackend) QueryUsage(filter UsageQuery, limit int) ([]UsageRow, UsageSummary, error) {
	rows, totals, err := b.db.QueryUsage(database.UsageFilter{
		Project: filter.Project, WorkerID: filter.WorkerID,
	}, limit)
	if err != nil {
		return nil, UsageSummary{}, err
	}
	out := make([]UsageRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, UsageRow{
			Time: r.CreatedAt.UTC().Format(time.RFC3339), Project: r.Project,
			WorkerID: r.WorkerID, Delivery: r.Delivery, SessionID: r.SessionID,
			Model: r.Model, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
			DurationMS: r.DurationMS,
		})
	}
	return out, UsageSummary{
		Records: totals.Records, InputTokens: totals.InputTokens,
		OutputTokens: totals.OutputTokens, DurationMS: totals.DurationMS,
	}, nil
}

// DLQBackend delegation.
func (b *DBBackend) ListDLQ(limit int) ([]state.DLQRecord, error) {
	if d, ok := b.kv.(DLQBackend); ok {
		return d.ListDLQ(limit)
	}
	return nil, errors.New("DLQ unsupported by KV backend")
}
func (b *DBBackend) GetDLQ(id string) (state.DLQRecord, bool, error) {
	if d, ok := b.kv.(DLQBackend); ok {
		return d.GetDLQ(id)
	}
	return state.DLQRecord{}, false, errors.New("DLQ unsupported by KV backend")
}
func (b *DBBackend) DeleteDLQ(id string) error {
	if d, ok := b.kv.(DLQBackend); ok {
		return d.DeleteDLQ(id)
	}
	return errors.New("DLQ unsupported by KV backend")
}
