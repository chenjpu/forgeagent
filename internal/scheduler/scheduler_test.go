package scheduler

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

func testEvent(delivery string, number int) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: "demo", Domain: event.DomainIssue, Number: number,
		Kind: "comment", Action: "created",
	}
}

func waitStarted(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case got := <-ch:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for start %q", want)
		}
	}
}

func TestSchedulerActiveKeys(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s := NewScheduler(ctx, func(_ context.Context, _ event.Event) error {
		once.Do(func() { close(started) })
		<-release
		return nil
	}, nil, 1, 0)
	if keys := s.ActiveKeys(); len(keys) != 0 {
		t.Fatalf("initial active keys = %v", keys)
	}
	s.Submit(testEvent("active-1", 1))
	<-started
	keys := s.ActiveKeys()
	if len(keys) != 1 || keys[0] != "gitea/demo/issue/1" {
		t.Fatalf("active keys while running = %v", keys)
	}
	close(release)
	s.Wait()
	if keys := s.ActiveKeys(); len(keys) != 0 {
		t.Fatalf("active keys after drain = %v", keys)
	}
}

func TestSchedulerPerKeySerialCoalesceAndParallel(t *testing.T) {
	ctx := context.Background()
	started := make(chan string, 32)
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	calls := map[string][]string{}

	handle := func(_ context.Context, b event.Event) error {
		key := b.Key()
		mu.Lock()
		calls[key] = append(calls[key], b.Delivery)
		mu.Unlock()
		started <- key + "|" + b.Delivery
		if b.Delivery == "d1" {
			<-releaseFirst
		}
		return nil
	}
	s := NewScheduler(ctx, handle, t.Logf, 1, 0)

	s.Submit(testEvent("d1", 165))
	waitStarted(t, started, "gitea/demo/issue/165|d1")

	// Two events while #165 is busy: serialized and coalesced to the latest.
	s.Submit(testEvent("d2", 165))
	s.Submit(testEvent("d3", 165))

	// A different issue runs immediately, proving per-key parallelism.
	s.Submit(testEvent("p1", 166))
	waitStarted(t, started, "gitea/demo/issue/166|p1")

	close(releaseFirst)
	s.Wait()

	mu.Lock()
	defer mu.Unlock()
	if got := len(calls["gitea/demo/issue/165"]); got != 2 {
		t.Fatalf("issue 165 ran %d times, want 2: %v", got, calls["gitea/demo/issue/165"])
	}
	if calls["gitea/demo/issue/165"][1] != "d3" {
		t.Fatalf("second issue 165 delivery = %q, want d3", calls["gitea/demo/issue/165"][1])
	}
	if len(calls["gitea/demo/issue/166"]) != 1 {
		t.Fatalf("issue 166 calls = %v", calls["gitea/demo/issue/166"])
	}
}

func TestSchedulerRetriesTransientFailure(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	handle := func(_ context.Context, _ event.Event) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts == 1 {
			return errors.New("transient")
		}
		return nil
	}
	s := NewScheduler(context.Background(), handle, t.Logf, 2, time.Millisecond)
	s.Submit(testEvent("retry-1", 200))
	s.Wait()
	mu.Lock()
	defer mu.Unlock()
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func TestSchedulerGivesUpAfterMaxAttempts(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	handle := func(_ context.Context, _ event.Event) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		return errors.New("always fails")
	}
	s := NewScheduler(context.Background(), handle, t.Logf, 3, 0)
	s.Submit(testEvent("fail-1", 201))
	s.Wait()
	mu.Lock()
	defer mu.Unlock()
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

type doneResult struct {
	delivery string
	err      error
}

func collectDone(t *testing.T, ch <-chan doneResult, want int) map[string]doneResult {
	t.Helper()
	out := make(map[string]doneResult, want)
	timeout := time.After(2 * time.Second)
	for len(out) < want {
		select {
		case r := <-ch:
			if r.delivery == "" {
				t.Fatalf("unexpected empty done result: %+v", r)
			}
			out[r.delivery] = r
		case <-timeout:
			t.Fatalf("timed out waiting for %d callbacks, got %v", want, out)
		}
	}
	return out
}

func TestSchedulerSubmitWithResultSuccessAndFailure(t *testing.T) {
	results := make(chan doneResult, 8)
	handle := func(_ context.Context, b event.Event) error {
		if b.Delivery == "bad" {
			return errors.New("boom")
		}
		return nil
	}
	s := NewScheduler(context.Background(), handle, t.Logf, 1, 0)
	done := func(b event.Event, err error) { results <- doneResult{delivery: b.Delivery, err: err} }
	s.SubmitWithResult(testEvent("ok", 300), done)
	s.SubmitWithResult(testEvent("bad", 301), done)
	s.Wait()

	got := collectDone(t, results, 2)
	if r := got["ok"]; r.err != nil {
		t.Fatalf("ok result = %+v, want nil error", r)
	}
	if r := got["bad"]; r.err == nil || !strings.Contains(r.err.Error(), "boom") {
		t.Fatalf("bad result = %+v, want boom", r)
	}
}

func TestSchedulerPendingReplacementResolvesDisplacedCallback(t *testing.T) {
	ctx := context.Background()
	results := make(chan doneResult, 8)
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	handle := func(_ context.Context, b event.Event) error {
		started <- struct{}{}
		if b.Delivery == "a1" {
			<-release
		}
		return nil
	}
	done := func(b event.Event, err error) { results <- doneResult{delivery: b.Delivery, err: err} }
	s := NewScheduler(ctx, handle, t.Logf, 1, 0)

	s.SubmitWithResult(testEvent("a1", 400), done)
	<-started
	// While a1 runs, a2 becomes pending and is then superseded by a3.
	s.SubmitWithResult(testEvent("a2", 400), done)
	s.SubmitWithResult(testEvent("a3", 400), done)

	// The displaced pending callback is resolved immediately with nil so its
	// JetStream delivery can be acknowledged.
	select {
	case r := <-results:
		if r.delivery != "a2" || r.err != nil {
			t.Fatalf("displaced callback = %+v, want a2/nil", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for displaced pending callback")
	}
	close(release)
	s.Wait()
	got := collectDone(t, results, 2)
	if r, ok := got["a1"]; !ok || r.err != nil {
		t.Fatalf("a1 result = %+v", r)
	}
	if r, ok := got["a3"]; !ok || r.err != nil {
		t.Fatalf("a3 result = %+v", r)
	}
	if _, ok := got["a2"]; ok {
		t.Fatal("a2 callback fired more than once")
	}
}

func TestSchedulerCancellationNotifiesActiveAndPending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	results := make(chan doneResult, 8)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	handle := func(hctx context.Context, b event.Event) error {
		started <- struct{}{}
		<-release
		return hctx.Err()
	}
	done := func(b event.Event, err error) { results <- doneResult{delivery: b.Delivery, err: err} }
	s := NewScheduler(ctx, handle, t.Logf, 1, 0)

	s.SubmitWithResult(testEvent("c1", 500), done)
	<-started
	s.SubmitWithResult(testEvent("c2", 500), done)
	cancel()
	close(release)
	s.Wait()

	got := collectDone(t, results, 2)
	for _, id := range []string{"c1", "c2"} {
		r, ok := got[id]
		if !ok || !errors.Is(r.err, context.Canceled) {
			t.Fatalf("%s result = %+v (ok=%v), want context.Canceled", id, r, ok)
		}
	}
}
