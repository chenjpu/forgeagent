package control

import (
	"errors"
	"fmt"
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
	return b.kv.DeleteProjectState(project)
}
func (b *DBBackend) PutSession(tokenHash string, rec state.SessionRecord) error {
	return b.kv.PutSession(tokenHash, rec)
}
func (b *DBBackend) GetSession(tokenHash string) (state.SessionRecord, bool, error) {
	return b.kv.GetSession(tokenHash)
}
func (b *DBBackend) DeleteSession(tokenHash string) error { return b.kv.DeleteSession(tokenHash) }
func (b *DBBackend) DeleteUserSessions(username string) error {
	return b.kv.DeleteUserSessions(username)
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
