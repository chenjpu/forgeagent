package worker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

type fakeWorkerLeaseKV struct {
	mu           sync.Mutex
	renewCalls   atomic.Int32
	releaseCalls atomic.Int32
	renewFunc    func(workerID, instanceID string, ttl time.Duration) error
}

func (f *fakeWorkerLeaseKV) RenewWorkerLease(workerID, instanceID string, ttl time.Duration) error {
	f.renewCalls.Add(1)
	f.mu.Lock()
	fn := f.renewFunc
	f.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(workerID, instanceID, ttl)
}

func (f *fakeWorkerLeaseKV) ReleaseWorkerLease(workerID, instanceID string) error {
	f.releaseCalls.Add(1)
	return nil
}

func startInstanceLeaseRenew(t *testing.T, store workerLeaseKV, ttl, renewEvery, retryEvery time.Duration) (context.Context, context.CancelFunc, *logBuffer, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	lease := &InstanceLease{
		kv:         store,
		workerID:   "worker-1",
		instanceID: "inst-1",
		ttl:        ttl,
		renewEvery: renewEvery,
		retryEvery: retryEvery,
		now:        time.Now,
		deadline:   time.Now().Add(ttl),
	}
	logs := &logBuffer{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		lease.RunRenew(ctx, cancel, logs.logf)
	}()
	return ctx, cancel, logs, done
}

func TestInstanceLeaseRenewRetriesTransientErrors(t *testing.T) {
	var transient atomic.Int32
	store := &fakeWorkerLeaseKV{
		renewFunc: func(string, string, time.Duration) error {
			if transient.Add(1) <= 2 {
				return errors.New("get worker lease worker-1: nats: timeout")
			}
			return nil
		},
	}
	ctx, cancel, logs, done := startInstanceLeaseRenew(t, store, 500*time.Millisecond, 20*time.Millisecond, 5*time.Millisecond)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("lease renew loop did not stop")
		}
	}()

	waitWorker(t, time.Second, "successful renew after retries", func() bool {
		return strings.Contains(logs.String(), "single-instance lease renewed worker_id=worker-1 after transient failures")
	})
	if err := ctx.Err(); err != nil {
		t.Fatalf("transient renew failures must not stop the worker: %v", err)
	}
	if calls := store.renewCalls.Load(); calls < 3 {
		t.Fatalf("renew calls = %d, want at least 3", calls)
	}
	if !strings.Contains(logs.String(), "single-instance lease renew failed for worker_id=worker-1") ||
		!strings.Contains(logs.String(), "retrying until lease deadline") {
		t.Fatalf("missing retry log: %s", logs.String())
	}
}

func TestInstanceLeaseRenewStopsOnOwnershipLoss(t *testing.T) {
	store := &fakeWorkerLeaseKV{
		renewFunc: func(string, string, time.Duration) error {
			return state.ErrWorkerLeaseLost
		},
	}
	ctx, cancel, logs, done := startInstanceLeaseRenew(t, store, 500*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond)
	defer cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("lease renew loop did not stop on ownership loss")
	}
	if err := ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("context error = %v, want canceled", err)
	}
	if calls := store.renewCalls.Load(); calls != 1 {
		t.Fatalf("renew calls = %d, want immediate stop after 1 call", calls)
	}
	if !strings.Contains(logs.String(), "single-instance lease lost for worker_id=worker-1") {
		t.Fatalf("missing loss log: %s", logs.String())
	}
}

func TestInstanceLeaseRenewStopsPersistentTransientFailureAtExpiry(t *testing.T) {
	store := &fakeWorkerLeaseKV{
		renewFunc: func(string, string, time.Duration) error {
			return errors.New("get worker lease worker-1: context deadline exceeded")
		},
	}
	start := time.Now()
	ctx, cancel, logs, done := startInstanceLeaseRenew(t, store, 200*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond)
	defer cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lease renew loop did not stop at lease expiry")
	}
	elapsed := time.Since(start)
	if elapsed < 100*time.Millisecond {
		t.Fatalf("worker stopped after %s, expected retries until lease expiry margin", elapsed)
	}
	if err := ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("context error = %v, want canceled", err)
	}
	if calls := store.renewCalls.Load(); calls < 2 {
		t.Fatalf("renew calls = %d, want retries before expiry", calls)
	}
	if !strings.Contains(logs.String(), "single-instance lease expired for worker_id=worker-1") {
		t.Fatalf("missing expiry log: %s", logs.String())
	}
}
