// Package scheduler provides per-resource serialization with pending-event
// coalescing and bounded retries. Different resources run concurrently.
package scheduler

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

// Handler processes one coalesced wake-up for a resource key.
type Handler func(ctx context.Context, b event.Event) error

// ResultFunc is invoked once when a submitted event reaches a terminal outcome:
// nil on success (or when it was coalesced into a newer wake-up for the same
// resource), or the final handler error after bounded attempts. Context
// cancellation is reported as ctx.Err().
type ResultFunc func(b event.Event, err error)

type pendingWork struct {
	event event.Event
	done  ResultFunc
}

type keyState struct {
	running bool
	pending *pendingWork
}

// Scheduler guarantees:
//   - at most one in-flight handler per resource key;
//   - different resources can run concurrently;
//   - events arriving while a key is busy are coalesced into one latest pending
//     wake-up (the resource is marked dirty and processed again afterwards).
type Scheduler struct {
	ctx          context.Context
	mu           sync.Mutex
	keys         map[string]*keyState
	handle       Handler
	logf         func(format string, args ...any)
	maxAttempts  int
	retryBackoff time.Duration
	wg           sync.WaitGroup
}

// NewScheduler creates a scheduler bound to ctx. logf may be nil.
func NewScheduler(ctx context.Context, handle Handler, logf func(string, ...any), maxAttempts int, retryBackoff time.Duration) *Scheduler {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Scheduler{
		ctx:          ctx,
		keys:         make(map[string]*keyState),
		handle:       handle,
		logf:         logf,
		maxAttempts:  maxAttempts,
		retryBackoff: retryBackoff,
	}
}

// Submit enqueues a event for its resource key.
func (s *Scheduler) Submit(b event.Event) { s.SubmitWithResult(b, nil) }

// SubmitWithResult enqueues a event and reports its terminal result. When a
// event arrives for a key that is already busy, it replaces the previous
// pending wake-up; the superseded callback is resolved with nil because the
// newer wake-up will evaluate the same authoritative resource state.
func (s *Scheduler) SubmitWithResult(b event.Event, done ResultFunc) {
	key := b.Key()
	work := pendingWork{event: b, done: done}
	s.mu.Lock()
	ks := s.keys[key]
	if ks == nil {
		ks = &keyState{}
		s.keys[key] = ks
	}
	if ks.running {
		displaced := ks.pending
		ks.pending = &work
		s.mu.Unlock()
		if displaced != nil {
			s.logf("scheduler: key=%s pending delivery=%s superseded by delivery=%s", key, displaced.event.Delivery, b.Delivery)
			if displaced.done != nil {
				displaced.done(displaced.event, nil)
			}
		} else {
			s.logf("scheduler: key=%s busy; pending coalesced to delivery=%s", key, b.Delivery)
		}
		return
	}
	ks.running = true
	s.wg.Add(1)
	s.mu.Unlock()
	go s.drain(key, work)
}

func (s *Scheduler) drain(key string, first pendingWork) {
	defer s.wg.Done()
	current := first
	attempts := 0
	for {
		if s.ctx.Err() != nil {
			s.cancelKey(key, &current)
			return
		}
		err := s.handle(s.ctx, current.event)
		var finalErr error
		if err == nil {
			attempts = 0
		} else {
			attempts++
			if s.ctx.Err() != nil {
				s.cancelKey(key, &current)
				return
			}
			if attempts < s.maxAttempts {
				s.logf("scheduler: key=%s delivery=%s failed (attempt %d/%d): %v; retrying in %s",
					key, current.event.Delivery, attempts, s.maxAttempts, err, s.retryBackoff)
				if !sleepCtx(s.ctx, s.retryBackoff) {
					s.cancelKey(key, &current)
					return
				}
				continue
			}
			s.logf("scheduler: key=%s delivery=%s failed permanently after %d attempts: %v",
				key, current.event.Delivery, attempts, err)
			finalErr = err
		}
		if current.done != nil {
			done := current.done
			current.done = nil
			done(current.event, finalErr)
		}

		s.mu.Lock()
		ks := s.keys[key]
		if ks != nil && ks.pending != nil {
			current = *ks.pending
			ks.pending = nil
			attempts = 0
			s.mu.Unlock()
			s.logf("scheduler: key=%s draining pending delivery=%s", key, current.event.Delivery)
			continue
		}
		if ks != nil {
			ks.running = false
		}
		s.mu.Unlock()
		return
	}
}

// cancelKey resolves the active and pending callbacks with the scheduler
// context error when the loop is shutting down.
func (s *Scheduler) cancelKey(key string, current *pendingWork) {
	s.mu.Lock()
	ks := s.keys[key]
	var pending *pendingWork
	if ks != nil {
		pending = ks.pending
		ks.pending = nil
		ks.running = false
	}
	s.mu.Unlock()
	err := s.ctx.Err()
	if err == nil {
		err = context.Canceled
	}
	if current != nil && current.done != nil {
		done := current.done
		current.done = nil
		done(current.event, err)
	}
	if pending != nil && pending.done != nil {
		pending.done(pending.event, err)
	}
}

// Wait blocks until all in-flight and pending work has drained.
func (s *Scheduler) Wait() {
	s.wg.Wait()
}

// ActiveKeys returns the sorted resource keys currently being processed.
func (s *Scheduler) ActiveKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.keys))
	for key, ks := range s.keys {
		if ks != nil && ks.running {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
