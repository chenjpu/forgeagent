package state

import (
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

// Store is the durable worker state backend. The production backend is the
// Core NATS JetStream KV implementation (OpenKV); FileAdapter wraps the legacy
// file-backed store used by tests and as an explicit opt-in fallback.
type Store interface {
	Resource(key string) (ResourceState, bool, error)
	PutResource(key string, rec ResourceState) error
	AddPending(b event.Event) (PendingEvent, error)
	PendingAll() ([]PendingEvent, error)
	PendingByKey() (map[string][]PendingEvent, error)
	ClearPendingUpTo(key, delivery string) error
	IsProcessed(delivery string) (bool, error)
	MarkProcessed(delivery string) error
	Resources() (map[string]ResourceState, error)
	ResetSession(key string) error
	AddReply(rec ReplyRecord) error
}

// ReplyRecord is an audit entry for a reply posted back to Gitea. It is shown
// in the control plane and stored with a bounded TTL in KV.
type ReplyRecord struct {
	Time      string `json:"time"`
	WorkerID  string `json:"worker_id,omitempty"`
	Project   string `json:"project"`
	Key       string `json:"key"`
	Domain    string `json:"domain,omitempty"`
	Number    int    `json:"number,omitempty"`
	Delivery  string `json:"delivery"`
	SessionID string `json:"session_id"`
	// CommentID is the Gitea comment created or edited in place for this reply.
	CommentID int64 `json:"comment_id,omitempty"`
	// ReplayOf records the original delivery when a manual replay updated an
	// existing bot reply comment instead of creating a new one.
	ReplayOf string `json:"replay_of,omitempty"`
	// TriggerCommentID is the Gitea comment that triggered this reply when
	// known (metadata only). Reconcile replies carry the latest missed human
	// comment ID so synthetic history records can link back to it.
	TriggerCommentID int64  `json:"trigger_comment_id,omitempty"`
	Bytes            int    `json:"bytes"`
	Excerpt          string `json:"excerpt,omitempty"`
}

// WorkerHeartbeat is posted by workers to relay /api/workers/heartbeat.
type WorkerHeartbeat struct {
	WorkerID        string         `json:"worker_id"`
	Hostname        string         `json:"hostname,omitempty"`
	Version         string         `json:"version,omitempty"`
	Projects        []string       `json:"projects,omitempty"`
	ActiveProjects  []string       `json:"active_projects,omitempty"`
	StartedAt       string         `json:"started_at,omitempty"`
	IntervalSeconds int            `json:"interval_seconds,omitempty"`
	TS              string         `json:"ts,omitempty"`
	Summary         *WorkerSummary `json:"summary,omitempty"`
	// Version compatibility fields are filled by relay/control before the
	// heartbeat snapshot is persisted; workers send only Version.
	VersionStatus    string `json:"version_status,omitempty"`
	VersionWarning   string `json:"version_warning,omitempty"`
	ServerVersion    string `json:"server_version,omitempty"`
	MinWorkerVersion string `json:"min_worker_version,omitempty"`
	// ObserveOnly is set by a version-incompatible worker that stays alive in
	// degraded mode: it keeps sending heartbeats but does not connect NATS,
	// subscribe events, hold project leases or process tasks.
	ObserveOnly bool `json:"observe_only,omitempty"`
	// Offline is set on graceful shutdown via POST /api/workers/offline so the
	// console shows offline immediately instead of waiting for heartbeat TTL.
	// A subsequent heartbeat overwrites it back to false.
	Offline bool `json:"offline,omitempty"`
}

// SessionSummary is a compact view of a per-resource OpenCode session.
type SessionSummary struct {
	Key           string `json:"key"`
	Domain        string `json:"domain,omitempty"`
	Number        int    `json:"number,omitempty"`
	SessionID     string `json:"session_id"`
	Title         string `json:"title,omitempty"`
	Deliveries    int    `json:"deliveries"`
	LastCommentID int64  `json:"last_comment_id"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// PendingSummary summarises the durable pending outbox for one resource.
type PendingSummary struct {
	Key        string   `json:"key"`
	Count      int      `json:"count"`
	Deliveries []string `json:"deliveries,omitempty"`
}

// WorkerError is one recent processing failure reported by a worker for
// console diagnostics. It is bounded and kept in worker memory.
type WorkerError struct {
	Key      string `json:"key"`
	Delivery string `json:"delivery"`
	Kind     string `json:"kind,omitempty"`
	Action   string `json:"action,omitempty"`
	Error    string `json:"error"`
	At       string `json:"at"`
}

// WorkerSummary is reported with each heartbeat for the control plane.
type WorkerSummary struct {
	Sessions     []SessionSummary `json:"sessions,omitempty"`
	Pending      []PendingSummary `json:"pending,omitempty"`
	PendingTotal int              `json:"pending_total"`
	// Processing is the number of resource keys currently executing a turn.
	// Nil means an older worker did not report processing state.
	Processing             *int          `json:"processing,omitempty"`
	ProcessingKeys         []string      `json:"processing_keys,omitempty"`
	LastReconcileAt        string        `json:"last_reconcile_at,omitempty"`
	LastReconcileChecked   int           `json:"last_reconcile_checked"`
	LastReconcileSubmitted int           `json:"last_reconcile_submitted"`
	RecentErrors           []WorkerError `json:"recent_errors,omitempty"`
}

// WorkerRecord is what is persisted per worker id in KV.
type WorkerRecord struct {
	Heartbeat  WorkerHeartbeat `json:"heartbeat"`
	LastSeen   string          `json:"last_seen"`
	RemoteAddr string          `json:"remote_addr,omitempty"`
	TTLSeconds int             `json:"ttl_seconds"`
}

// WorkerStatus is returned by GET /api/workers and the control API.
type WorkerStatus struct {
	WorkerHeartbeat
	Online bool `json:"online"`
	// Compatible is false only when version_status is unsupported; Available
	// is true when the worker is online, not manually disabled, and compatible.
	Compatible     bool   `json:"compatible"`
	Available      bool   `json:"available"`
	LastSeen       string `json:"last_seen"`
	RemoteAddr     string `json:"remote_addr,omitempty"`
	StaleAfterSecs int    `json:"stale_after_seconds"`
}

// HookEvent is an audit entry for one webhook request handled by the relay.
type HookEvent struct {
	Time     string `json:"time"`
	Project  string `json:"project"`
	Delivery string `json:"delivery,omitempty"`
	Event    string `json:"event,omitempty"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Subject  string `json:"subject,omitempty"`
	Actor    string `json:"actor,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Action   string `json:"action,omitempty"`
	Domain   string `json:"domain,omitempty"`
	Number   int    `json:"number,omitempty"`
	URL      string `json:"url,omitempty"`
	// WorkerState and WorkerError* are computed when listing events for the
	// console and are not persisted with the audit entry.
	WorkerState       string `json:"worker_state,omitempty"`
	WorkerError       string `json:"worker_error,omitempty"`
	WorkerErrorAt     string `json:"worker_error_at,omitempty"`
	WorkerErrorSource string `json:"worker_error_source,omitempty"`
	ProcessingState   string `json:"processing_state,omitempty"`
	// WorkerID is computed when listing events: the virtual employee that
	// processed (or is currently handling) this delivery.
	WorkerID string `json:"worker_id,omitempty"`
	// ReplayOf records the root delivery for manual replay audit entries so
	// the history projector can fold the replay attempt into its root record.
	ReplayOf string `json:"replay_of,omitempty"`
}

// FileAdapter makes the file-backed FileStore satisfy Store. KV is the
// production backend; this adapter keeps tests and the opt-in file fallback on
// the same interface.
type FileAdapter struct {
	F *FileStore
}

// NewFileStore wraps a FileStore as a Store.
func NewFileStore(f *FileStore) Store {
	if f == nil {
		f = &FileStore{state: diskState{Resources: map[string]*ResourceState{}, Pending: map[string][]PendingEvent{}}}
	}
	return FileAdapter{F: f}
}

func (a FileAdapter) Resource(key string) (ResourceState, bool, error) {
	rec, ok := a.F.Resource(key)
	return rec, ok, nil
}

func (a FileAdapter) PutResource(key string, rec ResourceState) error {
	return a.F.PutResource(key, rec)
}

func (a FileAdapter) AddPending(b event.Event) (PendingEvent, error) {
	return a.F.AddPending(b)
}

func (a FileAdapter) PendingAll() ([]PendingEvent, error) {
	return a.F.PendingAll(), nil
}

func (a FileAdapter) PendingByKey() (map[string][]PendingEvent, error) {
	return a.F.PendingByKey(), nil
}

func (a FileAdapter) ClearPendingUpTo(key, delivery string) error {
	return a.F.ClearPendingUpTo(key, delivery)
}

func (a FileAdapter) IsProcessed(delivery string) (bool, error) {
	return a.F.IsProcessed(delivery), nil
}

func (a FileAdapter) MarkProcessed(delivery string) error {
	return a.F.MarkProcessed(delivery)
}

func (a FileAdapter) MarkProcessedBy(delivery, workerID string) error {
	return a.F.MarkProcessedBy(delivery, workerID)
}

func (a FileAdapter) MarkProcessedByReason(delivery, workerID, reason string) error {
	return a.F.MarkProcessedByReason(delivery, workerID, reason)
}

func (a FileAdapter) MarkProcessedResult(rec ProcessedDelivery) error {
	return a.F.MarkProcessedResult(rec)
}

func (a FileAdapter) GetProcessedDelivery(delivery string) (ProcessedDelivery, bool, error) {
	rec, ok := a.F.GetProcessedDelivery(delivery)
	return rec, ok, nil
}

func (a FileAdapter) Resources() (map[string]ResourceState, error) {
	return a.F.Resources(), nil
}

func (a FileAdapter) ResetSession(key string) error {
	return a.F.ResetSession(key)
}

func (a FileAdapter) AddReply(ReplyRecord) error {
	return nil
}

// Resources returns a snapshot of all resource states.
func (s *FileStore) Resources() map[string]ResourceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]ResourceState, len(s.state.Resources))
	for k, rec := range s.state.Resources {
		if rec != nil {
			out[k] = *rec
		}
	}
	return out
}

// PendingByKey returns pending events grouped by resource key.
func (s *FileStore) PendingByKey() map[string][]PendingEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]PendingEvent, len(s.state.Pending))
	for k, list := range s.state.Pending {
		out[k] = append([]PendingEvent(nil), list...)
	}
	return out
}

// ResetSession clears the OpenCode session mapping for a resource while
// keeping its comment cursor and delivery count.
func (s *FileStore) ResetSession(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.state.Resources[key]
	if !ok || rec == nil {
		return nil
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
	return s.saveLocked()
}
