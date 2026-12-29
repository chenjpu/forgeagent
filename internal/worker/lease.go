package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

const (
	workerLeaseTTL   = 30 * time.Second
	workerLeaseRenew = 10 * time.Second
)

// InstanceLease owns the single-instance lease for a worker id in JetStream KV.
type InstanceLease struct {
	kv         *state.KVStore
	workerID   string
	instanceID string
	hostname   string
	ttl        time.Duration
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
	lease := &InstanceLease{kv: kv, workerID: workerID, instanceID: instanceID, hostname: host, ttl: workerLeaseTTL}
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
// lost. On loss it calls cancel so the supervisor stops consuming events.
func (l *InstanceLease) RunRenew(ctx context.Context, cancel context.CancelFunc, logf func(string, ...any)) {
	t := time.NewTicker(workerLeaseRenew)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := l.kv.RenewWorkerLease(l.workerID, l.instanceID, l.ttl); err != nil {
				logf("worker: single-instance lease lost for worker_id=%s: %v; stopping", l.workerID, err)
				cancel()
				return
			}
		}
	}
}

// Release removes the lease on graceful shutdown (no-op if already expired or
// owned by another instance).
func (l *InstanceLease) Release() {
	if l == nil || l.kv == nil {
		return
	}
	if err := l.kv.ReleaseWorkerLease(l.workerID, l.instanceID); err != nil && err != state.ErrWorkerLeaseLost {
		// Best-effort cleanup on shutdown.
	}
}
