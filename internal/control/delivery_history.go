package control

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/database"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/state"
)

// DeliveryHistoryRecord is the root immutable delivery identity plus the
// latest summary derived from all processing attempts.
type DeliveryHistoryRecord struct {
	Project                    string
	Delivery                   string
	Repo                       string
	Domain                     string
	Number                     int
	Kind                       string
	Action                     string
	Actor                      string
	URL                        string
	TriggerCommentID           int64
	ReceivedAt                 time.Time
	ReplayCount                int
	LatestAttemptNo            int
	LatestStatus               string
	LatestReason               string
	LatestWorkerID             string
	LatestSessionID            string
	LatestImplementationStatus string
	LatestClaimCommentID       int64
	LatestImplementationBranch string
	LatestImplementationOwner  string
	LatestPRNumber             int
	LatestPRURL                string
	LatestLinkedIssues         string
	CurrentReplyCommentID      int64
	OriginalReplyCommentID     int64
	ReplayInProgress           bool
	LastProcessedAt            *time.Time
	LastReplayedAt             *time.Time
}

// DeliveryAttemptRecord is one append-only processing/replay attempt snapshot.
// It contains metadata and outcome only, never raw payloads or comment text.
type DeliveryAttemptRecord struct {
	ProjectID            string
	RootDelivery         string
	AttemptNo            int
	AttemptDelivery      string
	Trigger              string
	ReplayOf             string
	RequestedBy          string
	RequestedAt          *time.Time
	WorkerID             string
	SessionID            string
	Status               string
	StartedAt            *time.Time
	FinishedAt           *time.Time
	DurationMS           int64
	Reason               string
	ErrorCode            string
	ErrorSummary         string
	ReplyCommentID       int64
	ReplyAction          string
	UsageDelivery        string
	ImplementationStatus string
	ClaimCommentID       int64
	ImplementationBranch string
	ImplementationOwner  string
	PRNumber             int
	PRURL                string
	DesignRound          int
	DesignCommentID      int64
	LinkedIssues         string
}

// DeliveryHistoryQuery narrows persisted history listing.
type DeliveryHistoryQuery struct {
	Project  string
	Status   string
	WorkerID string
}

// DeliveryHistoryBackend is implemented by the relational DB backend. NATS-only
// deployments do not expose long-term delivery history.
type DeliveryHistoryBackend interface {
	UpsertDeliveryAttempt(record DeliveryHistoryRecord, attempt DeliveryAttemptRecord) error
	RecordDeliveryReplay(record DeliveryHistoryRecord, attempt DeliveryAttemptRecord) error
	ListDeliveryHistory(query DeliveryHistoryQuery, limit int) ([]DeliveryHistoryRecord, error)
	GetDeliveryHistory(project, delivery string) (DeliveryHistoryRecord, []DeliveryAttemptRecord, bool, error)
	FindDeliveryReplyComment(delivery string) (int64, bool, error)
}

func deliveryHistoryRecordFromDB(r database.DeliveryRecord) DeliveryHistoryRecord {
	return DeliveryHistoryRecord{
		Project: r.ProjectID, Delivery: r.Delivery, Repo: r.Repo, Domain: r.Domain, Number: r.Number,
		Kind: r.Kind, Action: r.Action, Actor: r.Actor, URL: r.URL, TriggerCommentID: r.TriggerCommentID,
		ReceivedAt: r.ReceivedAt, ReplayCount: r.ReplayCount, LatestAttemptNo: r.LatestAttemptNo,
		LatestStatus: r.LatestStatus, LatestReason: r.LatestReason, LatestWorkerID: r.LatestWorkerID, LatestSessionID: r.LatestSessionID,
		LatestImplementationStatus: r.LatestImplementationStatus, LatestClaimCommentID: r.LatestClaimCommentID,
		LatestImplementationBranch: r.LatestImplementationBranch, LatestImplementationOwner: r.LatestImplementationOwner,
		LatestPRNumber: r.LatestPRNumber, LatestPRURL: r.LatestPRURL, LatestLinkedIssues: r.LatestLinkedIssues,
		CurrentReplyCommentID: r.CurrentReplyCommentID, OriginalReplyCommentID: r.OriginalReplyCommentID,
		ReplayInProgress: r.ReplayInProgress, LastProcessedAt: r.LastProcessedAt, LastReplayedAt: r.LastReplayedAt,
	}
}

func deliveryRecordToDB(r DeliveryHistoryRecord) database.DeliveryRecord {
	return database.DeliveryRecord{
		ProjectID: r.Project, Delivery: r.Delivery, Repo: r.Repo, Domain: r.Domain, Number: r.Number,
		Kind: r.Kind, Action: r.Action, Actor: r.Actor, URL: r.URL, TriggerCommentID: r.TriggerCommentID,
		ReceivedAt: r.ReceivedAt, ReplayCount: r.ReplayCount, LatestAttemptNo: r.LatestAttemptNo,
		LatestStatus: r.LatestStatus, LatestReason: r.LatestReason, LatestWorkerID: r.LatestWorkerID, LatestSessionID: r.LatestSessionID,
		LatestImplementationStatus: r.LatestImplementationStatus, LatestClaimCommentID: r.LatestClaimCommentID,
		LatestImplementationBranch: r.LatestImplementationBranch, LatestImplementationOwner: r.LatestImplementationOwner,
		LatestPRNumber: r.LatestPRNumber, LatestPRURL: r.LatestPRURL, LatestLinkedIssues: r.LatestLinkedIssues,
		CurrentReplyCommentID: r.CurrentReplyCommentID, OriginalReplyCommentID: r.OriginalReplyCommentID,
		ReplayInProgress: r.ReplayInProgress, LastProcessedAt: r.LastProcessedAt, LastReplayedAt: r.LastReplayedAt,
	}
}

func deliveryAttemptToDB(a DeliveryAttemptRecord) database.DeliveryAttempt {
	return database.DeliveryAttempt{
		ProjectID: a.ProjectID, RootDelivery: a.RootDelivery, AttemptNo: a.AttemptNo,
		AttemptDelivery: a.AttemptDelivery, Trigger: a.Trigger, ReplayOf: a.ReplayOf,
		RequestedBy: a.RequestedBy, RequestedAt: a.RequestedAt, WorkerID: a.WorkerID,
		SessionID: a.SessionID, Status: a.Status, StartedAt: a.StartedAt, FinishedAt: a.FinishedAt,
		DurationMS: a.DurationMS, Reason: a.Reason, ErrorCode: a.ErrorCode, ErrorSummary: a.ErrorSummary,
		ReplyCommentID: a.ReplyCommentID, ReplyAction: a.ReplyAction, UsageDelivery: a.UsageDelivery,
		ImplementationStatus: a.ImplementationStatus, ClaimCommentID: a.ClaimCommentID,
		ImplementationBranch: a.ImplementationBranch, ImplementationOwner: a.ImplementationOwner,
		PRNumber: a.PRNumber, PRURL: a.PRURL, DesignRound: a.DesignRound, DesignCommentID: a.DesignCommentID,
		LinkedIssues: a.LinkedIssues,
	}
}

func deliveryAttemptFromDB(a database.DeliveryAttempt) DeliveryAttemptRecord {
	return DeliveryAttemptRecord{
		ProjectID: a.ProjectID, RootDelivery: a.RootDelivery, AttemptNo: a.AttemptNo,
		AttemptDelivery: a.AttemptDelivery, Trigger: a.Trigger, ReplayOf: a.ReplayOf,
		RequestedBy: a.RequestedBy, RequestedAt: a.RequestedAt, WorkerID: a.WorkerID,
		SessionID: a.SessionID, Status: a.Status, StartedAt: a.StartedAt, FinishedAt: a.FinishedAt,
		DurationMS: a.DurationMS, Reason: a.Reason, ErrorCode: a.ErrorCode, ErrorSummary: a.ErrorSummary,
		ReplyCommentID: a.ReplyCommentID, ReplyAction: a.ReplyAction, UsageDelivery: a.UsageDelivery,
		ImplementationStatus: a.ImplementationStatus, ClaimCommentID: a.ClaimCommentID,
		ImplementationBranch: a.ImplementationBranch, ImplementationOwner: a.ImplementationOwner,
		PRNumber: a.PRNumber, PRURL: a.PRURL, DesignRound: a.DesignRound, DesignCommentID: a.DesignCommentID,
		LinkedIssues: a.LinkedIssues,
	}
}

// UpsertDeliveryAttempt persists one idempotent processing attempt snapshot.
func (b *DBBackend) UpsertDeliveryAttempt(record DeliveryHistoryRecord, attempt DeliveryAttemptRecord) error {
	return b.db.UpsertDeliveryAttempt(deliveryRecordToDB(record), deliveryAttemptToDB(attempt))
}

// RecordDeliveryReplay appends a queued manual replay attempt.
func (b *DBBackend) RecordDeliveryReplay(record DeliveryHistoryRecord, attempt DeliveryAttemptRecord) error {
	return b.db.RecordReplayQueued(deliveryRecordToDB(record), deliveryAttemptToDB(attempt))
}

// ListDeliveryHistory returns persisted root records newest-updated first.
func (b *DBBackend) ListDeliveryHistory(query DeliveryHistoryQuery, limit int) ([]DeliveryHistoryRecord, error) {
	rows, err := b.db.ListDeliveries(database.DeliveryFilter{
		Project: query.Project, Status: query.Status, WorkerID: query.WorkerID,
	}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DeliveryHistoryRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, deliveryHistoryRecordFromDB(row))
	}
	return out, nil
}

// GetDeliveryHistory returns one root record and its append-only attempts.
func (b *DBBackend) GetDeliveryHistory(project, delivery string) (DeliveryHistoryRecord, []DeliveryAttemptRecord, bool, error) {
	root, attempts, found, err := b.db.GetDelivery(project, delivery)
	if err != nil || !found {
		return DeliveryHistoryRecord{}, nil, found, err
	}
	out := make([]DeliveryAttemptRecord, 0, len(attempts))
	for _, a := range attempts {
		out = append(out, deliveryAttemptFromDB(a))
	}
	return deliveryHistoryRecordFromDB(root), out, true, nil
}

// FindDeliveryReplyComment resolves a root delivery's current bot comment ID.
func (b *DBBackend) FindDeliveryReplyComment(delivery string) (int64, bool, error) {
	return b.db.FindDeliveryReplyComment(delivery)
}

func (s *Server) deliveryHistory() (DeliveryHistoryBackend, bool) {
	h, ok := s.backend.(DeliveryHistoryBackend)
	return h, ok
}

func parseHistoryTime(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

func triggerCommentIDFromURL(raw string) int64 {
	idx := strings.LastIndex(raw, "#issuecomment-")
	if idx < 0 {
		return 0
	}
	rest := raw[idx+len("#issuecomment-"):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	id, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

func eventHookEventStatus(ev state.HookEvent) string {
	return strings.ToLower(strings.TrimSpace(ev.Status))
}

// SyncDeliveryHistory projects the bounded KV event/reply/processed/DLQ view
// into the append-only PostgreSQL/SQLite delivery history ledger. It is
// idempotent: terminal attempts are never rewritten and root summaries are
// recomputed from attempt snapshots. NATS-only backends are a no-op.
func (s *Server) SyncDeliveryHistory(ctx context.Context) error {
	history, ok := s.deliveryHistory()
	if !ok {
		return nil
	}
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	events, err := s.backend.ListEvents(500)
	if err != nil {
		return err
	}
	events = s.attachWorkerStates(events)
	events = s.attachEventErrors(events)
	events = s.attachProcessingStates(events)
	events = s.attachEventWorkers(events)
	events = s.attachEventURLs(events)
	replies, err := s.backend.ListReplies(500)
	if err != nil {
		replies = nil
	}
	replyByDelivery := make(map[string]state.ReplyRecord, len(replies))
	for _, r := range replies {
		if r.Delivery == "" {
			continue
		}
		prev, exists := replyByDelivery[r.Delivery]
		if !exists {
			replyByDelivery[r.Delivery] = r
			continue
		}
		pt, rt := parseHistoryTime(prev.Time), parseHistoryTime(r.Time)
		if rt != nil && (pt == nil || rt.After(*pt)) {
			replyByDelivery[r.Delivery] = r
		}
	}
	dlqByDelivery := map[string]state.DLQRecord{}
	if b, ok := s.dlqBackend(); ok {
		if records, err := b.ListDLQ(500); err == nil {
			for _, rec := range records {
				if rec.Delivery != "" {
					dlqByDelivery[rec.Delivery] = rec
				}
			}
		}
	}
	repoByProject := map[string]string{}
	giteaURLByProject := map[string]string{}
	if doc, ok, err := s.loadDoc(); err == nil && ok {
		for _, p := range doc.Projects {
			repoByProject[p.ID] = p.Repo
			giteaURLByProject[p.ID] = strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
		}
	}
	processedLookup, hasProcessed := s.backend.(ProcessedWorkerBackend)
	rootReplyCache := map[string]int64{}
	currentReply := func(project, root string) int64 {
		key := project + ":" + root
		if v, ok := rootReplyCache[key]; ok {
			return v
		}
		var v int64
		if rec, _, found, err := history.GetDeliveryHistory(project, root); err == nil && found {
			v = rec.CurrentReplyCommentID
		}
		rootReplyCache[key] = v
		return v
	}

	type triggerCommentRef struct {
		id int64
		at time.Time
	}
	eventDeliveries := map[string]bool{}
	resourceTriggers := map[string][]triggerCommentRef{}
	// Process oldest first so replay attempts see the root's previous reply ID.
	for i := len(events) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ev := events[i]
		project := strings.TrimSpace(ev.Project)
		delivery := strings.TrimSpace(ev.Delivery)
		if project == "" || delivery == "" {
			continue
		}
		status := eventHookEventStatus(ev)
		// Only deliveries that entered the event stream (accepted) belong in
		// long-term history. Ignored/duplicate/rejected/invalid webhooks stay
		// in the short-TTL KV audit feed and logs: they are not replayable
		// deliveries and would only add noise to the ledger. The narrow
		// exception is project-paused ignored webhooks, which are stored as a
		// separate bounded ignored_receipts record so an operator can redeliver
		// after unpausing the project.
		if status != "accepted" {
			if status == "ignored" && ev.Number > 0 && strings.TrimSpace(ev.Domain) != "" {
				if code := replayableIgnoreReasonCode(ev.Reason); code != "" {
					if receipts, ok := s.ignoredReceipts(); ok {
						receivedAt := s.now()
						if ts := parseHistoryTime(ev.Time); ts != nil {
							receivedAt = *ts
						}
						rec := IgnoredReceiptRecord{
							ProjectID: project, Delivery: delivery, Event: ev.Event,
							Domain: ev.Domain, Number: ev.Number, Kind: ev.Kind, Action: ev.Action,
							Actor: ev.Actor, URL: strings.TrimSpace(ev.URL), ReasonCode: code,
							ReceivedAt: receivedAt, Status: "pending",
						}
						if err := receipts.UpsertIgnoredReceipt(rec); err != nil {
							s.logf("control: upsert ignored receipt project=%s delivery=%s failed: %v", project, delivery, err)
						}
					}
				}
			}
			continue
		}
		eventDeliveries[project+":"+delivery] = true
		if triggerID := triggerCommentIDFromURL(ev.URL); triggerID > 0 && ev.Number > 0 && strings.TrimSpace(ev.Domain) != "" {
			resourceKey := project + ":" + ev.Domain + ":" + strconv.Itoa(ev.Number)
			var at time.Time
			if ts := parseHistoryTime(ev.Time); ts != nil {
				at = *ts
			}
			resourceTriggers[resourceKey] = append(resourceTriggers[resourceKey], triggerCommentRef{id: triggerID, at: at})
		}
		reply, hasReply := replyByDelivery[delivery]
		rootDelivery := delivery
		trigger := "initial"
		if ro := strings.TrimSpace(ev.ReplayOf); ro != "" {
			rootDelivery = ro
		} else if repOf := strings.TrimSpace(reply.ReplayOf); repOf != "" && repOf != delivery {
			rootDelivery = repOf
		}
		if rootDelivery != delivery {
			trigger = "manual_replay"
			if ev.Event == "dlq_replay" {
				trigger = "dlq_replay"
			}
		}
		attemptStatus := ""
		reason := ""
		errorCode := ""
		var startedAt, finishedAt *time.Time
		startedAt = parseHistoryTime(ev.Time)
		workerID := strings.TrimSpace(ev.WorkerID)
		sessionID := ""
		replyCommentID := int64(0)
		replyAction := "none"
		processed := state.ProcessedDelivery{}
		if rec, dead := dlqByDelivery[delivery]; dead {
			attemptStatus = "dlq"
			errorCode = strings.TrimSpace(rec.Reason)
			if errorCode == "" {
				errorCode = "dead_lettered"
			}
			if rw := strings.TrimSpace(rec.WorkerID); rw != "" {
				workerID = rw
			}
			finishedAt = parseHistoryTime(rec.FailedAt)
			if finishedAt == nil {
				finishedAt = startedAt
			}
		} else {
			hasProcessedRec := false
			if hasProcessed {
				if rec, found, err := processedLookup.GetProcessedDelivery(project + ":" + delivery); err == nil && found {
					processed = rec
					hasProcessedRec = true
				}
			}
			if hasProcessedRec || hasReply {
				if hasReply {
					attemptStatus = "success"
					finishedAt = parseHistoryTime(reply.Time)
					if rw := strings.TrimSpace(reply.WorkerID); rw != "" {
						workerID = rw
					}
					sessionID = strings.TrimSpace(reply.SessionID)
					replyCommentID = reply.CommentID
					if replyCommentID > 0 {
						if trigger == "initial" {
							replyAction = "created"
						} else if prev := currentReply(project, rootDelivery); prev > 0 && prev == replyCommentID {
							replyAction = "edited"
						} else {
							replyAction = "created"
						}
					}
				} else {
					attemptStatus = "skipped"
				}
				if hasProcessedRec {
					// The processed marker is authoritative for attribution;
					// event.WorkerID is a read-time fallback from pending
					// summaries (which are shared across workers/projects).
					if pw := strings.TrimSpace(processed.WorkerID); pw != "" {
						workerID = pw
					}
					if finishedAt == nil {
						finishedAt = parseHistoryTime(processed.FinishedAt)
					}
				}
				if hasProcessedRec {
					reason = strings.TrimSpace(processed.Reason)
				}
				if attemptStatus == "skipped" && reason == "" {
					// Older workers only wrote processed markers without a reason.
					reason = "handled_without_reply"
				}
				if finishedAt == nil {
					finishedAt = startedAt
				}
			} else if ev.ProcessingState == "success" {
				attemptStatus = "success"
				finishedAt = startedAt
			} else {
				// Still in-flight/queued; a replay queued attempt (if any)
				// stays queued until a terminal outcome is observable.
				continue
			}
		}
		var durationMS int64
		if startedAt != nil && finishedAt != nil && finishedAt.After(*startedAt) {
			durationMS = finishedAt.Sub(*startedAt).Milliseconds()
		}
		url := strings.TrimSpace(ev.URL)
		rootRecord := DeliveryHistoryRecord{
			Project: project, Delivery: rootDelivery, Repo: repoByProject[project],
			Domain: ev.Domain, Number: ev.Number, Kind: ev.Kind, Action: ev.Action,
			Actor: ev.Actor, URL: url, TriggerCommentID: triggerCommentIDFromURL(url),
		}
		if startedAt != nil {
			rootRecord.ReceivedAt = *startedAt
		}
		attemptRecord := DeliveryAttemptRecord{
			ProjectID: project, RootDelivery: rootDelivery, AttemptDelivery: delivery,
			Trigger: trigger, ReplayOf: rootDelivery, WorkerID: workerID, SessionID: sessionID,
			Status: attemptStatus, StartedAt: startedAt, FinishedAt: finishedAt, DurationMS: durationMS,
			Reason: reason, ErrorCode: errorCode, ErrorSummary: "", ReplyCommentID: replyCommentID,
			ReplyAction: replyAction, UsageDelivery: delivery,
			ImplementationStatus: strings.TrimSpace(processed.ImplementationStatus), ClaimCommentID: processed.ClaimCommentID,
			ImplementationBranch: strings.TrimSpace(processed.ImplementationBranch), ImplementationOwner: strings.TrimSpace(processed.ImplementationOwner),
			PRNumber: processed.PRNumber, PRURL: strings.TrimSpace(processed.PRURL), DesignRound: processed.DesignRound,
			DesignCommentID: processed.DesignCommentID, LinkedIssues: marshalLinkedIssues(processed.LinkedIssues),
		}
		if trigger != "initial" {
			attemptRecord.RequestedAt = startedAt
		}
		if err := history.UpsertDeliveryAttempt(rootRecord, attemptRecord); err != nil {
			s.logf("control: sync delivery history project=%s delivery=%s failed: %v", project, delivery, err)
			continue
		}
		s.syncIssuePRLinks(history, rootRecord, attemptRecord)
		if trigger == "initial" && replyCommentID > 0 {
			rootReplyCache[project+":"+rootDelivery] = replyCommentID
		} else if replyCommentID > 0 {
			rootReplyCache[project+":"+rootDelivery] = replyCommentID
		}
	}
	// Worker reconcile synthetic events do not pass through relay webhooks, so
	// they have no accepted KV event entry. Project their reply records into
	// the history ledger as synthetic reconcile deliveries so responses such as
	// a late comment reply remain visible and navigable in the console.
	var reconcileReplies []state.ReplyRecord
	for _, r := range replies {
		delivery := strings.TrimSpace(r.Delivery)
		if !strings.HasPrefix(strings.ToLower(delivery), "reconcile-") || strings.TrimSpace(r.Project) == "" {
			continue
		}
		reconcileReplies = append(reconcileReplies, r)
	}
	sort.SliceStable(reconcileReplies, func(i, j int) bool {
		ti, tj := parseHistoryTime(reconcileReplies[i].Time), parseHistoryTime(reconcileReplies[j].Time)
		if ti == nil {
			return tj != nil
		}
		if tj == nil {
			return false
		}
		return ti.Before(*tj)
	})
	for _, reply := range reconcileReplies {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		project := strings.TrimSpace(reply.Project)
		delivery := strings.TrimSpace(reply.Delivery)
		if project == "" || delivery == "" || eventDeliveries[project+":"+delivery] {
			continue
		}
		domain := strings.TrimSpace(reply.Domain)
		number := reply.Number
		if (domain == "" || number <= 0) && strings.TrimSpace(reply.Key) != "" {
			parts := strings.Split(strings.TrimSpace(reply.Key), "/")
			if len(parts) == 4 {
				if domain == "" {
					domain = parts[2]
				}
				if number <= 0 {
					if n, err := strconv.Atoi(parts[3]); err == nil {
						number = n
					}
				}
			}
		}
		if number <= 0 || (domain != event.DomainIssue && domain != event.DomainPR) {
			continue
		}
		finishedAt := parseHistoryTime(reply.Time)
		processed := state.ProcessedDelivery{}
		hasProcessedRec := false
		if hasProcessed {
			if rec, found, err := processedLookup.GetProcessedDelivery(project + ":" + delivery); err == nil && found {
				processed = rec
				hasProcessedRec = true
			}
		}
		if finishedAt == nil && hasProcessedRec {
			finishedAt = parseHistoryTime(processed.FinishedAt)
		}
		if finishedAt == nil {
			now := s.now().UTC()
			finishedAt = &now
		}
		startedAt := *finishedAt
		workerID := strings.TrimSpace(reply.WorkerID)
		if hasProcessedRec {
			if pw := strings.TrimSpace(processed.WorkerID); pw != "" {
				workerID = pw
			}
		}
		replyCommentID := reply.CommentID
		replyAction := "none"
		if replyCommentID > 0 {
			replyAction = "created"
		}
		triggerCommentID := reply.TriggerCommentID
		if triggerCommentID <= 0 {
			resourceKey := project + ":" + domain + ":" + strconv.Itoa(number)
			for _, candidate := range resourceTriggers[resourceKey] {
				if candidate.id <= 0 {
					continue
				}
				if candidate.at.IsZero() || !finishedAt.Before(candidate.at) {
					triggerCommentID = candidate.id
				}
			}
		}
		url := ""
		if base := giteaURLByProject[project]; base != "" && repoByProject[project] != "" {
			segment := "issues"
			if domain == event.DomainPR {
				segment = "pulls"
			}
			url = base + "/" + repoByProject[project] + "/" + segment + "/" + strconv.Itoa(number)
			if triggerCommentID > 0 {
				url += "#issuecomment-" + strconv.FormatInt(triggerCommentID, 10)
			}
		}
		rootRecord := DeliveryHistoryRecord{
			Project: project, Delivery: delivery, Repo: repoByProject[project],
			Domain: domain, Number: number, Kind: "reconcile", Action: "swept",
			Actor: "reconcile", URL: url, TriggerCommentID: triggerCommentID, ReceivedAt: startedAt,
		}
		attemptRecord := DeliveryAttemptRecord{
			ProjectID: project, RootDelivery: delivery, AttemptDelivery: delivery,
			Trigger: "reconcile", WorkerID: workerID, SessionID: strings.TrimSpace(reply.SessionID),
			Status: "success", StartedAt: &startedAt, FinishedAt: finishedAt, DurationMS: 0,
			Reason: strings.TrimSpace(processed.Reason), ReplyCommentID: replyCommentID,
			ReplyAction: replyAction, UsageDelivery: delivery,
			ImplementationStatus: strings.TrimSpace(processed.ImplementationStatus), ClaimCommentID: processed.ClaimCommentID,
			ImplementationBranch: strings.TrimSpace(processed.ImplementationBranch), ImplementationOwner: strings.TrimSpace(processed.ImplementationOwner),
			PRNumber: processed.PRNumber, PRURL: strings.TrimSpace(processed.PRURL), DesignRound: processed.DesignRound,
			DesignCommentID: processed.DesignCommentID, LinkedIssues: marshalLinkedIssues(processed.LinkedIssues),
		}
		if err := history.UpsertDeliveryAttempt(rootRecord, attemptRecord); err != nil {
			s.logf("control: sync reconcile delivery history project=%s delivery=%s failed: %v", project, delivery, err)
			continue
		}
		s.syncIssuePRLinks(history, rootRecord, attemptRecord)
		if replyCommentID > 0 {
			rootReplyCache[project+":"+delivery] = replyCommentID
		}
	}
	if receipts, ok := s.ignoredReceipts(); ok {
		if n, err := receipts.PruneIgnoredReceipts(s.now().Add(-ignoredReceiptRetention)); err != nil {
			s.logf("control: prune ignored receipts failed: %v", err)
		} else if n > 0 {
			s.logf("control: pruned %d expired ignored receipt(s)", n)
		}
	}
	return nil
}

func marshalLinkedIssues(issues []int) string {
	if len(issues) == 0 {
		return ""
	}
	raw, err := json.Marshal(issues)
	if err != nil {
		return ""
	}
	return string(raw)
}

func parseLinkedIssues(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []int
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func (s *Server) syncIssuePRLinks(history DeliveryHistoryBackend, root DeliveryHistoryRecord, attempt DeliveryAttemptRecord) {
	links, ok := s.backend.(IssuePRLinkBackend)
	if !ok {
		return
	}
	prState := "open"
	if strings.EqualFold(root.Action, "closed") {
		prState = "closed"
	}
	// PR-side event: update recorded PR state and index linked issues parsed
	// from the PR body by the worker.
	if root.Domain == event.DomainPR && root.Number > 0 {
		if strings.EqualFold(root.Action, "closed") || strings.EqualFold(root.Action, "reopened") {
			state := prState
			if strings.EqualFold(root.Action, "reopened") {
				state = "open"
			}
			if err := links.UpdateIssuePRState(root.Project, root.Number, state); err != nil {
				s.logf("control: update issue-pr state project=%s pr=%d failed: %v", root.Project, root.Number, err)
			}
		}
		prURL := strings.TrimSpace(root.URL)
		if idx := strings.Index(prURL, "#"); idx >= 0 {
			prURL = prURL[:idx]
		}
		parsed := parseLinkedIssues(attempt.LinkedIssues)
		// Fallback: implementation/reply text may not contain the list for old
		// markers; keep existing rows untouched.
		for _, issueNumber := range parsed {
			if issueNumber <= 0 {
				continue
			}
			rec := IssuePRLinkRecord{
				ProjectID: root.Project, IssueNumber: issueNumber, PRNumber: root.Number,
				PRURL: prURL, Relation: "refs", PRState: prState, Source: "pr_body",
				Delivery: attempt.AttemptDelivery,
			}
			if err := links.UpsertIssuePRLink(rec); err != nil {
				s.logf("control: upsert issue-pr link project=%s issue=%d pr=%d failed: %v", root.Project, issueNumber, root.Number, err)
			}
		}
		return
	}
	// Issue-side implementation event: link the triggering Issue to the PR it
	// created/updated.
	if root.Domain == event.DomainIssue && attempt.PRNumber > 0 && root.Number > 0 {
		prURL := strings.TrimSpace(attempt.PRURL)
		if prURL == "" {
			prURL = strings.TrimSpace(root.URL)
			if idx := strings.Index(prURL, "#"); idx >= 0 {
				prURL = prURL[:idx]
			}
		}
		rec := IssuePRLinkRecord{
			ProjectID: root.Project, IssueNumber: root.Number, PRNumber: attempt.PRNumber,
			PRURL: prURL, Relation: "closes", PRState: "open", Source: "implementation",
			Delivery: attempt.AttemptDelivery,
		}
		if err := links.UpsertIssuePRLink(rec); err != nil {
			s.logf("control: upsert issue-pr link project=%s issue=%d pr=%d failed: %v", root.Project, root.Number, attempt.PRNumber, err)
		}
	}
}

func requestedByFromContext(ctx context.Context) string {
	if principal, ok := auth.PrincipalFromContext(ctx); ok {
		return strings.TrimSpace(principal.Username)
	}
	return ""
}

// recordReplayQueued stores the queued attempt snapshot after a replay event is
// published. Failures are logged and never roll back the published event; the
// history projector will backfill the attempt once a terminal outcome appears.
func (s *Server) recordReplayQueued(ctx context.Context, b event.Event, auditEvent, requestedBy string) {
	history, ok := s.deliveryHistory()
	if !ok || b.ReplayOf == "" {
		return
	}
	now := s.now()
	trigger := "manual_replay"
	if auditEvent == "dlq_replay" {
		trigger = "dlq_replay"
	}
	repo := strings.TrimSpace(b.Repo)
	if repo == "" {
		if doc, ok, err := s.loadDoc(); err == nil && ok {
			if idx := findProject(&doc, b.Project); idx >= 0 {
				repo = doc.Projects[idx].Repo
			}
		}
	}
	root := DeliveryHistoryRecord{
		Project: b.Project, Delivery: b.ReplayOf, Repo: repo, Domain: b.Domain, Number: b.Number,
		Kind: b.Kind, Action: b.Action, Actor: b.Actor, URL: b.URL,
		ReceivedAt: now, TriggerCommentID: triggerCommentIDFromURL(b.URL),
	}
	attempt := DeliveryAttemptRecord{
		ProjectID: b.Project, RootDelivery: b.ReplayOf, AttemptDelivery: b.Delivery,
		Trigger: trigger, ReplayOf: b.ReplayOf, RequestedBy: requestedBy, RequestedAt: &now,
		Status: "queued", StartedAt: &now, UsageDelivery: b.Delivery,
	}
	if err := history.RecordDeliveryReplay(root, attempt); err != nil {
		if errors.Is(err, database.ErrDeliveryReplayInProgress) {
			s.logf("control: replay already in progress project=%s delivery=%s", b.Project, b.Delivery)
			return
		}
		s.logf("control: record replay attempt project=%s delivery=%s failed: %v", b.Project, b.Delivery, err)
	}
}
