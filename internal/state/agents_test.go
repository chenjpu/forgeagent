package state

import (
	"testing"
	"time"
)

func TestKVAgentRegistryLifecycle(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	if _, ok, err := kv.GetAgent("worker-a"); err != nil || ok {
		t.Fatalf("missing agent = ok:%v err:%v", ok, err)
	}
	hash1 := "hash-one"
	rec := AgentRecord{
		WorkerID: "worker-a", Name: "A", TokenHash: hash1,
		CreatedAt: "2026-12-26T00:00:00Z", UpdatedAt: "2026-12-26T00:00:00Z", CreatedBy: "owner",
	}
	if err := kv.PutAgent(rec); err != nil {
		t.Fatalf("PutAgent: %v", err)
	}
	got, ok, err := kv.GetAgent("worker-a")
	if err != nil || !ok || got.TokenHash != hash1 || got.Name != "A" || got.Disabled {
		t.Fatalf("GetAgent = %+v ok=%v err=%v", got, ok, err)
	}
	byHash, ok, err := kv.GetAgentByTokenHash(hash1)
	if err != nil || !ok || byHash.WorkerID != "worker-a" {
		t.Fatalf("GetAgentByTokenHash = %+v ok=%v err=%v", byHash, ok, err)
	}
	if _, ok, err := kv.GetAgentByTokenHash("unknown"); err != nil || ok {
		t.Fatalf("unknown hash = ok:%v err:%v", ok, err)
	}

	// Disabled records stay visible by hash so callers can return 403.
	rec.Disabled = true
	rec.WorkerID = "worker-b/with:specials"
	rec.TokenHash = "hash-b"
	if err := kv.PutAgent(rec); err != nil {
		t.Fatalf("PutAgent specials: %v", err)
	}
	byHash, ok, err = kv.GetAgentByTokenHash("hash-b")
	if err != nil || !ok || !byHash.Disabled || byHash.WorkerID != rec.WorkerID {
		t.Fatalf("disabled lookup = %+v ok=%v err=%v", byHash, ok, err)
	}
	list, err := kv.ListAgents()
	if err != nil || len(list) != 2 || list[0].WorkerID != "worker-a" || list[1].WorkerID != rec.WorkerID {
		t.Fatalf("ListAgents = %+v err=%v", list, err)
	}

	// Rotation replaces the hash: the old token stops resolving immediately.
	rec.WorkerID = "worker-a"
	rec.Disabled = false
	rec.TokenHash = "hash-two"
	if err := kv.PutAgent(rec); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if _, ok, _ := kv.GetAgentByTokenHash(hash1); ok {
		t.Fatal("old token hash should no longer resolve")
	}
	if got, ok, _ := kv.GetAgentByTokenHash("hash-two"); !ok || got.WorkerID != "worker-a" {
		t.Fatalf("new hash lookup = %+v ok=%v", got, ok)
	}

	// Deletion removes the identity and its token hash.
	if err := kv.DeleteAgent("worker-a"); err != nil {
		t.Fatalf("DeleteAgent: %v", err)
	}
	if _, ok, _ := kv.GetAgentByTokenHash("hash-two"); ok {
		t.Fatal("deleted agent token hash should not resolve")
	}
	if err := kv.DeleteAgent("worker-a"); err != nil {
		t.Fatalf("DeleteAgent idempotent: %v", err)
	}
}

func TestKVAgentBucketHasNoTTL(t *testing.T) {
	nc, prefix := startTestNATS(t)
	if _, err := OpenKV(nc, KVOptions{Prefix: prefix, SessionTTL: time.Hour}); err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	st, err := js.KeyValue(prefix + "_agents")
	if err != nil {
		t.Fatalf("agents bucket missing: %v", err)
	}
	status, err := st.Status()
	if err != nil {
		t.Fatal(err)
	}
	if got := status.TTL(); got != 0 {
		t.Fatalf("agents bucket TTL = %s, want 0", got)
	}
}
