package state

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

var (
	// ErrProjectLeaseHeld means another live worker owns the project.
	ErrProjectLeaseHeld = errors.New("project lease held by another worker")
	// ErrProjectLeaseLost means the current worker/instance no longer owns
	// the project lease.
	ErrProjectLeaseLost = errors.New("project lease lost")
)

// ProjectLeaseHeldError describes the current live owner of a project lease.
type ProjectLeaseHeldError struct {
	ProjectID  string
	WorkerID   string
	InstanceID string
	Hostname   string
	Epoch      uint64
	ExpiresAt  time.Time
}

func (e *ProjectLeaseHeldError) Error() string {
	host := e.Hostname
	if host == "" {
		host = "unknown-host"
	}
	return fmt.Sprintf("project %q is leased by worker %s (%s, instance %s, epoch %d, expires %s)",
		e.ProjectID, e.WorkerID, host, e.InstanceID, e.Epoch,
		e.ExpiresAt.UTC().Format(time.RFC3339))
}

func (e *ProjectLeaseHeldError) Unwrap() error { return ErrProjectLeaseHeld }

// ProjectLeaseRecord is the project-level active-worker ownership stored in
// the shared config bucket. Only the active owner subscribes/pulls events and
// reconciles that project; other assigned workers remain standby.
type ProjectLeaseRecord struct {
	ProjectID  string `json:"project_id"`
	WorkerID   string `json:"worker_id"`
	InstanceID string `json:"instance_id"`
	Hostname   string `json:"hostname,omitempty"`
	Epoch      uint64 `json:"epoch"`
	ExpiresAt  int64  `json:"expires_at_ms"`
}

// ProjectLeaseStore is implemented by KVStore. Other Store implementations
// (file fallback and lightweight test fakes) may omit it, in which case the
// worker keeps the legacy single-worker behavior.
type ProjectLeaseStore interface {
	AcquireProjectLease(projectID, workerID, instanceID, hostname string, ttl time.Duration) (ProjectLeaseRecord, error)
	RenewProjectLease(projectID, workerID, instanceID string, ttl time.Duration) (ProjectLeaseRecord, error)
	ReleaseProjectLease(projectID, workerID, instanceID string) error
	GetProjectLease(projectID string) (ProjectLeaseRecord, bool, error)
}

const projectLeaseKeyPrefix = "project_lease."

func projectLeaseKey(projectID string) string {
	return projectLeaseKeyPrefix + base64.RawURLEncoding.EncodeToString([]byte(projectID))
}

// AcquireProjectLease atomically claims or renews the active-worker lease for
// projectID. A live lease held by another worker/instance returns
// *ProjectLeaseHeldError; an expired lease can be taken over with a new epoch.
func (s *KVStore) AcquireProjectLease(projectID, workerID, instanceID, hostname string, ttl time.Duration) (ProjectLeaseRecord, error) {
	projectID = strings.TrimSpace(projectID)
	workerID = strings.TrimSpace(workerID)
	instanceID = strings.TrimSpace(instanceID)
	if projectID == "" || workerID == "" || instanceID == "" {
		return ProjectLeaseRecord{}, errors.New("project lease requires project_id, worker_id and instance_id")
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if strings.TrimSpace(hostname) == "" {
		hostname, _ = os.Hostname()
	}
	key := projectLeaseKey(projectID)
	for attempt := 0; attempt < 16; attempt++ {
		now := s.now()
		nowMs := now.UnixMilli()
		entry, err := s.config.Get(key)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, nats.ErrKeyDeleted):
			rec := ProjectLeaseRecord{
				ProjectID: projectID, WorkerID: workerID, InstanceID: instanceID,
				Hostname: hostname, Epoch: 1, ExpiresAt: now.Add(ttl).UnixMilli(),
			}
			data, merr := json.Marshal(rec)
			if merr != nil {
				return ProjectLeaseRecord{}, merr
			}
			if _, err := s.config.Create(key, data); err == nil {
				return rec, nil
			} else if isCASConflict(err) {
				continue
			} else {
				return ProjectLeaseRecord{}, fmt.Errorf("create project lease %s: %w", projectID, err)
			}
		case err != nil:
			return ProjectLeaseRecord{}, fmt.Errorf("get project lease %s: %w", projectID, err)
		}
		var existing ProjectLeaseRecord
		if err := json.Unmarshal(entry.Value(), &existing); err != nil {
			// Treat a corrupt/stale record as expired and overwrite it.
			existing = ProjectLeaseRecord{ProjectID: projectID}
		}
		if existing.ExpiresAt > nowMs && (existing.WorkerID != workerID || existing.InstanceID != instanceID) {
			return ProjectLeaseRecord{}, &ProjectLeaseHeldError{
				ProjectID: projectID, WorkerID: existing.WorkerID, InstanceID: existing.InstanceID,
				Hostname: existing.Hostname, Epoch: existing.Epoch, ExpiresAt: time.UnixMilli(existing.ExpiresAt),
			}
		}
		epoch := existing.Epoch
		if existing.WorkerID != workerID || existing.InstanceID != instanceID || existing.ExpiresAt <= nowMs {
			epoch++
		}
		if epoch == 0 {
			epoch = 1
		}
		rec := ProjectLeaseRecord{
			ProjectID: projectID, WorkerID: workerID, InstanceID: instanceID,
			Hostname: hostname, Epoch: epoch, ExpiresAt: now.Add(ttl).UnixMilli(),
		}
		data, merr := json.Marshal(rec)
		if merr != nil {
			return ProjectLeaseRecord{}, merr
		}
		if _, err := s.config.Update(key, data, entry.Revision()); err == nil {
			return rec, nil
		} else if isCASConflict(err) {
			continue
		} else {
			return ProjectLeaseRecord{}, fmt.Errorf("update project lease %s: %w", projectID, err)
		}
	}
	return ProjectLeaseRecord{}, fmt.Errorf("project lease %s: too much contention", projectID)
}

// RenewProjectLease extends a project lease only while workerID+instanceID
// still own it.
func (s *KVStore) RenewProjectLease(projectID, workerID, instanceID string, ttl time.Duration) (ProjectLeaseRecord, error) {
	projectID = strings.TrimSpace(projectID)
	workerID = strings.TrimSpace(workerID)
	instanceID = strings.TrimSpace(instanceID)
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	key := projectLeaseKey(projectID)
	for attempt := 0; attempt < 16; attempt++ {
		entry, err := s.config.Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			return ProjectLeaseRecord{}, ErrProjectLeaseLost
		}
		if err != nil {
			return ProjectLeaseRecord{}, fmt.Errorf("get project lease %s: %w", projectID, err)
		}
		var rec ProjectLeaseRecord
		if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return ProjectLeaseRecord{}, fmt.Errorf("decode project lease %s: %w", projectID, err)
		}
		if rec.WorkerID != workerID || rec.InstanceID != instanceID {
			return ProjectLeaseRecord{}, ErrProjectLeaseLost
		}
		rec.ExpiresAt = s.now().Add(ttl).UnixMilli()
		data, err := json.Marshal(rec)
		if err != nil {
			return ProjectLeaseRecord{}, err
		}
		if _, err := s.config.Update(key, data, entry.Revision()); err == nil {
			return rec, nil
		} else if isCASConflict(err) {
			continue
		} else {
			return ProjectLeaseRecord{}, fmt.Errorf("renew project lease %s: %w", projectID, err)
		}
	}
	return ProjectLeaseRecord{}, fmt.Errorf("project lease %s: too much contention", projectID)
}

// ReleaseProjectLease removes the lease only when workerID+instanceID still
// own it.
func (s *KVStore) ReleaseProjectLease(projectID, workerID, instanceID string) error {
	projectID = strings.TrimSpace(projectID)
	workerID = strings.TrimSpace(workerID)
	instanceID = strings.TrimSpace(instanceID)
	key := projectLeaseKey(projectID)
	entry, err := s.config.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get project lease %s: %w", projectID, err)
	}
	var rec ProjectLeaseRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return nil
	}
	if rec.WorkerID != workerID || rec.InstanceID != instanceID {
		return ErrProjectLeaseLost
	}
	if err := s.config.Purge(key); err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("release project lease %s: %w", projectID, err)
	}
	return nil
}

// ForceReleaseProjectLease removes a project lease regardless of its owner.
// It is used by the control plane's manual failback action so the configured
// primary worker can reclaim the project.
func (s *KVStore) ForceReleaseProjectLease(projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return errors.New("project is required")
	}
	err := s.config.Purge(projectLeaseKey(projectID))
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("force release project lease %s: %w", projectID, err)
	}
	return nil
}

// GetProjectLease returns the current project lease record, if any. Expired
// records may still be returned until a worker takes over or releases them.
func (s *KVStore) GetProjectLease(projectID string) (ProjectLeaseRecord, bool, error) {
	entry, err := s.config.Get(projectLeaseKey(strings.TrimSpace(projectID)))
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return ProjectLeaseRecord{}, false, nil
	}
	if err != nil {
		return ProjectLeaseRecord{}, false, fmt.Errorf("get project lease %s: %w", projectID, err)
	}
	var rec ProjectLeaseRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return ProjectLeaseRecord{}, false, fmt.Errorf("decode project lease %s: %w", projectID, err)
	}
	return rec, true, nil
}

// ListProjectLeases returns all project lease records sorted by project id.
func (s *KVStore) ListProjectLeases() ([]ProjectLeaseRecord, error) {
	entries, err := s.allEntries(s.config, true)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectLeaseRecord, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Key(), projectLeaseKeyPrefix) {
			continue
		}
		var rec ProjectLeaseRecord
		if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectID < out[j].ProjectID })
	return out, nil
}
