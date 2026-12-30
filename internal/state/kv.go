package state

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/version"
)

// KVOptions configures the JetStream KV buckets used by the event platform.
type KVOptions struct {
	// Prefix is prepended to every bucket name (default "forgeagent").
	Prefix string
	// Replicas is the JetStream replica count for created buckets (default 1).
	Replicas int
	// ProcessedTTL bounds how long processed delivery markers are kept
	// (default 7 days).
	ProcessedTTL time.Duration
	// EventTTL bounds how long relay webhook audit events are kept
	// (default 24h).
	EventTTL time.Duration
	// ReplyTTL bounds how long reply audit records are kept (default 24h).
	ReplyTTL time.Duration
	// InflightTTL bounds how long the event journal entry for a published
	// event is kept before expiry (default event TTL + 7d when set by mains;
	// OpenKV default 8d).
	InflightTTL time.Duration
	// DLQTTL bounds how long dead-letter records are kept (default 7d).
	DLQTTL time.Duration
	// SessionTTL bounds how long console login sessions are kept (default 7d).
	SessionTTL time.Duration
}

// KVStore is the JetStream KV backed implementation of the worker state
// Store plus the shared coordination data (workers, events, replies) read by
// the relay and the control plane. Buckets are created on first open.
type KVStore struct {
	nc  *nats.Conn
	js  nats.JetStreamContext
	opt KVOptions

	resources  nats.KeyValue
	pending    nats.KeyValue
	deliveries nats.KeyValue
	workers    nats.KeyValue
	events     nats.KeyValue
	replies    nats.KeyValue
	config     nats.KeyValue
	inflight   nats.KeyValue
	dlq        nats.KeyValue
	users      nats.KeyValue
	sessions   nats.KeyValue
	agents     nats.KeyValue
	guardrails nats.KeyValue

	now func() time.Time

	mu  sync.Mutex
	seq uint64
}

// OpenKV connects the store to JetStream on nc and ensures all bucket exist.
func OpenKV(nc *nats.Conn, opt KVOptions) (*KVStore, error) {
	if nc == nil {
		return nil, errors.New("nats connection is nil")
	}
	if strings.TrimSpace(opt.Prefix) == "" {
		opt.Prefix = "forgeagent"
	}
	if opt.Replicas <= 0 {
		opt.Replicas = 1
	}
	if opt.ProcessedTTL <= 0 {
		opt.ProcessedTTL = 7 * 24 * time.Hour
	}
	if opt.EventTTL <= 0 {
		opt.EventTTL = 24 * time.Hour
	}
	if opt.ReplyTTL <= 0 {
		opt.ReplyTTL = 24 * time.Hour
	}
	if opt.InflightTTL <= 0 {
		opt.InflightTTL = 8 * 24 * time.Hour
	}
	if opt.DLQTTL <= 0 {
		opt.DLQTTL = 7 * 24 * time.Hour
	}
	if opt.SessionTTL <= 0 {
		opt.SessionTTL = 7 * 24 * time.Hour
	}

	js, err := nc.JetStream()
	if err != nil {
		return nil, fmt.Errorf("jetstream context: %w", err)
	}
	s := &KVStore{nc: nc, js: js, opt: opt, now: func() time.Time { return time.Now().UTC() }}

	mk := func(name string, maxAge time.Duration) (nats.KeyValue, error) {
		cfg := &nats.KeyValueConfig{
			Bucket:   opt.Prefix + "_" + name,
			History:  1,
			TTL:      maxAge,
			Replicas: opt.Replicas,
			Storage:  nats.FileStorage,
		}
		return openBucket(js, cfg)
	}
	if s.resources, err = mk("resources", 0); err != nil {
		return nil, fmt.Errorf("open resources bucket: %w", err)
	}
	if s.pending, err = mk("pending", 0); err != nil {
		return nil, fmt.Errorf("open pending bucket: %w", err)
	}
	if s.deliveries, err = mk("deliveries", opt.ProcessedTTL); err != nil {
		return nil, fmt.Errorf("open deliveries bucket: %w", err)
	}
	if s.workers, err = mk("workers", 7*24*time.Hour); err != nil {
		return nil, fmt.Errorf("open workers bucket: %w", err)
	}
	if s.events, err = mk("events", opt.EventTTL); err != nil {
		return nil, fmt.Errorf("open events bucket: %w", err)
	}
	if s.replies, err = mk("replies", opt.ReplyTTL); err != nil {
		return nil, fmt.Errorf("open replies bucket: %w", err)
	}
	if s.config, err = mk("config", 0); err != nil {
		return nil, fmt.Errorf("open config bucket: %w", err)
	}
	if s.inflight, err = mk("inflight", opt.InflightTTL); err != nil {
		return nil, fmt.Errorf("open inflight bucket: %w", err)
	}
	if s.dlq, err = mk("dlq", opt.DLQTTL); err != nil {
		return nil, fmt.Errorf("open dlq bucket: %w", err)
	}
	if s.users, err = mk("users", 0); err != nil {
		return nil, fmt.Errorf("open users bucket: %w", err)
	}
	if s.sessions, err = mk("sessions", opt.SessionTTL); err != nil {
		return nil, fmt.Errorf("open sessions bucket: %w", err)
	}
	if s.agents, err = mk("agents", 0); err != nil {
		return nil, fmt.Errorf("open agents bucket: %w", err)
	}
	if s.guardrails, err = mk("guardrails", 48*time.Hour); err != nil {
		return nil, fmt.Errorf("open guardrails bucket: %w", err)
	}
	return s, nil
}

func openBucket(js nats.JetStreamContext, cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := js.KeyValue(cfg.Bucket)
	if err == nil {
		return kv, nil
	}
	if !errors.Is(err, nats.ErrBucketNotFound) {
		return nil, err
	}
	kv, err = js.CreateKeyValue(cfg)
	if err != nil {
		// A concurrent component may have created the bucket first.
		if kv2, err2 := js.KeyValue(cfg.Bucket); err2 == nil {
			return kv2, nil
		}
		return nil, err
	}
	return kv, nil
}

func resourceKVKey(key string) string {
	return strings.ReplaceAll(key, "/", ".")
}

func keyFromResourceKV(k string) string {
	return strings.ReplaceAll(k, ".", "/")
}

func processedKVKey(recID string) string {
	project, delivery := "_", recID
	if i := strings.Index(recID, ":"); i >= 0 {
		project, delivery = recID[:i], recID[i+1:]
	}
	return project + "." + base64.RawURLEncoding.EncodeToString([]byte(delivery))
}

func workerKVKey(workerID string) string {
	return "w." + base64.RawURLEncoding.EncodeToString([]byte(workerID))
}

func isCASConflict(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, nats.ErrKeyExists) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "wrong last sequence") ||
		strings.Contains(msg, "expected last subject sequence") ||
		strings.Contains(msg, "key exists")
}

// ---- worker state Store implementation ----

func (s *KVStore) Resource(key string) (ResourceState, bool, error) {
	entry, err := s.resources.Get(resourceKVKey(key))
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return ResourceState{}, false, nil
	}
	if err != nil {
		return ResourceState{}, false, fmt.Errorf("kv get resource %s: %w", key, err)
	}
	var rec ResourceState
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return ResourceState{}, false, fmt.Errorf("decode resource %s: %w", key, err)
	}
	return rec, true, nil
}

func (s *KVStore) PutResource(key string, rec ResourceState) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.resources.Put(resourceKVKey(key), data); err != nil {
		return fmt.Errorf("kv put resource %s: %w", key, err)
	}
	return nil
}

func (s *KVStore) Resources() (map[string]ResourceState, error) {
	entries, err := s.allEntries(s.resources, true)
	if err != nil {
		return nil, err
	}
	out := make(map[string]ResourceState, len(entries))
	for _, e := range entries {
		var rec ResourceState
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			return nil, fmt.Errorf("decode resource %s: %w", e.Key(), err)
		}
		out[keyFromResourceKV(e.Key())] = rec
	}
	return out, nil
}

func (s *KVStore) AddPending(b event.Event) (PendingEvent, error) {
	key := resourceKVKey(b.Key())
	for attempt := 0; attempt < 16; attempt++ {
		var list []PendingEvent
		var rev uint64
		entry, err := s.pending.Get(key)
		if err == nil {
			if err := json.Unmarshal(entry.Value(), &list); err != nil {
				return PendingEvent{}, fmt.Errorf("decode pending %s: %w", key, err)
			}
			rev = entry.Revision()
		} else if !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
			return PendingEvent{}, fmt.Errorf("kv get pending %s: %w", key, err)
		}
		for _, item := range list {
			if item.Event.Delivery == b.Delivery {
				return item, nil
			}
		}
		var maxSeq uint64
		for _, item := range list {
			if item.Seq > maxSeq {
				maxSeq = item.Seq
			}
		}
		pb := PendingEvent{Event: b, ReceivedAt: s.now().Format(time.RFC3339Nano), Seq: maxSeq + 1}
		list = append(list, pb)
		data, err := json.Marshal(list)
		if err != nil {
			return PendingEvent{}, err
		}
		if rev == 0 {
			_, err = s.pending.Create(key, data)
		} else {
			_, err = s.pending.Update(key, data, rev)
		}
		if err == nil {
			return pb, nil
		}
		if isCASConflict(err) {
			continue
		}
		return PendingEvent{}, fmt.Errorf("kv add pending %s: %w", key, err)
	}
	return PendingEvent{}, fmt.Errorf("kv add pending %s: too much contention", key)
}

func (s *KVStore) PendingByKey() (map[string][]PendingEvent, error) {
	entries, err := s.allEntries(s.pending, true)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]PendingEvent, len(entries))
	for _, e := range entries {
		var list []PendingEvent
		if err := json.Unmarshal(e.Value(), &list); err != nil {
			return nil, fmt.Errorf("decode pending %s: %w", e.Key(), err)
		}
		if len(list) > 0 {
			out[keyFromResourceKV(e.Key())] = list
		}
	}
	return out, nil
}

func (s *KVStore) PendingAll() ([]PendingEvent, error) {
	byKey, err := s.PendingByKey()
	if err != nil {
		return nil, err
	}
	var all []PendingEvent
	for _, list := range byKey {
		all = append(all, list...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].ReceivedAt != all[j].ReceivedAt {
			return all[i].ReceivedAt < all[j].ReceivedAt
		}
		return all[i].Seq < all[j].Seq
	})
	return all, nil
}

func (s *KVStore) ClearPendingUpTo(key, delivery string) error {
	kvKey := resourceKVKey(key)
	for attempt := 0; attempt < 16; attempt++ {
		entry, err := s.pending.Get(kvKey)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("kv get pending %s: %w", kvKey, err)
		}
		var list []PendingEvent
		if err := json.Unmarshal(entry.Value(), &list); err != nil {
			return fmt.Errorf("decode pending %s: %w", kvKey, err)
		}
		idx := -1
		for i := range list {
			if list[i].Event.Delivery == delivery {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}
		cutoff := list[idx].Seq
		kept := make([]PendingEvent, 0, len(list))
		for _, item := range list {
			if item.Seq > cutoff {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			if err := s.pending.Purge(kvKey); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return fmt.Errorf("kv purge pending %s: %w", kvKey, err)
			}
			return nil
		}
		data, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		if _, err := s.pending.Update(kvKey, data, entry.Revision()); err != nil {
			if isCASConflict(err) {
				continue
			}
			return fmt.Errorf("kv update pending %s: %w", kvKey, err)
		}
		return nil
	}
	return fmt.Errorf("kv clear pending %s: too much contention", kvKey)
}

func (s *KVStore) IsProcessed(delivery string) (bool, error) {
	_, err := s.deliveries.Get(processedKVKey(delivery))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return false, nil
	}
	return false, fmt.Errorf("kv get processed %s: %w", delivery, err)
}

func (s *KVStore) MarkProcessed(delivery string) error {
	return s.MarkProcessedBy(delivery, "")
}

// MarkProcessedBy stores the processed marker with the handling worker ID.
func (s *KVStore) MarkProcessedBy(delivery, workerID string) error {
	return s.MarkProcessedByReason(delivery, workerID, "")
}

// MarkProcessedByReason stores the processed marker with worker attribution
// and an optional skip/drop reason code.
func (s *KVStore) MarkProcessedByReason(delivery, workerID, reason string) error {
	payload := map[string]string{"finished_at": s.now().Format(time.RFC3339Nano)}
	if workerID = strings.TrimSpace(workerID); workerID != "" {
		payload["worker_id"] = workerID
	}
	if reason = strings.TrimSpace(reason); reason != "" {
		payload["reason"] = reason
	}
	data, _ := json.Marshal(payload)
	_, err := s.deliveries.Create(processedKVKey(delivery), data)
	if err == nil || errors.Is(err, nats.ErrKeyExists) {
		return nil
	}
	return fmt.Errorf("kv mark processed %s: %w", delivery, err)
}

// MarkProcessedResult stores the full processed marker snapshot (worker
// attribution, skip reason and implementation/PR linkage). Existing real
// markers are immutable and retries are idempotent no-ops; an earlier
// placeholder coalesced marker may be replaced by the real final result for
// the same delivery.
func (s *KVStore) MarkProcessedResult(rec ProcessedDelivery) error {
	rec.Delivery = strings.TrimSpace(rec.Delivery)
	if rec.Delivery == "" {
		return errors.New("processed delivery is required")
	}
	if strings.TrimSpace(rec.FinishedAt) == "" {
		rec.FinishedAt = s.now().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	key := processedKVKey(rec.Delivery)
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		entry, getErr := s.deliveries.Get(key)
		if errors.Is(getErr, nats.ErrKeyNotFound) || errors.Is(getErr, nats.ErrKeyDeleted) {
			if _, err := s.deliveries.Create(key, data); err == nil {
				return nil
			} else if errors.Is(err, nats.ErrKeyExists) {
				lastErr = err
				continue
			} else {
				return fmt.Errorf("kv mark processed result %s: %w", rec.Delivery, err)
			}
		}
		if getErr != nil {
			return fmt.Errorf("kv get processed %s: %w", rec.Delivery, getErr)
		}
		var existing ProcessedDelivery
		if err := json.Unmarshal(entry.Value(), &existing); err != nil {
			return fmt.Errorf("decode processed %s: %w", rec.Delivery, err)
		}
		if strings.TrimSpace(existing.Reason) != "coalesced" || strings.TrimSpace(rec.Reason) == "coalesced" {
			return nil
		}
		if _, err := s.deliveries.Update(key, data, entry.Revision()); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("kv mark processed result %s: %w", rec.Delivery, lastErr)
}

// GetProcessedDelivery returns a processed marker including worker attribution
// when the marker was written after attribution support was added.
func (s *KVStore) GetProcessedDelivery(delivery string) (ProcessedDelivery, bool, error) {
	entry, err := s.deliveries.Get(processedKVKey(delivery))
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return ProcessedDelivery{}, false, nil
	}
	if err != nil {
		return ProcessedDelivery{}, false, fmt.Errorf("kv get processed %s: %w", delivery, err)
	}
	var rec ProcessedDelivery
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return ProcessedDelivery{}, false, fmt.Errorf("decode processed %s: %w", delivery, err)
	}
	if rec.Delivery == "" {
		rec.Delivery = delivery
	}
	return rec, true, nil
}

func (s *KVStore) ResetSession(key string) error {
	kvKey := resourceKVKey(key)
	for attempt := 0; attempt < 16; attempt++ {
		entry, err := s.resources.Get(kvKey)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("kv get resource %s: %w", kvKey, err)
		}
		var rec ResourceState
		if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return fmt.Errorf("decode resource %s: %w", kvKey, err)
		}
		rec.SessionID = ""
		rec.Title = ""
		rec.CreatedAt = ""
		rec.SessionWorkerID = ""
		rec.SessionInstanceID = ""
		now := s.now()
		rec.ContextStartedAt = ""
		rec.ContextTurns = 0
		rec.ContextStage = ""
		rec.ContextRotatedAt = now.Format(time.RFC3339)
		rec.LastRotationReason = "manual_reset"
		rec.UpdatedAt = now.Format(time.RFC3339)
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := s.resources.Update(kvKey, data, entry.Revision()); err != nil {
			if isCASConflict(err) {
				continue
			}
			return fmt.Errorf("kv reset session %s: %w", kvKey, err)
		}
		return nil
	}
	return fmt.Errorf("kv reset session %s: too much contention", kvKey)
}

// ---- coordination data: workers, events, replies ----

func (s *KVStore) nextKeyToken(extra string) string {
	s.mu.Lock()
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	// 20-digit nanosecond timestamp sorts lexicographically; the counter
	// disambiguates events recorded within the same clock tick.
	return fmt.Sprintf("%020d.%012d.%s", s.now().UnixNano(), seq, extra)
}

// UpsertWorker records a worker heartbeat snapshot in KV.
func (s *KVStore) UpsertWorker(hb WorkerHeartbeat, remote string, ttl time.Duration, now time.Time) error {
	if hb.TS == "" {
		hb.TS = now.UTC().Format(time.RFC3339)
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	rec := WorkerRecord{
		Heartbeat:  hb,
		LastSeen:   now.UTC().Format(time.RFC3339),
		RemoteAddr: remote,
		TTLSeconds: int(ttl.Seconds()),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.workers.Put(workerKVKey(hb.WorkerID), data); err != nil {
		return fmt.Errorf("kv upsert worker %s: %w", hb.WorkerID, err)
	}
	return nil
}

// ListWorkers returns all known worker snapshots with online status computed
// from their last heartbeat and TTL.
func (s *KVStore) ListWorkers(now time.Time) ([]WorkerStatus, error) {
	entries, err := s.allEntries(s.workers, true)
	if err != nil {
		return nil, err
	}
	out := make([]WorkerStatus, 0, len(entries))
	for _, e := range entries {
		var rec WorkerRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			return nil, fmt.Errorf("decode worker %s: %w", e.Key(), err)
		}
		ttl := time.Duration(rec.TTLSeconds) * time.Second
		if ttl <= 0 {
			ttl = 60 * time.Second
		}
		last, err := time.Parse(time.RFC3339, rec.LastSeen)
		online := err == nil && now.Sub(last) <= ttl && !rec.Heartbeat.Offline
		compatible := rec.Heartbeat.VersionStatus != version.StatusUnsupported
		// A legacy unsupported heartbeat is rejected and not online; an
		// observe-only incompatible worker keeps heartbeating and is online but
		// never available for routing.
		if !compatible && !rec.Heartbeat.ObserveOnly {
			online = false
		}
		out = append(out, WorkerStatus{
			WorkerHeartbeat: rec.Heartbeat,
			Online:          online,
			Compatible:      compatible,
			Available:       online && compatible && !rec.Heartbeat.ObserveOnly,
			LastSeen:        rec.LastSeen,
			RemoteAddr:      rec.RemoteAddr,
			StaleAfterSecs:  int(ttl.Seconds()),
		})
	}
	return out, nil
}

// MarkWorkerOffline marks an existing worker snapshot offline immediately
// while preserving its last heartbeat/version fields for display.
func (s *KVStore) MarkWorkerOffline(workerID string) error {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return errors.New("worker id is required")
	}
	key := workerKVKey(workerID)
	entry, err := s.workers.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("kv get worker %s: %w", workerID, err)
	}
	var rec WorkerRecord
	if err := json.Unmarshal(entry.Value(), &rec); err != nil {
		return fmt.Errorf("decode worker %s: %w", workerID, err)
	}
	rec.Heartbeat.Offline = true
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := s.workers.Update(key, data, entry.Revision()); err != nil && !isCASConflict(err) {
		return fmt.Errorf("kv mark worker offline %s: %w", workerID, err)
	}
	return nil
}

// DeleteWorker removes a worker snapshot from KV.
func (s *KVStore) DeleteWorker(workerID string) error {
	if strings.TrimSpace(workerID) == "" {
		return errors.New("worker id is required")
	}
	err := s.workers.Purge(workerKVKey(workerID))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	return err
}

// AddEvent records a relay webhook audit event.
func (s *KVStore) AddEvent(ev HookEvent) error {
	if ev.Time == "" {
		ev.Time = s.now().Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	key := s.nextKeyToken(strings.TrimSpace(ev.Project))
	key = strings.ReplaceAll(key, " ", "_")
	if _, err := s.events.Put(key, data); err != nil {
		return fmt.Errorf("kv add event: %w", err)
	}
	return nil
}

// ListEvents returns the most recent events, newest first.
func (s *KVStore) ListEvents(limit int) ([]HookEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	entries, err := s.recentEntries(s.events, limit)
	if err != nil {
		return nil, err
	}
	out := make([]HookEvent, 0, len(entries))
	for _, e := range entries {
		var ev HookEvent
		if err := json.Unmarshal(e.Value(), &ev); err != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

// AddReply records a posted reply for the control plane activity feed.
func (s *KVStore) AddReply(rec ReplyRecord) error {
	if rec.Time == "" {
		rec.Time = s.now().Format(time.RFC3339Nano)
	}
	if len(rec.Excerpt) > 280 {
		rec.Excerpt = string([]rune(rec.Excerpt)[:min(280, len([]rune(rec.Excerpt)))])
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	key := s.nextKeyToken(strings.TrimSpace(rec.Project))
	key = strings.ReplaceAll(key, " ", "_")
	if _, err := s.replies.Put(key, data); err != nil {
		return fmt.Errorf("kv add reply: %w", err)
	}
	return nil
}

// ListReplies returns the most recent replies, newest first.
func (s *KVStore) ListReplies(limit int) ([]ReplyRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	entries, err := s.recentEntries(s.replies, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ReplyRecord, 0, len(entries))
	for _, e := range entries {
		var rec ReplyRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// FindReplyByDelivery resolves the most specific reply record associated with
// a delivery. It prefers an exact delivery match with a saved Gitea comment ID,
// then any replay record whose replay_of points at the delivery, and finally a
// legacy exact match without a comment ID. The replies bucket is TTL-bounded.
func (s *KVStore) FindReplyByDelivery(delivery string) (ReplyRecord, bool, error) {
	delivery = strings.TrimSpace(delivery)
	if delivery == "" {
		return ReplyRecord{}, false, nil
	}
	entries, err := s.allEntries(s.replies, true)
	if err != nil {
		return ReplyRecord{}, false, err
	}
	var best ReplyRecord
	var bestRank int
	found := false
	for _, e := range entries {
		var rec ReplyRecord
		if err := json.Unmarshal(e.Value(), &rec); err != nil {
			continue
		}
		rank := 0
		switch {
		case rec.Delivery == delivery && rec.CommentID > 0:
			rank = 3
		case rec.ReplayOf == delivery && rec.CommentID > 0:
			rank = 2
		case rec.Delivery == delivery:
			rank = 1
		default:
			continue
		}
		if !found || rank > bestRank || (rank == bestRank && rec.Time > best.Time) {
			best, bestRank, found = rec, rank, true
		}
	}
	return best, found, nil
}

// DeleteProjectState removes all KV state belonging to one project (resources,
// pending outbox, processed delivery markers, replies and events). It is used
// by the control plane when decommissioning or resetting a project.
func (s *KVStore) DeleteProjectState(project string) (int, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return 0, errors.New("project is required")
	}
	deleted := 0
	// Resource and pending keys are gitea.<project>.<domain>.<number>.
	prefix := event.ProviderGitea + "." + project + "."
	for _, kv := range []nats.KeyValue{s.resources, s.pending} {
		keys, err := kv.Keys()
		if errors.Is(err, nats.ErrNoKeysFound) {
			continue
		}
		if err != nil {
			return deleted, err
		}
		for _, k := range keys {
			if strings.HasPrefix(k, prefix) {
				if err := kv.Purge(k); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
					return deleted, err
				}
				deleted++
			}
		}
	}
	// Processed delivery keys are <project>.<base64(delivery)>.
	keys, err := s.deliveries.Keys()
	if err != nil && !errors.Is(err, nats.ErrNoKeysFound) {
		return deleted, err
	}
	for _, k := range keys {
		if proj, _, ok := strings.Cut(k, "."); ok && proj == project {
			if err := s.deliveries.Purge(k); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return deleted, err
			}
			deleted++
		}
	}
	// Drop the project-level active-worker lease when the project is deleted.
	if err := s.config.Purge(projectLeaseKey(project)); err != nil && !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
		return deleted, err
	}
	// Events and replies carry the project in the payload.
	evEntries, err := s.allEntries(s.events, true)
	if err != nil {
		return deleted, err
	}
	for _, e := range evEntries {
		var ev HookEvent
		if json.Unmarshal(e.Value(), &ev) == nil && ev.Project == project {
			if err := s.events.Purge(e.Key()); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return deleted, err
			}
			deleted++
		}
	}
	repEntries, err := s.allEntries(s.replies, true)
	if err != nil {
		return deleted, err
	}
	for _, e := range repEntries {
		var rec ReplyRecord
		if json.Unmarshal(e.Value(), &rec) == nil && rec.Project == project {
			if err := s.replies.Purge(e.Key()); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return deleted, err
			}
			deleted++
		}
	}
	// Inflight journal entries and DLQ records also carry their project/agent.
	inflightEntries, err := s.allEntries(s.inflight, true)
	if err != nil {
		return deleted, err
	}
	for _, e := range inflightEntries {
		var rec InflightRecord
		if json.Unmarshal(e.Value(), &rec) == nil && rec.Event.Project == project {
			if err := s.inflight.Purge(e.Key()); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return deleted, err
			}
			deleted++
		}
	}
	dlqEntries, err := s.allEntries(s.dlq, true)
	if err != nil {
		return deleted, err
	}
	for _, e := range dlqEntries {
		var rec DLQRecord
		if json.Unmarshal(e.Value(), &rec) == nil && (rec.Project == project || rec.Event.Project == project) {
			if err := s.dlq.Purge(e.Key()); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return deleted, err
			}
			deleted++
		}
	}
	if s.guardrails != nil {
		gk := projectGuardKey(project)
		if _, err := s.guardrails.Get(gk); err == nil {
			if err := s.guardrails.Purge(gk); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return deleted, err
			}
			deleted++
		} else if !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, nats.ErrKeyDeleted) {
			return deleted, err
		}
	}
	return deleted, nil
}

// allEntries returns non-deleted entries sorted by key ascending.
func (s *KVStore) allEntries(kv nats.KeyValue, ascending bool) ([]nats.KeyValueEntry, error) {
	keys, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	if !ascending {
		for i, j := 0, len(keys)-1; i < j; i, j = i+1, j-1 {
			keys[i], keys[j] = keys[j], keys[i]
		}
	}
	out := make([]nats.KeyValueEntry, 0, len(keys))
	for _, k := range keys {
		e, err := kv.Get(k)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func (s *KVStore) recentEntries(kv nats.KeyValue, limit int) ([]nats.KeyValueEntry, error) {
	keys, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(keys)))
	if len(keys) > limit {
		keys = keys[:limit]
	}
	out := make([]nats.KeyValueEntry, 0, len(keys))
	for _, k := range keys {
		e, err := kv.Get(k)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}
