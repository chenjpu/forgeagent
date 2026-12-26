package worker

import (
	"context"
	"testing"
	"time"
)

func TestGuardrailsRateLimitsAndRetryExemption(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	now := t0
	g := newGuardrails(guardrailsSettings{
		maxConcurrent:      1,
		minTriggerInterval: 30 * time.Second,
		maxPerMinute:       2,
		maxPerDay:          10,
		maxFailures:        3,
		cooldown:           time.Minute,
	}, func() time.Time { return now })

	ok, reason := g.admit("demo", "gitea/demo/issue/1", "d-1", now)
	if !ok || reason != "" {
		t.Fatalf("first admit = %v %q", ok, reason)
	}
	// Retry of the same delivery is allowed without charging counters.
	ok, reason = g.admit("demo", "gitea/demo/issue/1", "d-1", now.Add(time.Second))
	if !ok || reason != "retry" {
		t.Fatalf("retry admit = %v %q", ok, reason)
	}
	// Same resource inside debounce window is blocked for a new delivery.
	ok, reason = g.admit("demo", "gitea/demo/issue/1", "d-2", now.Add(time.Second))
	if ok || reason != "resource_interval" {
		t.Fatalf("interval admit = %v %q", ok, reason)
	}
	// Another resource is allowed (second trigger this minute); a third in the
	// same minute hits the limit.
	ok, reason = g.admit("demo", "gitea/demo/issue/2", "d-3", now.Add(31*time.Second))
	if !ok {
		t.Fatalf("second resource = %v %q", ok, reason)
	}
	ok, reason = g.admit("demo", "gitea/demo/issue/3", "d-4", now.Add(32*time.Second))
	if ok || reason != "minute_limit" {
		t.Fatalf("minute limit = %v %q", ok, reason)
	}
	// Next minute window resets.
	ok, reason = g.admit("demo", "gitea/demo/issue/3", "d-5", now.Add(62*time.Second))
	if !ok {
		t.Fatalf("next minute = %v %q", ok, reason)
	}
}

func TestGuardrailsCircuitBreakerAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	g := newGuardrails(guardrailsSettings{maxConcurrent: 1, maxFailures: 3, cooldown: time.Minute, maxPerMinute: 100, maxPerDay: 100}, func() time.Time { return now })
	for i := 0; i < 2; i++ {
		if tripped, _ := g.recordFailure("demo", now); tripped {
			t.Fatal("circuit tripped too early")
		}
	}
	if tripped, cd := g.recordFailure("demo", now); !tripped || cd != time.Minute {
		t.Fatalf("tripped=%v cooldown=%s", tripped, cd)
	}
	if ok, reason := g.admit("demo", "k", "d-1", now.Add(time.Second)); ok || reason != "circuit_open" {
		t.Fatalf("open circuit admit = %v %q", ok, reason)
	}
	// After cooldown expires another project is unaffected and demo resumes.
	if ok, _ := g.admit("other", "k2", "d-2", now.Add(time.Second)); !ok {
		t.Fatal("other project should not be affected")
	}
	if ok, reason := g.admit("demo", "k3", "d-3", now.Add(2*time.Minute)); !ok {
		t.Fatalf("after cooldown admit = %v %q", ok, reason)
	}
	g.recordSuccess("demo")
}

func TestGuardrailsMergeAndHotUpdate(t *testing.T) {
	local := guardrailsSettings{
		maxConcurrent: 4, minTriggerInterval: 10 * time.Second, maxPerMinute: 100,
		maxPerDay: 1000, maxFailures: 8, cooldown: 5 * time.Minute,
	}
	agent := guardrailsSettings{
		maxConcurrent: 2, minTriggerInterval: 30 * time.Second, maxPerMinute: 20,
		maxPerDay: 200, maxFailures: 3, cooldown: 10 * time.Minute,
	}
	eff := mergeGuardrails(local, agent)
	if eff.maxConcurrent != 2 || eff.minTriggerInterval != 30*time.Second || eff.maxPerMinute != 20 ||
		eff.maxPerDay != 200 || eff.maxFailures != 3 || eff.cooldown != 10*time.Minute {
		t.Fatalf("merged guardrails = %+v", eff)
	}
	// Agent profile cannot loosen local hard ceiling.
	loose := guardrailsSettings{
		maxConcurrent: 8, minTriggerInterval: 5 * time.Second, maxPerMinute: 500,
		maxPerDay: 5000, maxFailures: 20, cooldown: time.Minute,
	}
	eff = mergeGuardrails(local, loose)
	if eff.maxConcurrent != 4 || eff.minTriggerInterval != 10*time.Second || eff.maxPerMinute != 100 ||
		eff.maxPerDay != 1000 || eff.maxFailures != 8 || eff.cooldown != 5*time.Minute {
		t.Fatalf("local ceiling should win: %+v", eff)
	}
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	g := newGuardrails(eff, func() time.Time { return now })
	if tripped, _ := g.recordFailure("demo", now); tripped {
		t.Fatal("circuit tripped too early")
	}
	g.update(guardrailsSettings{maxConcurrent: 1, minTriggerInterval: time.Minute, maxPerMinute: 1, maxPerDay: 1, maxFailures: 1, cooldown: time.Minute})
	if ok, _ := g.admit("demo", "k", "d-1", now); !ok {
		t.Fatal("update should reset cooldown/failure state")
	}
	ctx := context.Background()
	if err := g.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	g.update(guardrailsSettings{maxConcurrent: 2})
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := g.acquire(waitCtx); err != nil {
		t.Fatalf("limit increase should allow second concurrent turn: %v", err)
	}
	g.release()
	g.release()
}

func TestGuardrailsConcurrencyLimit(t *testing.T) {
	g := newGuardrails(guardrailsSettings{maxConcurrent: 1, maxFailures: 1}, func() time.Time { return time.Now() })
	ctx := context.Background()
	if err := g.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := g.acquire(waitCtx); err == nil {
		t.Fatal("second concurrent acquire should block until released")
	}
	g.release()
	if err := g.acquire(ctx); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	g.release()
}
