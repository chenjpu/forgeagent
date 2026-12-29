package state

import (
	"errors"
	"testing"
	"time"
)

func TestKVProjectLeaseLifecycle(t *testing.T) {
	nc, prefix := startTestNATS(t)
	kv, err := OpenKV(nc, KVOptions{Prefix: prefix})
	if err != nil {
		t.Fatalf("OpenKV: %v", err)
	}
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	kv.now = func() time.Time { return t0 }

	rec, err := kv.AcquireProjectLease("demo", "worker-1", "inst-a", "host-a", 30*time.Second)
	if err != nil {
		t.Fatalf("AcquireProjectLease: %v", err)
	}
	if rec.ProjectID != "demo" || rec.WorkerID != "worker-1" || rec.InstanceID != "inst-a" || rec.Epoch != 1 ||
		rec.ExpiresAt != t0.Add(30*time.Second).UnixMilli() {
		t.Fatalf("acquired project lease = %+v", rec)
	}

	// Another worker/instance cannot acquire a live lease.
	_, err = kv.AcquireProjectLease("demo", "worker-2", "inst-b", "host-b", 30*time.Second)
	var held *ProjectLeaseHeldError
	if !errors.Is(err, ErrProjectLeaseHeld) || !errors.As(err, &held) {
		t.Fatalf("second acquire = %v, want ProjectLeaseHeldError", err)
	}
	if held.WorkerID != "worker-1" || held.InstanceID != "inst-a" || held.Epoch != 1 {
		t.Fatalf("held details = %+v", held)
	}

	// Different projects lease independently.
	if _, err := kv.AcquireProjectLease("other", "worker-2", "inst-b", "host-b", 30*time.Second); err != nil {
		t.Fatalf("other project acquire: %v", err)
	}

	// Renew extends only for the current owner.
	if _, err := kv.RenewProjectLease("demo", "worker-2", "inst-b", 30*time.Second); !errors.Is(err, ErrProjectLeaseLost) {
		t.Fatalf("wrong-owner renew = %v, want ErrProjectLeaseLost", err)
	}
	renewed, err := kv.RenewProjectLease("demo", "worker-1", "inst-a", 30*time.Second)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.Epoch != 1 || renewed.ExpiresAt != t0.Add(30*time.Second).UnixMilli() {
		t.Fatalf("renewed lease = %+v", renewed)
	}

	// After expiry another instance takes over with an incremented epoch.
	kv.now = func() time.Time { return t0.Add(31 * time.Second) }
	taken, err := kv.AcquireProjectLease("demo", "worker-2", "inst-b", "host-b", 30*time.Second)
	if err != nil {
		t.Fatalf("takeover expired lease: %v", err)
	}
	if taken.WorkerID != "worker-2" || taken.InstanceID != "inst-b" || taken.Epoch != 2 {
		t.Fatalf("takeover lease = %+v", taken)
	}
	// The old owner must not renew or release the new owner's lease.
	if _, err := kv.RenewProjectLease("demo", "worker-1", "inst-a", 30*time.Second); !errors.Is(err, ErrProjectLeaseLost) {
		t.Fatalf("old owner renew = %v, want ErrProjectLeaseLost", err)
	}
	if err := kv.ReleaseProjectLease("demo", "worker-1", "inst-a"); !errors.Is(err, ErrProjectLeaseLost) {
		t.Fatalf("old owner release = %v, want ErrProjectLeaseLost", err)
	}

	leases, err := kv.ListProjectLeases()
	if err != nil {
		t.Fatalf("ListProjectLeases: %v", err)
	}
	if len(leases) != 2 || leases[0].ProjectID != "demo" || leases[0].WorkerID != "worker-2" ||
		leases[1].ProjectID != "other" {
		t.Fatalf("project leases = %+v", leases)
	}
	got, found, err := kv.GetProjectLease("demo")
	if err != nil || !found || got.WorkerID != "worker-2" || got.Epoch != 2 {
		t.Fatalf("GetProjectLease = %+v found=%v err=%v", got, found, err)
	}

	// Releasing the owner removes the lease and allows a fresh acquisition.
	if err := kv.ReleaseProjectLease("demo", "worker-2", "inst-b"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, found, err := kv.GetProjectLease("demo"); err != nil || found {
		t.Fatalf("lease after release found=%v err=%v", found, err)
	}
	fresh, err := kv.AcquireProjectLease("demo", "worker-1", "inst-c", "host-c", 30*time.Second)
	if err != nil || fresh.Epoch != 1 {
		t.Fatalf("fresh acquire = %+v err=%v", fresh, err)
	}
}
