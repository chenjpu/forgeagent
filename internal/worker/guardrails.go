package worker

import (
	"context"
	"sync"
	"time"
)

// guardrails is the per-worker runtime guard that limits trigger rate,
// per-resource debounce, concurrent OpenCode turns, daily turn budget and
// consecutive failures (circuit breaker with project cooldown).
type guardrails struct {
	cfg guardrailsSettings
	now func() time.Time

	mu         sync.Mutex
	projects   map[string]*projectGuardState
	resources  map[string]time.Time
	deliveries map[string]time.Time
	sem        chan struct{}
}

type projectGuardState struct {
	minuteStart   time.Time
	minuteCount   int
	day           string
	dayCount      int
	failures      int
	cooldownUntil time.Time
}

func newGuardrails(cfg guardrailsSettings, now func() time.Time) *guardrails {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	g := &guardrails{
		cfg:        cfg,
		now:        now,
		projects:   make(map[string]*projectGuardState),
		resources:  make(map[string]time.Time),
		deliveries: make(map[string]time.Time),
	}
	if !cfg.disable && cfg.maxConcurrent > 0 {
		g.sem = make(chan struct{}, cfg.maxConcurrent)
	}
	return g
}

func (g *guardrails) enabled() bool {
	if g == nil || g.cfg.disable {
		return false
	}
	return g.cfg.maxConcurrent > 0 || g.cfg.minTriggerInterval > 0 ||
		g.cfg.maxPerMinute > 0 || g.cfg.maxPerDay > 0 ||
		g.cfg.maxFailures > 0 || g.cfg.cooldown > 0
}

// admit checks whether a triggered delivery may consume a model turn. A
// delivery retry for the same delivery id is allowed to retry (unless the
// circuit is open) without charging the rate/budget counters again.
func (g *guardrails) admit(project, key, delivery string, now time.Time) (bool, string) {
	if !g.enabled() {
		return true, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneLocked(now)
	st := g.projects[project]
	if st == nil {
		st = &projectGuardState{}
		g.projects[project] = st
	}
	if !st.cooldownUntil.IsZero() {
		if now.Before(st.cooldownUntil) {
			return false, "circuit_open"
		}
		st.cooldownUntil = time.Time{}
		st.failures = 0
	}
	deliveryKey := project + "\x00" + delivery
	if _, retry := g.deliveries[deliveryKey]; retry {
		return true, "retry"
	}
	if g.cfg.minTriggerInterval > 0 {
		if last, ok := g.resources[key]; ok && now.Sub(last) < g.cfg.minTriggerInterval {
			return false, "resource_interval"
		}
	}
	if g.cfg.maxPerMinute > 0 {
		if st.minuteStart.IsZero() || now.Sub(st.minuteStart) >= time.Minute {
			st.minuteStart = now
			st.minuteCount = 0
		}
		if st.minuteCount >= g.cfg.maxPerMinute {
			return false, "minute_limit"
		}
	}
	if g.cfg.maxPerDay > 0 {
		day := now.UTC().Format("2006-01-02")
		if st.day != day {
			st.day = day
			st.dayCount = 0
		}
		if st.dayCount >= g.cfg.maxPerDay {
			return false, "day_limit"
		}
	}
	g.deliveries[deliveryKey] = now
	if g.cfg.minTriggerInterval > 0 {
		g.resources[key] = now
	}
	if g.cfg.maxPerMinute > 0 {
		st.minuteCount++
	}
	if g.cfg.maxPerDay > 0 {
		st.dayCount++
	}
	return true, ""
}

func (g *guardrails) pruneLocked(now time.Time) {
	if len(g.deliveries) < 512 && len(g.resources) < 4096 {
		return
	}
	cutoff := now.Add(-time.Hour)
	for d, t := range g.deliveries {
		if t.Before(cutoff) {
			delete(g.deliveries, d)
		}
	}
	resourceCutoff := now.Add(-24 * time.Hour)
	for k, t := range g.resources {
		if t.Before(resourceCutoff) {
			delete(g.resources, k)
		}
	}
}

func (g *guardrails) acquire(ctx context.Context) error {
	if !g.enabled() || g.sem == nil {
		return nil
	}
	select {
	case g.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *guardrails) release() {
	if g == nil || g.sem == nil {
		return
	}
	select {
	case <-g.sem:
	default:
	}
}

func (g *guardrails) recordSuccess(project string) {
	if !g.enabled() {
		return
	}
	g.mu.Lock()
	if st := g.projects[project]; st != nil {
		st.failures = 0
		st.cooldownUntil = time.Time{}
	}
	g.mu.Unlock()
}

func (g *guardrails) recordFailure(project string, now time.Time) (bool, time.Duration) {
	if !g.enabled() || g.cfg.maxFailures <= 0 {
		return false, 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.projects[project]
	if st == nil {
		st = &projectGuardState{}
		g.projects[project] = st
	}
	st.failures++
	if st.failures < g.cfg.maxFailures {
		return false, 0
	}
	cooldown := g.cfg.cooldown
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}
	st.failures = 0
	st.cooldownUntil = now.Add(cooldown)
	return true, cooldown
}
