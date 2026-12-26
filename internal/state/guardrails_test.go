package state

import (
	"testing"
	"time"
)

func TestKVProjectGuardSharedAdmissionAndSlots(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	kv.now = func() time.Time { return t0 }
	policy := ProjectGuardPolicy{
		MaxConcurrent: 1, MinTriggerInterval: 30 * time.Second,
		MaxPerMinute: 2, MaxPerDay: 10, MaxFailures: 2, Cooldown: time.Minute,
	}

	slot1, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/1", "d-1", policy, t0, time.Minute)
	if err != nil || !allowed || slot1 == "" {
		t.Fatalf("first admit slot=%q allowed=%v reason=%q err=%v", slot1, allowed, reason, err)
	}
	// Retry of same delivery can proceed, but project concurrency is full.
	if _, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/1", "d-1", policy, t0.Add(time.Second), time.Minute); err != nil || allowed || reason != "project_concurrency" {
		t.Fatalf("retry while slot held allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if err := kv.ReleaseProjectGuard("demo", slot1); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Same resource inside debounce window is denied even though slot is free.
	if _, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/1", "d-2", policy, t0.Add(2*time.Second), time.Minute); err != nil || allowed || reason != "resource_interval" {
		t.Fatalf("debounce allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	// Another resource consumes the second per-minute slot.
	slot2, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/2", "d-3", policy, t0.Add(31*time.Second), time.Minute)
	if err != nil || !allowed {
		t.Fatalf("second resource slot=%q allowed=%v reason=%q err=%v", slot2, allowed, reason, err)
	}
	if err := kv.ReleaseProjectGuard("demo", slot2); err != nil {
		t.Fatal(err)
	}
	// Third trigger in same minute denied by shared project budget.
	if _, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/3", "d-4", policy, t0.Add(32*time.Second), time.Minute); err != nil || allowed || reason != "minute_limit" {
		t.Fatalf("minute limit allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	// Circuit breaker trips after 2 failures.
	if tripped, err := kv.RecordProjectGuardFailure("demo", t0.Add(33*time.Second), 2, time.Minute); err != nil || tripped {
		t.Fatalf("first failure tripped=%v err=%v", tripped, err)
	}
	if tripped, err := kv.RecordProjectGuardFailure("demo", t0.Add(34*time.Second), 2, time.Minute); err != nil || !tripped {
		t.Fatalf("second failure tripped=%v err=%v", tripped, err)
	}
	if _, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/9", "d-5", policy, t0.Add(90*time.Second), time.Minute); err != nil || allowed || reason != "circuit_open" {
		t.Fatalf("circuit open allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	// After cooldown another project is unaffected and demo recovers.
	if _, allowed, reason, err := kv.AdmitProjectGuard("other", "gitea/other/issue/1", "d-6", policy, t0.Add(90*time.Second), time.Minute); err != nil || !allowed {
		t.Fatalf("other project slot=%v reason=%q err=%v", allowed, reason, err)
	}
	if _, allowed, reason, err := kv.AdmitProjectGuard("demo", "gitea/demo/issue/9", "d-7", policy, t0.Add(2*time.Minute+5*time.Second), time.Minute); err != nil || !allowed {
		t.Fatalf("after cooldown allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if err := kv.RecordProjectGuardSuccess("demo"); err != nil {
		t.Fatal(err)
	}
}
