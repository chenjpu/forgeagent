package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/chenjpu/forgeagent/internal/settings"
)

// PlatformConfigKey is the single key in the <prefix>_config bucket holding
// the shared platform document.
const PlatformConfigKey = "platform"

// LoadPlatformConfig reads the shared platform document from KV.
func (s *KVStore) LoadPlatformConfig() (settings.Document, bool, error) {
	entry, err := s.config.Get(PlatformConfigKey)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return settings.Document{}, false, nil
	}
	if err != nil {
		return settings.Document{}, false, fmt.Errorf("kv get platform config: %w", err)
	}
	var doc settings.Document
	if err := json.Unmarshal(entry.Value(), &doc); err != nil {
		return settings.Document{}, false, fmt.Errorf("decode platform config: %w", err)
	}
	return doc, true, nil
}

// SavePlatformConfig writes the shared platform document with optimistic
// concurrency (CAS on the current KV revision) and increments Revision.
func (s *KVStore) SavePlatformConfig(doc settings.Document) (settings.Document, error) {
	for attempt := 0; attempt < 16; attempt++ {
		var rev uint64
		entry, err := s.config.Get(PlatformConfigKey)
		switch {
		case err == nil:
			rev = entry.Revision()
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, nats.ErrKeyDeleted):
			rev = 0
		default:
			return doc, fmt.Errorf("kv get platform config: %w", err)
		}
		doc.Revision = int64(rev) + 1
		doc.UpdatedAt = s.now().UTC().Format(time.RFC3339)
		data, err := json.Marshal(doc)
		if err != nil {
			return doc, err
		}
		if rev == 0 {
			_, err = s.config.Create(PlatformConfigKey, data)
		} else {
			_, err = s.config.Update(PlatformConfigKey, data, rev)
		}
		if err == nil {
			return doc, nil
		}
		if isCASConflict(err) {
			continue
		}
		return doc, fmt.Errorf("kv save platform config: %w", err)
	}
	return doc, errors.New("kv save platform config: too much contention")
}

// WatchPlatformConfig invokes cb for the current document (if any) and every
// subsequent change until ctx is canceled. It returns once the watcher is set
// up; callbacks run on a background goroutine.
func (s *KVStore) WatchPlatformConfig(ctx context.Context, cb func(settings.Document)) error {
	w, err := s.config.Watch(PlatformConfigKey)
	if err != nil {
		return fmt.Errorf("kv watch platform config: %w", err)
	}
	go func() {
		defer w.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case entry, ok := <-w.Updates():
				if !ok {
					return
				}
				if entry == nil {
					continue
				}
				op := entry.Operation()
				if op == nats.KeyValueDelete || op == nats.KeyValuePurge {
					continue
				}
				var doc settings.Document
				if err := json.Unmarshal(entry.Value(), &doc); err != nil {
					continue
				}
				cb(doc)
			}
		}
	}()
	return nil
}
