package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// Publisher is the minimal Core NATS abstraction used by the relay.
type Publisher interface {
	Publish(ctx context.Context, subject string, data []byte) error
}

const maxHookBodyBytes = 10 << 20 // 10 MiB

type dedupeCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	entries map[string]time.Time
}

func newDedupeCache(ttl time.Duration, max int) *dedupeCache {
	if max <= 0 {
		max = 10000
	}
	return &dedupeCache{ttl: ttl, max: max, entries: make(map[string]time.Time)}
}

func (d *dedupeCache) seen(delivery string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	exp, ok := d.entries[delivery]
	if !ok {
		return false
	}
	if now.Before(exp) {
		return true
	}
	delete(d.entries, delivery)
	return false
}

func (d *dedupeCache) mark(delivery string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.entries) >= d.max {
		for k, exp := range d.entries {
			if !now.Before(exp) {
				delete(d.entries, k)
			}
		}
		if len(d.entries) >= d.max {
			var oldestKey string
			var oldest time.Time
			first := true
			for k, exp := range d.entries {
				if first || exp.Before(oldest) {
					oldestKey, oldest, first = k, exp, false
				}
			}
			delete(d.entries, oldestKey)
		}
	}
	d.entries[delivery] = now.Add(d.ttl)
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}
