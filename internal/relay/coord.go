package relay

import (
	"sort"
	"sync"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

// Type aliases keep the relay API payloads shared with the worker and the
// control plane.
type (
	WorkerHeartbeat = state.WorkerHeartbeat
	WorkerStatus    = state.WorkerStatus
	HookEvent       = state.HookEvent
)

// Coord persists worker heartbeats and webhook audit events. The production
// implementation is *state.KVStore (JetStream KV); tests use memoryCoord.
type Coord interface {
	UpsertWorker(hb state.WorkerHeartbeat, remote string, ttl time.Duration, now time.Time) error
	MarkWorkerOffline(workerID string) error
	ListWorkers(now time.Time) ([]state.WorkerStatus, error)
	AddEvent(ev state.HookEvent) error
	ListEvents(limit int) ([]state.HookEvent, error)
	GetAgentByTokenHash(tokenHash string) (state.AgentRecord, bool, error)
}

const maxMemoryEvents = 500

type memoryCoord struct {
	mu      sync.Mutex
	workers map[string]*memoryWorker
	events  []state.HookEvent
	agents  map[string]state.AgentRecord // keyed by token hash
}

type memoryWorker struct {
	hb       state.WorkerHeartbeat
	lastSeen time.Time
	remote   string
	ttl      time.Duration
}

func newMemoryCoord() *memoryCoord {
	return &memoryCoord{workers: make(map[string]*memoryWorker), agents: make(map[string]state.AgentRecord)}
}

// putAgent registers an agent for tests in this package, mirroring the KV
// registry semantics where rotating a token replaces the record for a worker
// id and therefore invalidates its previous token hash.
func (m *memoryCoord) putAgent(rec state.AgentRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for hash, existing := range m.agents {
		if existing.WorkerID == rec.WorkerID {
			delete(m.agents, hash)
		}
	}
	m.agents[rec.TokenHash] = rec
}

func (m *memoryCoord) GetAgentByTokenHash(tokenHash string) (state.AgentRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tokenHash == "" {
		return state.AgentRecord{}, false, nil
	}
	rec, ok := m.agents[tokenHash]
	return rec, ok, nil
}

func (m *memoryCoord) UpsertWorker(hb state.WorkerHeartbeat, remote string, ttl time.Duration, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if hb.TS == "" {
		hb.TS = now.UTC().Format(time.RFC3339)
	}
	m.workers[hb.WorkerID] = &memoryWorker{hb: hb, lastSeen: now, remote: remote, ttl: ttl}
	return nil
}

func (m *memoryCoord) MarkWorkerOffline(workerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec := m.workers[workerID]; rec != nil {
		rec.hb.Offline = true
	}
	return nil
}

func (m *memoryCoord) ListWorkers(now time.Time) ([]state.WorkerStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.WorkerStatus, 0, len(m.workers))
	for _, rec := range m.workers {
		online := now.Sub(rec.lastSeen) <= rec.ttl && !rec.hb.Offline
		compatible := rec.hb.VersionStatus != version.StatusUnsupported
		if !compatible && !rec.hb.ObserveOnly {
			online = false
		}
		out = append(out, state.WorkerStatus{
			WorkerHeartbeat: rec.hb,
			Online:          online,
			Compatible:      compatible,
			Available:       online && compatible && !rec.hb.ObserveOnly,
			LastSeen:        rec.lastSeen.UTC().Format(time.RFC3339),
			RemoteAddr:      rec.remote,
			StaleAfterSecs:  int(rec.ttl.Seconds()),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkerID < out[j].WorkerID })
	return out, nil
}

func (m *memoryCoord) AddEvent(ev state.HookEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	if len(m.events) > maxMemoryEvents {
		m.events = append([]state.HookEvent(nil), m.events[len(m.events)-maxMemoryEvents:]...)
	}
	return nil
}

func (m *memoryCoord) ListEvents(limit int) ([]state.HookEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	if limit > maxMemoryEvents {
		limit = maxMemoryEvents
	}
	out := make([]state.HookEvent, 0, limit)
	for i := len(m.events) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.events[i])
	}
	return out, nil
}
