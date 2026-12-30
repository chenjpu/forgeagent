package state

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/event"
)

// InflightRecord is the KV journal entry for an accepted event while it is in
// the JetStream event stream. It lets any component detect events whose stream
// TTL elapsed before a worker finished them and move them into the DLQ.
type InflightRecord struct {
	Event       event.Event `json:"event"`
	Subject     string      `json:"subject"`
	PublishedAt string      `json:"published_at"`
	ExpiresAt   string      `json:"expires_at"`
}

// DLQRecord is a dead-lettered event. It is stored in the <prefix>_dlq KV
// bucket with a bounded TTL and can be replayed from the control plane.
type DLQRecord struct {
	ID           string      `json:"id"`
	Delivery     string      `json:"delivery,omitempty"`
	Project      string      `json:"project,omitempty"`
	Key          string      `json:"key,omitempty"`
	Domain       string      `json:"domain,omitempty"`
	Number       int         `json:"number,omitempty"`
	Kind         string      `json:"kind,omitempty"`
	Action       string      `json:"action,omitempty"`
	Reason       string      `json:"reason"`
	Error        string      `json:"error,omitempty"`
	Attempts     int         `json:"attempts,omitempty"`
	NumDelivered uint64      `json:"num_delivered,omitempty"`
	Stream       string      `json:"stream,omitempty"`
	Consumer     string      `json:"consumer,omitempty"`
	StreamSeq    uint64      `json:"stream_seq,omitempty"`
	Subject      string      `json:"subject,omitempty"`
	WorkerID     string      `json:"worker_id,omitempty"`
	Event        event.Event `json:"event"`
	FailedAt     string      `json:"failed_at"`
}

// EventJournal is the durable side of the JetStream event transport. The
// production implementation is *KVStore; the worker treats it as optional so
// the file-backed fallback still runs (without durable DLQ capture).
type EventJournal interface {
	PutInflight(rec InflightRecord) error
	DeleteInflight(project, delivery string) error
	ExpiredInflight(now time.Time, limit int) ([]InflightRecord, error)
	AddDLQ(rec DLQRecord) (DLQRecord, error)
	GetDLQ(id string) (DLQRecord, bool, error)
	ListDLQ(limit int) ([]DLQRecord, error)
	DeleteDLQ(id string) error
}

// DLQKey returns the stable KV key/ID for a dead-lettered delivery.
func DLQKey(project, delivery string) string {
	project = strings.TrimSpace(project)
	delivery = strings.TrimSpace(delivery)
	if project == "" || delivery == "" {
		return ""
	}
	return project + "." + base64.RawURLEncoding.EncodeToString([]byte(delivery))
}

func inflightKVKey(project, delivery string) string {
	project = strings.TrimSpace(project)
	delivery = strings.TrimSpace(delivery)
	if project == "" || delivery == "" {
		return ""
	}
	return project + "." + base64.RawURLEncoding.EncodeToString([]byte(delivery))
}

// PutInflight records or replaces the journal entry for a published event.
func (s *KVStore) PutInflight(rec InflightRecord) error {
	key := inflightKVKey(rec.Event.Project, rec.Event.Delivery)
	if key == "" {
		return errors.New("inflight record needs event project and delivery")
	}
	if rec.PublishedAt == "" {
		rec.PublishedAt = s.now().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.inflight.Put(key, data); err != nil {
		return fmt.Errorf("kv put inflight %s: %w", key, err)
	}
	return nil
}

// DeleteInflight removes a event's journal entry (processed, dead-lettered or
// publish failed).
func (s *KVStore) DeleteInflight(project, delivery string) error {
	key := inflightKVKey(project, delivery)
	if key == "" {
		return nil
	}
	err := s.inflight.Purge(key)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("kv delete inflight %s: %w", key, err)
	}
	return nil
}

// ExpiredInflight returns journal entries whose ExpiresAt is at or before now,
// oldest first. Entries with an unparseable timestamp are ignored.
func (s *KVStore) ExpiredInflight(now time.Time, limit int) ([]InflightRecord, error) {
	entries, err := s.allEntries(s.inflight, true)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	type expired struct {
		rec InflightRecord
		at  time.Time
	}
	var list []expired
	for _, e := range entries {
		var rec InflightRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, rec.ExpiresAt)
		if err != nil || at.After(now) {
			continue
		}
		list = append(list, expired{rec: rec, at: at})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].at.Equal(list[j].at) {
			return list[i].at.Before(list[j].at)
		}
		if list[i].rec.Event.Project != list[j].rec.Event.Project {
			return list[i].rec.Event.Project < list[j].rec.Event.Project
		}
		return list[i].rec.Event.Delivery < list[j].rec.Event.Delivery
	})
	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]InflightRecord, 0, len(list))
	for _, x := range list {
		out = append(out, x.rec)
	}
	return out, nil
}

// SweepExpiredEvents scans the inflight journal and moves events whose stream
// TTL elapsed and that were not marked processed into the DLQ. Processed
// entries are simply cleaned up. It returns the number of journal entries
// removed and the number of new DLQ records written.
func (s *KVStore) SweepExpiredEvents(now time.Time, limit int) (removed, deadLettered int, err error) {
	expired, err := s.ExpiredInflight(now, limit)
	if err != nil {
		return 0, 0, err
	}
	for _, rec := range expired {
		b := rec.Event
		processed, err := s.IsProcessed(b.Project + ":" + b.Delivery)
		if err != nil {
			return removed, deadLettered, err
		}
		if processed {
			// Clean up a dead letter left by an earlier sweep that raced with
			// the worker completing this delivery.
			if id := DLQKey(b.Project, b.Delivery); id != "" {
				_ = s.DeleteDLQ(id)
			}
		} else {
			dlq := DLQRecord{
				ID:        DLQKey(b.Project, b.Delivery),
				Delivery:  b.Delivery,
				Project:   b.Project,
				Key:       b.Key(),
				Domain:    b.Domain,
				Number:    b.Number,
				Kind:      b.Kind,
				Action:    b.Action,
				Reason:    "ttl_expired",
				Error:     "event stream TTL elapsed before the event was processed",
				Subject:   rec.Subject,
				Event:     b,
				FailedAt:  now.UTC().Format(time.RFC3339),
				Attempts:  0,
				StreamSeq: 0,
			}
			if _, err := s.AddDLQ(dlq); err != nil {
				return removed, deadLettered, err
			}
			deadLettered++
			// Close the race with a worker completing right at the TTL edge.
			if processed, err := s.IsProcessed(b.Project + ":" + b.Delivery); err == nil && processed {
				_ = s.DeleteDLQ(dlq.ID)
				deadLettered--
			} else {
				// The dead letter supersedes this pending wake-up so a future
				// worker restart will not silently retry it ahead of DLQ replay.
				_ = s.ClearPendingUpTo(b.Key(), b.Delivery)
			}
		}
		if err := s.DeleteInflight(b.Project, b.Delivery); err != nil {
			return removed, deadLettered, err
		}
		removed++
	}
	return removed, deadLettered, nil
}

// AddDLQ stores a dead-letter record idempotently by project+delivery. It
// fills ID and display fields from the embedded event when omitted.
func (s *KVStore) AddDLQ(rec DLQRecord) (DLQRecord, error) {
	if rec.FailedAt == "" {
		rec.FailedAt = s.now().UTC().Format(time.RFC3339)
	}
	b := rec.Event
	if rec.Project == "" {
		rec.Project = b.Project
	}
	if rec.Delivery == "" {
		rec.Delivery = b.Delivery
	}
	if rec.Key == "" && b.Provider != "" {
		rec.Key = b.Key()
	}
	if rec.Domain == "" {
		rec.Domain = b.Domain
	}
	if rec.Number == 0 {
		rec.Number = b.Number
	}
	if rec.Kind == "" {
		rec.Kind = b.Kind
	}
	if rec.Action == "" {
		rec.Action = b.Action
	}
	if rec.ID == "" {
		rec.ID = DLQKey(rec.Project, rec.Delivery)
	}
	if rec.ID == "" {
		token := s.nextKeyToken("invalid")
		rec.ID = "invalid." + token
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return rec, err
	}
	_, err = s.dlq.Create(rec.ID, data)
	if err == nil {
		return rec, nil
	}
	if errors.Is(err, nats.ErrKeyExists) || isCASConflict(err) {
		if existing, ok, getErr := s.GetDLQ(rec.ID); getErr == nil && ok {
			return existing, nil
		}
	}
	return rec, fmt.Errorf("kv add dlq %s: %w", rec.ID, err)
}

// GetDLQ reads one dead-letter record by ID.
func (s *KVStore) GetDLQ(id string) (DLQRecord, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return DLQRecord{}, false, nil
	}
	entry, err := s.dlq.Get(id)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return DLQRecord{}, false, nil
	}
	if err != nil {
		return DLQRecord{}, false, fmt.Errorf("kv get dlq %s: %w", id, err)
	}
	var rec DLQRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return DLQRecord{}, false, fmt.Errorf("decode dlq %s: %w", id, err)
	}
	if rec.ID == "" {
		rec.ID = id
	}
	return rec, true, nil
}

// ListDLQ returns dead-letter records newest first.
func (s *KVStore) ListDLQ(limit int) ([]DLQRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	entries, err := s.allEntries(s.dlq, true)
	if err != nil {
		return nil, err
	}
	out := make([]DLQRecord, 0, len(entries))
	for _, e := range entries {
		var rec DLQRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			continue
		}
		if rec.ID == "" {
			rec.ID = e.Key()
		}
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].FailedAt != out[j].FailedAt {
			return out[i].FailedAt > out[j].FailedAt
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteDLQ removes a dead-letter record by ID.
func (s *KVStore) DeleteDLQ(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	err := s.dlq.Purge(id)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return fmt.Errorf("kv delete dlq %s: %w", id, err)
	}
	return nil
}

// RunEventSweeper periodically moves expired event journal entries into the
// DLQ until ctx is canceled. It is safe to run in multiple components at once
// because AddDLQ is idempotent per project/delivery.
func (s *KVStore) RunEventSweeper(ctx context.Context, interval time.Duration, logf func(string, ...any)) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	sweep := func() {
		removed, dead, err := s.SweepExpiredEvents(time.Now().UTC(), 200)
		if err != nil {
			logf("state: sweep expired events failed: %v", err)
			return
		}
		if removed > 0 || dead > 0 {
			logf("state: swept expired events removed=%d dead_lettered=%d", removed, dead)
		}
	}
	sweep()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep()
		}
	}
}
