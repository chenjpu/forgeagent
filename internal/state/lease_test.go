package state

import (
	"errors"
	"testing"
	"time"
)

func TestKVWorkerLeaseLifecycle(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	kv.now = func() time.Time { return t0 }
	if err := kv.AcquireWorkerLease("worker-1", "inst-a", "host-a", 30*time.Second); err != nil {
		t.Fatalf("AcquireWorkerLease: %v", err)
	}
	err = kv.AcquireWorkerLease("worker-1", "inst-b", "host-b", 30*time.Second)
	var held *WorkerLeaseHeldError
	if !errors.Is(err, ErrWorkerLeaseHeld) || !errors.As(err, &held) {
		t.Fatalf("second acquire = %v, want WorkerLeaseHeldError", err)
	}
	if held.Hostname != "host-a" || held.InstanceID != "inst-a" {
		t.Fatalf("held details = %+v", held)
	}
	if err := kv.AcquireWorkerLease("worker-2", "inst-c", "host-c", 30*time.Second); err != nil {
		t.Fatalf("other worker acquire: %v", err)
	}

	// Renew extends only for the current owner.
	if err := kv.RenewWorkerLease("worker-1", "inst-b", 30*time.Second); !errors.Is(err, ErrWorkerLeaseLost) {
		t.Fatalf("wrong-instance renew = %v, want ErrWorkerLeaseLost", err)
	}
	if err := kv.RenewWorkerLease("worker-1", "inst-a", 30*time.Second); err != nil {
		t.Fatalf("renew: %v", err)
	}
	// After expiry another instance can take over.
	kv.now = func() time.Time { return t0.Add(31 * time.Second) }
	if err := kv.AcquireWorkerLease("worker-1", "inst-b", "host-b", 30*time.Second); err != nil {
		t.Fatalf("takeover expired lease: %v", err)
	}
	// The old owner must not release the new owner's lease.
	if err := kv.ReleaseWorkerLease("worker-1", "inst-a"); !errors.Is(err, ErrWorkerLeaseLost) {
		t.Fatalf("old owner release = %v, want ErrWorkerLeaseLost", err)
	}
	if err := kv.RenewWorkerLease("worker-1", "inst-b", 30*time.Second); err != nil {
		t.Fatalf("new owner renew after old release: %v", err)
	}
	if err := kv.ReleaseWorkerLease("worker-1", "inst-b"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := kv.RenewWorkerLease("worker-1", "inst-b", 30*time.Second); !errors.Is(err, ErrWorkerLeaseLost) {
		t.Fatalf("renew after release = %v, want ErrWorkerLeaseLost", err)
	}
	if err := kv.AcquireWorkerLease("worker-1", "inst-d", "host-d", 30*time.Second); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
}
