package state

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// ProjectGuardPolicy is the shared project-level AI risk policy enforced by
// workers through JetStream KV so multiple workers/agents share the same
// counters, debounce, circuit breaker and concurrency slots.
type ProjectGuardPolicy struct {
	MaxConcurrent      int
	MinTriggerInterval time.Duration
	MaxPerMinute       int
	MaxPerDay          int
	MaxFailures        int
	Cooldown           time.Duration
}

// ProjectGuardStore is the shared project guardrail store contract implemented
// by KVStore (NATS-only fallback) and the relational database backend (served
// to registered workers through WorkerService project guard RPCs).
type ProjectGuardStore interface {
	AdmitProjectGuard(project, key, delivery string, policy ProjectGuardPolicy, now time.Time, slotTTL time.Duration) (slotID string, allowed bool, reason string, err error)
	ReleaseProjectGuard(project, slotID string) error
	RecordProjectGuardSuccess(project string) error
	RecordProjectGuardFailure(project string, now time.Time, maxFailures int, cooldown time.Duration) (bool, error)
}

// ProjectGuardRecord is the shared per-project guard state stored in the
// <prefix>_guardrails KV bucket (48h TTL refreshed on writes).
type ProjectGuardRecord struct {
	MinuteWindow  int64            `json:"minute_window"`
	MinuteCount   int              `json:"minute_count"`
	Day           string           `json:"day"`
	DayCount      int              `json:"day_count"`
	Failures      int              `json:"failures,omitempty"`
	CooldownUntil int64            `json:"cooldown_until_ms,omitempty"`
	Slots         map[string]int64 `json:"slots,omitempty"`
	Resources     map[string]int64 `json:"resources,omitempty"`
	Deliveries    map[string]int64 `json:"deliveries,omitempty"`
}

func projectGuardKey(project string) string {
	return "project." + base64.RawURLEncoding.EncodeToString([]byte(project))
}

func pruneProjectGuardRecord(rec *ProjectGuardRecord, now time.Time) {
	nowMs := now.UnixMilli()
	for id, exp := range rec.Slots {
		if exp <= nowMs {
			delete(rec.Slots, id)
		}
	}
	resourceCutoff := now.Add(-24 * time.Hour).UnixMilli()
	for k, ts := range rec.Resources {
		if ts < resourceCutoff {
			delete(rec.Resources, k)
		}
	}
	deliveryCutoff := now.Add(-time.Hour).UnixMilli()
	for d, ts := range rec.Deliveries {
		if ts < deliveryCutoff {
			delete(rec.Deliveries, d)
		}
	}
}

func (s *KVStore) AdmitProjectGuard(project, key, delivery string, policy ProjectGuardPolicy, now time.Time, slotTTL time.Duration) (string, bool, string, error) {
	if s == nil || s.guardrails == nil {
		return "", true, "", nil
	}
	if slotTTL <= 0 {
		slotTTL = 10 * time.Minute
	}
	k := projectGuardKey(project)
	for attempt := 0; attempt < 20; attempt++ {
		var rec ProjectGuardRecord
		var entry nats.KeyValueEntry
		exists := true
		var err error
		entry, err = s.guardrails.Get(k)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			exists = false
			rec = ProjectGuardRecord{}
		} else if err != nil {
			return "", false, "", fmt.Errorf("get project guard %s: %w", project, err)
		} else if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return "", false, "", fmt.Errorf("decode project guard %s: %w", project, err)
		}
		nowMs := now.UnixMilli()
		pruneProjectGuardRecord(&rec, now)
		if rec.CooldownUntil > nowMs {
			return "", false, "circuit_open", nil
		}
		if rec.CooldownUntil != 0 && rec.CooldownUntil <= nowMs {
			rec.CooldownUntil = 0
			rec.Failures = 0
		}
		_, retry := rec.Deliveries[delivery]
		if !retry {
			if policy.MinTriggerInterval > 0 {
				if last, ok := rec.Resources[key]; ok && now.Sub(time.UnixMilli(last)) < policy.MinTriggerInterval {
					return "", false, "resource_interval", nil
				}
			}
			minute := now.Unix() / 60
			if rec.MinuteWindow != minute {
				rec.MinuteWindow = minute
				rec.MinuteCount = 0
			}
			if policy.MaxPerMinute > 0 && rec.MinuteCount >= policy.MaxPerMinute {
				return "", false, "minute_limit", nil
			}
			day := now.UTC().Format("2006-01-02")
			if rec.Day != day {
				rec.Day = day
				rec.DayCount = 0
			}
			if policy.MaxPerDay > 0 && rec.DayCount >= policy.MaxPerDay {
				return "", false, "day_limit", nil
			}
		}
		slotID := ""
		if policy.MaxConcurrent > 0 {
			if len(rec.Slots) >= policy.MaxConcurrent {
				return "", false, "project_concurrency", nil
			}
			slotID = delivery + ":" + fmt.Sprintf("%d", now.UnixNano())
			if rec.Slots == nil {
				rec.Slots = map[string]int64{}
			}
			rec.Slots[slotID] = now.Add(slotTTL).UnixMilli()
		}
		if !retry {
			if rec.Deliveries == nil {
				rec.Deliveries = map[string]int64{}
			}
			rec.Deliveries[delivery] = nowMs
			if policy.MinTriggerInterval > 0 || key != "" {
				if rec.Resources == nil {
					rec.Resources = map[string]int64{}
				}
				if key != "" && policy.MinTriggerInterval > 0 {
					rec.Resources[key] = nowMs
				}
			}
			if policy.MaxPerMinute > 0 {
				rec.MinuteCount++
			}
			if policy.MaxPerDay > 0 {
				rec.DayCount++
			}
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return "", false, "", err
		}
		if exists {
			if _, err := s.guardrails.Update(k, data, entry.Revision()); err == nil {
				return slotID, true, "", nil
			} else if isCASConflict(err) {
				continue
			} else {
				return "", false, "", fmt.Errorf("update project guard %s: %w", project, err)
			}
		}
		if _, err := s.guardrails.Create(k, data); err == nil {
			return slotID, true, "", nil
		} else if isCASConflict(err) {
			continue
		} else {
			return "", false, "", fmt.Errorf("create project guard %s: %w", project, err)
		}
	}
	return "", false, "", fmt.Errorf("project guard %s: too much contention", project)
}

func (s *KVStore) ReleaseProjectGuard(project, slotID string) error {
	if s == nil || s.guardrails == nil || strings.TrimSpace(slotID) == "" {
		return nil
	}
	k := projectGuardKey(project)
	for attempt := 0; attempt < 20; attempt++ {
		entry, err := s.guardrails.Get(k)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get project guard %s: %w", project, err)
		}
		var rec ProjectGuardRecord
		if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return fmt.Errorf("decode project guard %s: %w", project, err)
		}
		if _, ok := rec.Slots[slotID]; !ok {
			return nil
		}
		delete(rec.Slots, slotID)
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := s.guardrails.Update(k, data, entry.Revision()); err == nil {
			return nil
		} else if isCASConflict(err) {
			continue
		} else {
			return fmt.Errorf("update project guard %s: %w", project, err)
		}
	}
	return fmt.Errorf("release project guard %s: too much contention", project)
}

func (s *KVStore) RecordProjectGuardSuccess(project string) error {
	if s == nil || s.guardrails == nil {
		return nil
	}
	k := projectGuardKey(project)
	for attempt := 0; attempt < 20; attempt++ {
		entry, err := s.guardrails.Get(k)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get project guard %s: %w", project, err)
		}
		var rec ProjectGuardRecord
		if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return fmt.Errorf("decode project guard %s: %w", project, err)
		}
		if rec.Failures == 0 && rec.CooldownUntil == 0 {
			return nil
		}
		rec.Failures = 0
		rec.CooldownUntil = 0
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := s.guardrails.Update(k, data, entry.Revision()); err == nil {
			return nil
		} else if isCASConflict(err) {
			continue
		} else {
			return fmt.Errorf("update project guard %s: %w", project, err)
		}
	}
	return fmt.Errorf("success project guard %s: too much contention", project)
}

func (s *KVStore) RecordProjectGuardFailure(project string, now time.Time, maxFailures int, cooldown time.Duration) (bool, error) {
	if s == nil || s.guardrails == nil || maxFailures <= 0 {
		return false, nil
	}
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}
	k := projectGuardKey(project)
	for attempt := 0; attempt < 20; attempt++ {
		var rec ProjectGuardRecord
		var entry nats.KeyValueEntry
		exists := true
		var err error
		entry, err = s.guardrails.Get(k)
		if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
			exists = false
			rec = ProjectGuardRecord{}
		} else if err != nil {
			return false, fmt.Errorf("get project guard %s: %w", project, err)
		} else if err := json.Unmarshal(entry.Value(), &rec); err != nil {
			return false, fmt.Errorf("decode project guard %s: %w", project, err)
		}
		rec.Failures++
		tripped := false
		if rec.Failures >= maxFailures {
			rec.Failures = 0
			rec.CooldownUntil = now.Add(cooldown).UnixMilli()
			tripped = true
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return false, err
		}
		if exists {
			if _, err := s.guardrails.Update(k, data, entry.Revision()); err == nil {
				return tripped, nil
			} else if isCASConflict(err) {
				continue
			} else {
				return false, fmt.Errorf("update project guard %s: %w", project, err)
			}
		}
		if _, err := s.guardrails.Create(k, data); err == nil {
			return tripped, nil
		} else if isCASConflict(err) {
			continue
		} else {
			return false, fmt.Errorf("create project guard %s: %w", project, err)
		}
	}
	return false, fmt.Errorf("failure project guard %s: too much contention", project)
}
