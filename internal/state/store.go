// Package state persists worker state: OpenCode session mappings, per-resource
// comment cursors, a durable pending-event outbox and a bounded set of recently
// processed delivery IDs.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

const maxProcessedDeliveries = 5000

// ResourceState is per-(provider, project, domain, number) state.
// ResourceCheckpoint is a bounded, structured working-memory snapshot kept
// per resource (context v2). It is updated deterministically at turn/workflow
// milestones and injected into fresh/rebuilt prompts; Gitea remains the
// authoritative source when checkpoint and live state conflict.
type ResourceCheckpoint struct {
	Version           int      `json:"version,omitempty"`
	Goal              string   `json:"goal,omitempty"`
	Stage             string   `json:"stage,omitempty"`
	Confirmed         []string `json:"confirmed,omitempty"`
	OpenQuestions     []string `json:"open_questions,omitempty"`
	KeyFiles          []string `json:"key_files,omitempty"`
	Verification      []string `json:"verification,omitempty"`
	NextSteps         []string `json:"next_steps,omitempty"`
	Branch            string   `json:"branch,omitempty"`
	PullRequestURL    string   `json:"pull_request_url,omitempty"`
	LastReplyID       int64    `json:"last_reply_id,omitempty"`
	LastReplyExcerpt  string   `json:"last_reply_excerpt,omitempty"`
	UpdatedAt         string   `json:"updated_at,omitempty"`
	UpdatedByDelivery string   `json:"updated_by_delivery,omitempty"`
	Source            string   `json:"source,omitempty"`
}

// MergePendingState tracks a scheduled no-review-label auto-merge countdown
// for one PR resource. The KV state is authoritative; NATS scheduled messages
// are only wake-up hints and must re-check this state before merging.
type MergePendingState struct {
	PendingID            string `json:"pending_id,omitempty"`
	HeadSHA              string `json:"head_sha,omitempty"`
	ArmedAt              string `json:"armed_at,omitempty"`
	DeadlineAt           string `json:"deadline_at,omitempty"`
	NoticeCommentID      int64  `json:"notice_comment_id,omitempty"`
	ArmedByDelivery      string `json:"armed_by_delivery,omitempty"`
	ArmedReason          string `json:"armed_reason,omitempty"`
	ArmedCommentID       int64  `json:"armed_comment_id,omitempty"`
	ArmedReviewID        int64  `json:"armed_review_id,omitempty"`
	ArmedReviewCommentID int64  `json:"armed_review_comment_id,omitempty"`
	// ScheduleStream/ScheduleSeq identify the NATS scheduled source message so
	// cancellation can best-effort delete it before the deadline. They are an
	// optimization only: PendingID and the due guard remain authoritative.
	ScheduleStream string `json:"schedule_stream,omitempty"`
	ScheduleSeq    uint64 `json:"schedule_seq,omitempty"`
}

// DeferredFeedback stores recent participant feedback that was deliberately
// not auto-triggered (for example a PR comment without an explicit bot
// mention). The next addressed workflow turn includes it as context and clears
// the list after success. Bodies are bounded/sanitized before persistence.
type DeferredFeedback struct {
	Kind        string `json:"kind,omitempty"`
	ID          int64  `json:"id,omitempty"`
	Author      string `json:"author,omitempty"`
	Body        string `json:"body,omitempty"`
	Path        string `json:"path,omitempty"`
	ReviewState string `json:"review_state,omitempty"`
}

// DesignHistoryRef records one canonical design round/comment for compact
// body-block history links without storing full design content in KV.
type DesignHistoryRef struct {
	Round     int   `json:"round,omitempty"`
	CommentID int64 `json:"comment_id,omitempty"`
}

// PRRepairHistoryRef records one PR repair reply/head pair for compact body
// history links.
type PRRepairHistoryRef struct {
	CommentID int64  `json:"comment_id,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
}

type ResourceState struct {
	SessionID     string `json:"session_id,omitempty"`
	Title         string `json:"title,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	LastCommentID int64  `json:"last_comment_id,omitempty"`
	Deliveries    int    `json:"deliveries,omitempty"`
	// SessionPolicy fingerprints the workspace directory, agent and effective
	// tool permissions the current session was created with. When the desired
	// policy changes the worker recreates the session.
	SessionPolicy string `json:"session_policy,omitempty"`
	// SessionWorkerID and SessionInstanceID identify the worker/OpenCode
	// server instance that owns the current session. A different active
	// worker must not reuse a session mapped to another machine; it recreates
	// one from Gitea authoritative context.
	SessionWorkerID   string `json:"session_worker_id,omitempty"`
	SessionInstanceID string `json:"session_instance_id,omitempty"`
	// Context lifecycle metadata (session context v1). ContextStartedAt and
	// ContextTurns describe the current OpenCode session generation; rotation
	// triggers create a fresh session from Gitea authoritative context.
	ContextStartedAt   string              `json:"context_started_at,omitempty"`
	ContextTurns       int                 `json:"context_turns,omitempty"`
	ContextStage       string              `json:"context_stage,omitempty"`
	ContextRotatedAt   string              `json:"context_rotated_at,omitempty"`
	LastRotationReason string              `json:"last_rotation_reason,omitempty"`
	Checkpoint         *ResourceCheckpoint `json:"checkpoint,omitempty"`
	// Design approval audit (design workflow): populated when a human
	// confirmation comment is recognized (worker syncs the approval label) or
	// when a human adds status/design-approved manually.
	ApprovedBy              string `json:"approved_by,omitempty"`
	ApprovedAt              string `json:"approved_at,omitempty"`
	ApprovedRound           int    `json:"approved_round,omitempty"`
	ApprovedCommentID       int64  `json:"approved_comment_id,omitempty"`
	ApprovedDesignCommentID int64  `json:"approved_design_comment_id,omitempty"`
	// ApprovedReplyCommentID is the bot confirmation comment for the approval;
	// replays of the approval event edit this comment in place.
	ApprovedReplyCommentID int64 `json:"approved_reply_comment_id,omitempty"`
	// Branch / PullRequestURL record the last published change for this
	// resource when publish.enabled is turned on.
	Branch         string `json:"branch,omitempty"`
	PullRequestURL string `json:"pull_request_url,omitempty"`
	// Implementation state tracks deterministic AI claim + Issue
	// implementation after design approval and assignee selection.
	ImplementationState     string `json:"implementation_state,omitempty"`
	ImplementationOwner     string `json:"implementation_owner,omitempty"`
	ImplementationWorkerID  string `json:"implementation_worker_id,omitempty"`
	ImplementationDelivery  string `json:"implementation_delivery,omitempty"`
	ImplementationBranch    string `json:"implementation_branch,omitempty"`
	ImplementationClaimID   int64  `json:"implementation_claim_id,omitempty"`
	ImplementationPRNumber  int    `json:"implementation_pr_number,omitempty"`
	ImplementationPRURL     string `json:"implementation_pr_url,omitempty"`
	ImplementationStartedAt string `json:"implementation_started_at,omitempty"`
	// Workflow state for label-driven Issue design rounds and PR review loops.
	DesignRound         int   `json:"design_round,omitempty"`
	DesignCommentID     int64 `json:"design_comment_id,omitempty"`
	DesignPlaceholderID int64 `json:"design_placeholder_id,omitempty"`
	// ReplyPlaceholderID is the generic "processing" placeholder comment for
	// model turns outside the design placeholder flow (PR repair, generic
	// replies, semantic agent replies, implementation). It is edited in place
	// with the final reply.
	ReplyPlaceholderID    int64    `json:"reply_placeholder_id,omitempty"`
	DesignPhase           string   `json:"design_phase,omitempty"`
	LastReviewID          int64    `json:"last_review_id,omitempty"`
	LastReviewCommentID   int64    `json:"last_review_comment_id,omitempty"`
	HeadSHA               string   `json:"head_sha,omitempty"`
	HeadObservedAt        string   `json:"head_observed_at,omitempty"`
	HeadBoundaryCommentID int64    `json:"head_boundary_comment_id,omitempty"`
	Reviewers             []string `json:"reviewers,omitempty"`
	PostMergePending      bool     `json:"post_merge_pending,omitempty"`
	PostMergeDone         bool     `json:"post_merge_done,omitempty"`
	Closeout              bool     `json:"closeout,omitempty"`
	// MergePending is the persisted pre-merge countdown for the auto-merge path.
	MergePending *MergePendingState `json:"merge_pending,omitempty"`
	// DeferredFeedback keeps ignored participant comments/reviews as bounded
	// context for the next explicit workflow trigger.
	DeferredFeedback []DeferredFeedback `json:"deferred_feedback,omitempty"`
	// DesignHistory/PRRepairHistory feed compact managed-body quick links.
	DesignHistory   []DesignHistoryRef   `json:"design_history,omitempty"`
	PRRepairHistory []PRRepairHistoryRef `json:"pr_repair_history,omitempty"`
}

// PendingEvent is one received but not yet completed event. Seq is a
// monotonically increasing receive sequence used to order pending entries
// without depending on clock resolution.
type PendingEvent struct {
	Event      event.Event `json:"event"`
	ReceivedAt string      `json:"received_at"`
	Seq        uint64      `json:"seq"`
}

// ProcessedDelivery records a delivery id already handled (or intentionally
// dropped) by this worker.
type ProcessedDelivery struct {
	Delivery   string `json:"delivery"`
	FinishedAt string `json:"finished_at"`
	WorkerID   string `json:"worker_id,omitempty"`
	// Reason is a small deterministic code explaining why a delivery finished
	// without a model reply (for example not_triggered or project_paused).
	Reason string `json:"reason,omitempty"`
	// Implementation/PR linkage snapshot (metadata only).
	ImplementationStatus string `json:"implementation_status,omitempty"`
	ClaimCommentID       int64  `json:"claim_comment_id,omitempty"`
	ImplementationBranch string `json:"implementation_branch,omitempty"`
	ImplementationOwner  string `json:"implementation_owner,omitempty"`
	PRNumber             int    `json:"pr_number,omitempty"`
	PRURL                string `json:"pr_url,omitempty"`
	DesignRound          int    `json:"design_round,omitempty"`
	DesignCommentID      int64  `json:"design_comment_id,omitempty"`
	LinkedIssues         []int  `json:"linked_issues,omitempty"`
}

type diskState struct {
	Resources map[string]*ResourceState `json:"resources"`
	Pending   map[string][]PendingEvent `json:"pending,omitempty"`
	Processed []ProcessedDelivery       `json:"processed,omitempty"`
}

// Store is a file-backed, concurrency-safe state store.
type FileStore struct {
	mu    sync.Mutex
	path  string
	state diskState
	seq   uint64
	now   func() time.Time
}

// Load opens or creates the state store at path. An empty path keeps state
// in memory only (useful for tests).
func Load(path string) (*FileStore, error) {
	s := &FileStore{
		path: path,
		now:  func() time.Time { return time.Now().UTC() },
		state: diskState{
			Resources: make(map[string]*ResourceState),
			Pending:   make(map[string][]PendingEvent),
		},
	}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read state %s: %w", path, err)
	}
	if len(data) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, &s.state); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if s.state.Resources == nil {
		s.state.Resources = make(map[string]*ResourceState)
	}
	if s.state.Pending == nil {
		s.state.Pending = make(map[string][]PendingEvent)
	}
	for _, list := range s.state.Pending {
		for _, item := range list {
			if item.Seq > s.seq {
				s.seq = item.Seq
			}
		}
	}
	return s, nil
}

// Resource returns a copy of the resource state.
func (s *FileStore) Resource(key string) (ResourceState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.state.Resources[key]
	if !ok || rec == nil {
		return ResourceState{}, false
	}
	return *rec, true
}

// PutResource stores a copy of the resource state and persists it.
func (s *FileStore) PutResource(key string, rec ResourceState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := rec
	s.state.Resources[key] = &cp
	return s.saveLocked()
}

// AddPending appends a event to the durable pending outbox and persists it.
// Adding the same delivery for the same resource key is idempotent so that
// scheduler retries and startup recovery do not duplicate pending entries.
func (s *FileStore) AddPending(b event.Event) (PendingEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := b.Key()
	for _, item := range s.state.Pending[key] {
		if item.Event.Delivery == b.Delivery {
			return item, nil
		}
	}
	s.seq++
	pb := PendingEvent{Event: b, ReceivedAt: s.now().Format(time.RFC3339Nano), Seq: s.seq}
	s.state.Pending[key] = append(s.state.Pending[key], pb)
	if err := s.saveLocked(); err != nil {
		return PendingEvent{}, err
	}
	return pb, nil
}

// PendingAll returns all pending events in receive order (oldest first).
func (s *FileStore) PendingAll() []PendingEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []PendingEvent
	for _, list := range s.state.Pending {
		all = append(all, list...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
	return all
}

// PendingCount returns the number of pending events.
func (s *FileStore) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, list := range s.state.Pending {
		n += len(list)
	}
	return n
}

// ClearPendingUpTo removes the pending entry for delivery and every earlier
// pending entry of the same resource key (they were coalesced into it), then
// persists the store. If delivery is not pending (for example an in-memory
// retry or startup recovery), it is a no-op.
func (s *FileStore) ClearPendingUpTo(key, delivery string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.state.Pending[key]
	idx := -1
	for i := range list {
		if list[i].Event.Delivery == delivery {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	cutoff := list[idx].Seq
	kept := list[:0]
	changed := false
	for _, item := range list {
		if item.Seq <= cutoff {
			changed = true
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == 0 {
		delete(s.state.Pending, key)
	} else {
		s.state.Pending[key] = kept
	}
	if !changed {
		return nil
	}
	return s.saveLocked()
}

// RemovePending removes one exact pending event.
func (s *FileStore) RemovePending(key, delivery string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.state.Pending[key]
	kept := list[:0]
	changed := false
	for _, item := range list {
		if item.Event.Delivery == delivery {
			changed = true
			continue
		}
		kept = append(kept, item)
	}
	if !changed {
		return nil
	}
	if len(kept) == 0 {
		delete(s.state.Pending, key)
	} else {
		s.state.Pending[key] = kept
	}
	return s.saveLocked()
}

// IsProcessed reports whether the delivery id was already finished/dropped.
func (s *FileStore) IsProcessed(delivery string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.state.Processed {
		if p.Delivery == delivery {
			return true
		}
	}
	return false
}

// MarkProcessed records a delivery id as finished/dropped, keeping the most
// recent maxProcessedDeliveries entries.
func (s *FileStore) MarkProcessed(delivery string) error {
	return s.MarkProcessedBy(delivery, "")
}

// MarkProcessedBy records a delivery as finished/dropped together with the
// worker that handled it. Existing records without attribution are upgraded.
func (s *FileStore) MarkProcessedBy(delivery, workerID string) error {
	return s.MarkProcessedByReason(delivery, workerID, "")
}

// MarkProcessedByReason records the processed marker with worker attribution
// and an optional skip/drop reason code.
func (s *FileStore) MarkProcessedByReason(delivery, workerID, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Processed {
		p := &s.state.Processed[i]
		if p.Delivery == delivery {
			changed := false
			if p.WorkerID == "" && workerID != "" {
				p.WorkerID = workerID
				changed = true
			}
			if p.Reason == "" && strings.TrimSpace(reason) != "" {
				p.Reason = strings.TrimSpace(reason)
				changed = true
			}
			if changed {
				return s.saveLocked()
			}
			return nil
		}
	}
	s.state.Processed = append(s.state.Processed, ProcessedDelivery{
		Delivery:   delivery,
		FinishedAt: s.now().Format(time.RFC3339Nano),
		WorkerID:   workerID,
		Reason:     strings.TrimSpace(reason),
	})
	if n := len(s.state.Processed); n > maxProcessedDeliveries {
		s.state.Processed = append([]ProcessedDelivery(nil), s.state.Processed[n-maxProcessedDeliveries:]...)
	}
	return s.saveLocked()
}

// MarkProcessedResult records the full processed marker snapshot.
func (s *FileStore) MarkProcessedResult(rec ProcessedDelivery) error {
	rec.Delivery = strings.TrimSpace(rec.Delivery)
	if rec.Delivery == "" {
		return errors.New("processed delivery is required")
	}
	if strings.TrimSpace(rec.FinishedAt) == "" {
		rec.FinishedAt = s.now().Format(time.RFC3339Nano)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Processed {
		if s.state.Processed[i].Delivery == rec.Delivery {
			// A real result may replace an earlier placeholder coalesced marker
			// written for the same delivery; all other markers stay immutable.
			if strings.TrimSpace(s.state.Processed[i].Reason) == "coalesced" && strings.TrimSpace(rec.Reason) != "coalesced" {
				s.state.Processed[i] = rec
				return s.saveLocked()
			}
			return nil
		}
	}
	s.state.Processed = append(s.state.Processed, rec)
	if n := len(s.state.Processed); n > maxProcessedDeliveries {
		s.state.Processed = append([]ProcessedDelivery(nil), s.state.Processed[n-maxProcessedDeliveries:]...)
	}
	return s.saveLocked()
}

// GetProcessedDelivery returns the stored processed marker (including worker
// attribution when available).
func (s *FileStore) GetProcessedDelivery(delivery string) (ProcessedDelivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.state.Processed {
		if p.Delivery == delivery {
			return p, true
		}
	}
	return ProcessedDelivery{}, false
}

func (s *FileStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace state %s: %w", s.path, err)
	}
	return nil
}
