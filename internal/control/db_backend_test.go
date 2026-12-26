package control

import (
	"context"
	"path/filepath"
	"testing"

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

	// Platform save updates KV projection and appends DB snapshot.
	doc := kv.doc
	doc.Projects[0].Name = "Renamed"
	saved, err := backend.SavePlatformConfig(doc)
	if err != nil || saved.Revision != 4 {
		t.Fatalf("SavePlatformConfig = %+v err=%v", saved, err)
	}
	if got, _, _ := kv.LoadPlatformConfig(); got.Projects[0].Name != "Renamed" || got.Revision != 4 {
		t.Fatalf("KV projection = %+v", got)
	}
	if latest, found, err := dbStore.LatestPlatformConfig(); err != nil || !found || latest.Revision != 4 || latest.Projects[0].Name != "Renamed" {
		t.Fatalf("DB latest = %+v found=%v err=%v", latest, found, err)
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
