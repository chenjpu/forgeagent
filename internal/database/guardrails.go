package database

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/skudra-go/ant"

	"github.com/chenjpu/forgeagent/internal/state"
)

// Shared project-level guardrails backed by the relational database (decision
// 28). One project_guard_states row per project is locked for the whole
// admission transaction so rate/budget counters, concurrency slots and circuit
// breaker state stay atomic across workers and control-plane replicas.

func (s *Store) guardTx(ctx context.Context, fn func(tx *AppDB) error) error {
	return s.db.Tx[AppDB](ctx, fn, ant.Attempts(5))
}

func (s *Store) lockProjectGuardState(ctx context.Context, tx *AppDB, project string, now time.Time) (*ProjectGuardState, error) {
	created := &ProjectGuardState{ProjectID: project}
	created.CreatedAt = now
	created.UpdatedAt = now
	if _, _, err := tx.ProjectGuardStates.FirstOrCreate(ctx, created, ant.Eq(&ProjectGuardStates.ProjectID, project)); err != nil {
		return nil, fmt.Errorf("ensure project guard %s: %w", project, err)
	}
	// FirstOrCreate may return an existing row without locking it; re-read with
	// FOR UPDATE so concurrent admissions serialise on the same row.
	row, err := tx.ProjectGuardStates.Where(ant.Eq(&ProjectGuardStates.ProjectID, project)).ForUpdate().First(ctx)
	if err != nil {
		return nil, fmt.Errorf("lock project guard %s: %w", project, err)
	}
	return row, nil
}

// AdmitProjectGuard atomically checks the project-level policy and reserves a
// concurrency slot. It mirrors the KV backend's ProjectGuardStore semantics:
// a retry of an already-admitted delivery skips rate/budget accounting but
// still respects the circuit breaker and concurrency slots.
func (s *Store) AdmitProjectGuard(project, key, delivery string, policy state.ProjectGuardPolicy, now time.Time, slotTTL time.Duration) (string, bool, string, error) {
	now = now.UTC()
	if slotTTL <= 0 {
		slotTTL = 10 * time.Minute
	}
	ctx := context.Background()
	var (
		slotID  string
		allowed bool
		reason  string
	)
	err := s.guardTx(ctx, func(tx *AppDB) error {
		slotID, allowed, reason = "", false, ""
		row, err := s.lockProjectGuardState(ctx, tx, project, now)
		if err != nil {
			return err
		}
		nowMs := now.UnixMilli()
		// Prune expired slots and stale debounce/delivery markers (same cutoffs
		// as the KV backend).
		if _, err := tx.ProjectGuardSlots.Where(
			ant.Eq(&ProjectGuardSlots.ProjectID, project),
			ant.Lte(&ProjectGuardSlots.ExpiresAt, nowMs),
		).Delete(ctx); err != nil {
			return fmt.Errorf("prune project guard slots %s: %w", project, err)
		}
		if _, err := tx.ProjectGuardResources.Where(
			ant.Eq(&ProjectGuardResources.ProjectID, project),
			ant.Lt(&ProjectGuardResources.LastTriggeredAt, now.Add(-24*time.Hour).UnixMilli()),
		).Delete(ctx); err != nil {
			return fmt.Errorf("prune project guard resources %s: %w", project, err)
		}
		if _, err := tx.ProjectGuardDeliveries.Where(
			ant.Eq(&ProjectGuardDeliveries.ProjectID, project),
			ant.Lt(&ProjectGuardDeliveries.AdmittedAt, now.Add(-time.Hour).UnixMilli()),
		).Delete(ctx); err != nil {
			return fmt.Errorf("prune project guard deliveries %s: %w", project, err)
		}

		if row.CooldownUntil > nowMs {
			reason = "circuit_open"
			return nil
		}
		if row.CooldownUntil != 0 && row.CooldownUntil <= nowMs {
			row.CooldownUntil = 0
			row.Failures = 0
		}

		_, deliveryErr := tx.ProjectGuardDeliveries.Where(
			ant.Eq(&ProjectGuardDeliveries.ProjectID, project),
			ant.Eq(&ProjectGuardDeliveries.Delivery, delivery),
		).First(ctx)
		retry := deliveryErr == nil
		if deliveryErr != nil && !errors.Is(deliveryErr, ant.ErrNotFound) {
			return fmt.Errorf("load project guard delivery %s: %w", project, deliveryErr)
		}

		var resource *ProjectGuardResource
		if key != "" && policy.MinTriggerInterval > 0 {
			found, err := tx.ProjectGuardResources.Where(
				ant.Eq(&ProjectGuardResources.ProjectID, project),
				ant.Eq(&ProjectGuardResources.ResourceKey, key),
			).First(ctx)
			if err != nil && !errors.Is(err, ant.ErrNotFound) {
				return fmt.Errorf("load project guard resource %s: %w", project, err)
			}
			if err == nil {
				resource = found
			}
		}

		minute := now.Unix() / 60
		day := now.Format("2006-01-02")
		if !retry {
			if policy.MinTriggerInterval > 0 && resource != nil {
				if now.Sub(time.UnixMilli(resource.LastTriggeredAt)) < policy.MinTriggerInterval {
					reason = "resource_interval"
					return nil
				}
			}
			if row.MinuteWindow != minute {
				row.MinuteWindow = minute
				row.MinuteCount = 0
			}
			if policy.MaxPerMinute > 0 && row.MinuteCount >= policy.MaxPerMinute {
				reason = "minute_limit"
				return nil
			}
			if row.Day != day {
				row.Day = day
				row.DayCount = 0
			}
			if policy.MaxPerDay > 0 && row.DayCount >= policy.MaxPerDay {
				reason = "day_limit"
				return nil
			}
		}

		if policy.MaxConcurrent > 0 {
			count, err := tx.ProjectGuardSlots.Where(ant.Eq(&ProjectGuardSlots.ProjectID, project)).Count(ctx)
			if err != nil {
				return fmt.Errorf("count project guard slots %s: %w", project, err)
			}
			if count >= int64(policy.MaxConcurrent) {
				reason = "project_concurrency"
				return nil
			}
			slotID = delivery + ":" + strconv.FormatInt(now.UnixNano(), 10)
			slot := &ProjectGuardSlot{
				ProjectID: project, SlotID: slotID,
				ExpiresAt: now.Add(slotTTL).UnixMilli(),
			}
			slot.CreatedAt = now
			slot.UpdatedAt = now
			if err := tx.ProjectGuardSlots.Insert(ctx, slot); err != nil {
				return fmt.Errorf("reserve project guard slot %s: %w", project, err)
			}
		}

		if !retry {
			marker := &ProjectGuardDelivery{ProjectID: project, Delivery: delivery, AdmittedAt: nowMs}
			marker.CreatedAt = now
			marker.UpdatedAt = now
			if err := tx.ProjectGuardDeliveries.Insert(ctx, marker); err != nil {
				return fmt.Errorf("record project guard delivery %s: %w", project, err)
			}
			if policy.MinTriggerInterval > 0 && key != "" {
				if resource != nil {
					if _, err := tx.ProjectGuardResources.Where(ant.Eq(&ProjectGuardResources.ID, resource.ID)).Update(ctx,
						ant.Set(&ProjectGuardResources.LastTriggeredAt, nowMs),
					); err != nil {
						return fmt.Errorf("update project guard resource %s: %w", project, err)
					}
				} else {
					resource = &ProjectGuardResource{
						ProjectID: project, ResourceKey: key, LastTriggeredAt: nowMs,
					}
					resource.CreatedAt = now
					resource.UpdatedAt = now
					if err := tx.ProjectGuardResources.Insert(ctx, resource); err != nil {
						return fmt.Errorf("insert project guard resource %s: %w", project, err)
					}
				}
			}
			if policy.MaxPerMinute > 0 {
				row.MinuteCount++
			}
			if policy.MaxPerDay > 0 {
				row.DayCount++
			}
		}
		if _, err := tx.ProjectGuardStates.Where(ant.Eq(&ProjectGuardStates.ID, row.ID)).Update(ctx,
			ant.Set(&ProjectGuardStates.MinuteWindow, row.MinuteWindow),
			ant.Set(&ProjectGuardStates.MinuteCount, row.MinuteCount),
			ant.Set(&ProjectGuardStates.Day, row.Day),
			ant.Set(&ProjectGuardStates.DayCount, row.DayCount),
			ant.Set(&ProjectGuardStates.Failures, row.Failures),
			ant.Set(&ProjectGuardStates.CooldownUntil, row.CooldownUntil),
			ant.Set(&ProjectGuardStates.UpdatedAt, now),
		); err != nil {
			return fmt.Errorf("update project guard state %s: %w", project, err)
		}
		allowed = true
		return nil
	})
	if err != nil {
		return "", false, "", err
	}
	return slotID, allowed, reason, nil
}

// ReleaseProjectGuard frees a concurrency slot. It is a no-op when the slot
// was already released or expired.
func (s *Store) ReleaseProjectGuard(project, slotID string) error {
	if project == "" || slotID == "" {
		return nil
	}
	if _, err := s.db.ProjectGuardSlots.Where(
		ant.Eq(&ProjectGuardSlots.ProjectID, project),
		ant.Eq(&ProjectGuardSlots.SlotID, slotID),
	).Delete(context.Background()); err != nil {
		return fmt.Errorf("release project guard %s: %w", project, err)
	}
	return nil
}

// DeleteProjectGuard removes all shared guardrail state for a project.
func (s *Store) DeleteProjectGuard(project string) error {
	if project == "" {
		return nil
	}
	ctx := context.Background()
	return s.guardTx(ctx, func(tx *AppDB) error {
		if _, err := tx.ProjectGuardSlots.Where(ant.Eq(&ProjectGuardSlots.ProjectID, project)).Delete(ctx); err != nil {
			return fmt.Errorf("delete project guard slots %s: %w", project, err)
		}
		if _, err := tx.ProjectGuardResources.Where(ant.Eq(&ProjectGuardResources.ProjectID, project)).Delete(ctx); err != nil {
			return fmt.Errorf("delete project guard resources %s: %w", project, err)
		}
		if _, err := tx.ProjectGuardDeliveries.Where(ant.Eq(&ProjectGuardDeliveries.ProjectID, project)).Delete(ctx); err != nil {
			return fmt.Errorf("delete project guard deliveries %s: %w", project, err)
		}
		if _, err := tx.ProjectGuardStates.Where(ant.Eq(&ProjectGuardStates.ProjectID, project)).Delete(ctx); err != nil {
			return fmt.Errorf("delete project guard state %s: %w", project, err)
		}
		return nil
	})
}

// RecordProjectGuardSuccess clears the shared failure counter and cooldown.
func (s *Store) RecordProjectGuardSuccess(project string) error {
	if project == "" {
		return nil
	}
	ctx := context.Background()
	return s.guardTx(ctx, func(tx *AppDB) error {
		row, err := tx.ProjectGuardStates.Where(ant.Eq(&ProjectGuardStates.ProjectID, project)).ForUpdate().First(ctx)
		if errors.Is(err, ant.ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock project guard %s: %w", project, err)
		}
		if row.Failures == 0 && row.CooldownUntil == 0 {
			return nil
		}
		if _, err := tx.ProjectGuardStates.Where(ant.Eq(&ProjectGuardStates.ID, row.ID)).Update(ctx,
			ant.Set(&ProjectGuardStates.Failures, 0),
			ant.Set(&ProjectGuardStates.CooldownUntil, 0),
		); err != nil {
			return fmt.Errorf("reset project guard %s: %w", project, err)
		}
		return nil
	})
}

// RecordProjectGuardFailure increments the shared failure counter and opens the
// circuit breaker (resetting failures) when maxFailures is reached.
func (s *Store) RecordProjectGuardFailure(project string, now time.Time, maxFailures int, cooldown time.Duration) (bool, error) {
	if project == "" || maxFailures <= 0 {
		return false, nil
	}
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}
	now = now.UTC()
	ctx := context.Background()
	tripped := false
	err := s.guardTx(ctx, func(tx *AppDB) error {
		tripped = false
		row, err := s.lockProjectGuardState(ctx, tx, project, now)
		if err != nil {
			return err
		}
		row.Failures++
		if row.Failures >= maxFailures {
			row.Failures = 0
			row.CooldownUntil = now.Add(cooldown).UnixMilli()
			tripped = true
		}
		if _, err := tx.ProjectGuardStates.Where(ant.Eq(&ProjectGuardStates.ID, row.ID)).Update(ctx,
			ant.Set(&ProjectGuardStates.Failures, row.Failures),
			ant.Set(&ProjectGuardStates.CooldownUntil, row.CooldownUntil),
			ant.Set(&ProjectGuardStates.UpdatedAt, now),
		); err != nil {
			return fmt.Errorf("update project guard failure %s: %w", project, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return tripped, nil
}
