package state

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

var (
	// ErrWorkerLeaseHeld means another live worker instance owns the worker id.
	ErrWorkerLeaseHeld = errors.New("worker lease held by another instance")
	// ErrWorkerLeaseLost means the current instance no longer owns the lease.
	ErrWorkerLeaseLost = errors.New("worker lease lost")
)

type WorkerLeaseHeldError struct {
	WorkerID   string
	Hostname   string
	InstanceID string
	ExpiresAt  time.Time
}

func (e *WorkerLeaseHeldError) Error() string {
	host := e.Hostname
	if host == "" {
		host = "unknown-host"
	}
	return fmt.Sprintf("worker %q is already running on %s (instance %s, lease expires %s)", e.WorkerID, host, e.InstanceID, e.ExpiresAt.UTC().Format(time.RFC3339))
}

func (e *WorkerLeaseHeldError) Unwrap() error { return ErrWorkerLeaseHeld }

type WorkerLeaseRecord struct {
	WorkerID   string `json:"worker_id"`
	InstanceID string `json:"instance_id"`
	Hostname   string `json:"hostname,omitempty"`
	ExpiresAt  int64  `json:"expires_at_ms"`
}

func workerLeaseKey(workerID string) string {
	return "lease." + base64.RawURLEncoding.EncodeToString([]byte(workerID))
}

// AcquireWorkerLease atomically claims the single-instance lease for workerID.
// The lease is stored in the config bucket under a "lease." key; config bucket
// watchers only watch the "platform" key, so this does not affect config hot
// reload. Expired leases can be taken over; a live lease returns
// *WorkerLeaseHeldError.
func (s *KVStore) AcquireWorkerLease(workerID, instanceID, hostname string, ttl time.Duration) error {
	workerID = strings.TrimSpace(workerID)
	instanceID = strings.TrimSpace(instanceID)
	if workerID == "" || instanceID == "" {
		return errors.New("worker lease requires worker_id and instance_id")
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if strings.TrimSpace(hostname) == "" {
		hostname, _ = os.Hostname()
	}
	key := workerLeaseKey(workerID)
	for attempt := 0; attempt < 16; attempt++ {
		now := s.now()
		rec := WorkerLeaseRecord{
			WorkerID: workerID, InstanceID: instanceID, Hostname: hostname,
			ExpiresAt: now.Add(ttl).UnixMilli(),
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		entry, err := s.config.Get(key)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, nats.ErrKeyDeleted):
			if _, err := s.config.Create(key, data); err == nil {
				return nil
			} else if isCASConflict(err) {
				continue
			} else {
				return fmt.Errorf("create worker lease %s: %w", workerID, err)
			}
		case err != nil:
			return fmt.Errorf("get worker lease %s: %w", workerID, err)
		}
		var existing WorkerLeaseRecord
		if err := json.Unmarshal(entry.Value(), &existing); err == nil &&
			existing.InstanceID != "" && existing.InstanceID != instanceID &&
			existing.ExpiresAt > now.UnixMilli() {
			return &WorkerLeaseHeldError{
				WorkerID: workerID, InstanceID: existing.InstanceID, Hostname: existing.Hostname,
				ExpiresAt: time.UnixMilli(existing.ExpiresAt),
			}
		}
		if _, err := s.config.Update(key, data, entry.Revision()); err == nil {
			return nil
		} else if isCASConflict(err) {
			continue
		} else {
			return fmt.Errorf("update worker lease %s: %w", workerID, err)
		}
	}
	return fmt.Errorf("worker lease %s: too much contention", workerID)
}

// RenewWorkerLease extends the lease only while instanceID still owns it.
func (s *KVStore) RenewWorkerLease(workerID, instanceID string, ttl time.Duration) error {
	workerID = strings.TrimSpace(workerID)
	instanceID = strings.TrimSpace(instanceID)
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	key := workerLeaseKey(workerID)
	for attempt := 0; attempt < 16; attempt++ {
		entry, err := s.config.Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			return ErrWorkerLeaseLost
		}
		if err != nil {
			return fmt.Errorf("get worker lease %s: %w", workerID, err)
		}
		var rec WorkerLeaseRecord
		if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return fmt.Errorf("decode worker lease %s: %w", workerID, err)
		}
		if rec.InstanceID != instanceID {
			return ErrWorkerLeaseLost
		}
		rec.ExpiresAt = s.now().Add(ttl).UnixMilli()
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := s.config.Update(key, data, entry.Revision()); err == nil {
			return nil
		} else if isCASConflict(err) {
			continue
		} else {
			return fmt.Errorf("renew worker lease %s: %w", workerID, err)
		}
	}
	return fmt.Errorf("worker lease %s: too much contention", workerID)
}

// ReleaseWorkerLease removes the lease only when instanceID still owns it.
func (s *KVStore) ReleaseWorkerLease(workerID, instanceID string) error {
	workerID = strings.TrimSpace(workerID)
	instanceID = strings.TrimSpace(instanceID)
	key := workerLeaseKey(workerID)
	entry, err := s.config.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get worker lease %s: %w", workerID, err)
	}
	var rec WorkerLeaseRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return nil
	}
	if rec.InstanceID != instanceID {
		return ErrWorkerLeaseLost
	}
	if err := s.config.Purge(key); err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("release worker lease %s: %w", workerID, err)
	}
	return nil
}
