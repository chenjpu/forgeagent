package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

const (
	workerLeaseTTL   = 60 * time.Second
	workerLeaseRenew = 10 * time.Second
	workerLeaseRetry = 2 * time.Second
)

// workerLeaseKV is the subset of state.KVStore used by the single-instance
// lease. Keeping it as an interface lets tests exercise renewal resilience
// without a running NATS server.
type workerLeaseKV interface {
	AcquireWorkerLease(workerID, instanceID, hostname string, ttl time.Duration) error
	RenewWorkerLease(workerID, instanceID string, ttl time.Duration) error
	ReleaseWorkerLease(workerID, instanceID string) error
}

// leaseExpiryMargin returns how early the worker stops acting on a lease that
// it can no longer renew. The margin covers one renewal interval and bounded
// in-flight request latency so this process stops before the server-side TTL
// can expire and another instance can take over.
func leaseExpiryMargin(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return 0
	}
	margin := ttl / 10
	if margin > 5*time.Second {
		margin = 5 * time.Second
	}
	return margin
}

// InstanceLease owns the single-instance lease for a worker id in JetStream KV.
type InstanceLease struct {
	kv         workerLeaseKV
	workerID   string
	instanceID string
	hostname   string
	ttl        time.Duration
	renewEvery time.Duration
	retryEvery time.Duration
	now        func() time.Time
	deadline   time.Time
}

// AcquireInstanceLease claims the single-instance lease for workerID. A second
// process using the same Agent/worker_id (on this host or another host sharing
// the same NATS KV) fails fast with a clear message instead of competing for
// events and overwriting heartbeats.
func AcquireInstanceLease(kv *state.KVStore, workerID string) (*InstanceLease, error) {
	if kv == nil {
		return nil, fmt.Errorf("instance lease requires JetStream KV")
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, fmt.Errorf("generate instance id: %w", err)
	}
	instanceID := hex.EncodeToString(b[:])
	host, _ := os.Hostname()
	now := time.Now
	lease := &InstanceLease{
		kv:         kv,
		workerID:   workerID,
		instanceID: instanceID,
		hostname:   host,
		ttl:        workerLeaseTTL,
		renewEvery: workerLeaseRenew,
		retryEvery: workerLeaseRetry,
		now:        now,
		deadline:   now().Add(workerLeaseTTL),
	}
	if err := kv.AcquireWorkerLease(workerID, instanceID, host, lease.ttl); err != nil {
		return nil, err
	}
	return lease, nil
}

// InstanceID returns the random per-process instance identifier used to fence
// single-instance and project-level leases.
func (l *InstanceLease) InstanceID() string {
	if l == nil {
		return ""
	}
	return l.instanceID
}

// RunRenew keeps renewing the lease until ctx is canceled or the lease is
// lost. Transient NATS/network errors are retried until the local lease
// deadline approaches; an explicit owner loss (including key deletion) or
// expiry pauses consumption immediately to avoid split-brain processing. On
// loss it calls cancel so the supervisor stops consuming events while the
// process keeps waiting to reacquire the lease.
func (l *InstanceLease) RunRenew(ctx context.Context, cancel context.CancelFunc, logf func(string, ...any)) {
	if l == nil || l.kv == nil || cancel == nil {
		return
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	renewEvery := l.renewEvery
	if renewEvery <= 0 {
		renewEvery = workerLeaseRenew
	}
	retryEvery := l.retryEvery
	if retryEvery <= 0 {
		retryEvery = workerLeaseRetry
	}
	now := l.now
	if now == nil {
		now = time.Now
	}
	ttl := l.ttl
	if ttl <= 0 {
		ttl = workerLeaseTTL
	}
	deadline := l.deadline
	if deadline.IsZero() {
		deadline = now().Add(ttl)
	}
	margin := leaseExpiryMargin(ttl)
	wait := renewEvery
	failing := false

	stop := func(format string, args ...any) {
		logf(format, args...)
		cancel()
	}

	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		err := l.kv.RenewWorkerLease(l.workerID, l.instanceID, ttl)
		if err == nil {
			deadline = now().Add(ttl)
			if failing {
				logf("worker: single-instance lease renewed worker_id=%s after transient failures", l.workerID)
			}
			failing = false
			wait = renewEvery
			continue
		}
		if errors.Is(err, state.ErrWorkerLeaseLost) {
			stop("worker: single-instance lease lost for worker_id=%s: %v; pausing consumption", l.workerID, err)
			return
		}

		remaining := deadline.Sub(now())
		if remaining <= margin {
			stop("worker: single-instance lease expired for worker_id=%s after failed renewals (last error: %v); pausing consumption", l.workerID, err)
			return
		}
		if !failing {
			logf("worker: single-instance lease renew failed for worker_id=%s: %v; retrying until lease deadline", l.workerID, err)
		}
		failing = true
		wait = retryEvery
		if maxWait := remaining - margin; maxWait < wait {
			wait = maxWait
		}
		if wait <= 0 {
			stop("worker: single-instance lease expired for worker_id=%s after failed renewals (last error: %v); pausing consumption", l.workerID, err)
			return
		}
	}
}

// Reacquire claims the worker lease again using this process's existing
// instance id. Reusing the instance id lets a paused process resume
// immediately when NATS recovers before the server-side lease expires, while
// an instance that already took over still blocks it with ErrWorkerLeaseHeld.
func (l *InstanceLease) Reacquire() error {
	if l == nil || l.kv == nil {
		return fmt.Errorf("instance lease is not initialized")
	}
	ttl := l.ttl
	if ttl <= 0 {
		ttl = workerLeaseTTL
	}
	if err := l.kv.AcquireWorkerLease(l.workerID, l.instanceID, l.hostname, ttl); err != nil {
		return err
	}
	now := l.now
	if now == nil {
		now = time.Now
	}
	l.deadline = now().Add(ttl)
	return nil
}

// WaitAcquire retries reclaiming the lease until it succeeds or ctx is
// canceled. Transient NATS errors and another live instance holding the same
// worker_id are both retried without exiting the process or consuming events.
func (l *InstanceLease) WaitAcquire(ctx context.Context, logf func(string, ...any)) error {
	if l == nil || l.kv == nil {
		return fmt.Errorf("instance lease is not initialized")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	interval := l.retryEvery
	if interval <= 0 {
		interval = workerLeaseRetry
	}
	now := l.now
	if now == nil {
		now = time.Now
	}
	var lastLogKey string
	var lastLogAt time.Time
	logLimited := func(key, format string, args ...any) {
		nowAt := now()
		if key == lastLogKey && nowAt.Sub(lastLogAt) < time.Minute {
			return
		}
		lastLogKey, lastLogAt = key, nowAt
		logf(format, args...)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := l.Reacquire()
		if err == nil {
			logf("worker: single-instance lease reacquired worker_id=%s instance_id=%s", l.workerID, l.instanceID)
			return nil
		}
		if errors.Is(err, state.ErrWorkerLeaseHeld) {
			logLimited("held", "worker: single-instance lease held by another instance worker_id=%s: %v; waiting to reacquire", l.workerID, err)
		} else {
			logLimited("error:"+err.Error(), "worker: single-instance lease reacquire failed worker_id=%s: %v; retrying", l.workerID, err)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Release removes the lease on graceful shutdown (no-op if already expired or
// owned by another instance).
func (l *InstanceLease) Release() {
	if l == nil || l.kv == nil {
		return
	}
	if err := l.kv.ReleaseWorkerLease(l.workerID, l.instanceID); err != nil && !errors.Is(err, state.ErrWorkerLeaseLost) {
		// Best-effort cleanup on shutdown.
	}
}
