package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/skudra-go/ant"
)

var (
	// ErrDeliveryReplayInProgress is returned when a delivery already has a
	// queued/processing replay attempt and another manual replay is requested.
	ErrDeliveryReplayInProgress = errors.New("delivery replay already in progress")
	// ErrDeliveryNotFound is returned when a delivery history record does not exist.
	ErrDeliveryNotFound = errors.New("delivery history not found")
)

// DeliveryFilter narrows long-term delivery history queries.
type DeliveryFilter struct {
	Project  string
	Status   string
	WorkerID string
}

func isTerminalAttemptStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "queued", "processing", "running", "replaying":
		return false
	default:
		return true
	}
}

func isInProgressAttemptStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "processing", "running", "replaying":
		return true
	default:
		return false
	}
}

func deliveryTx(s *Store, fn func(tx *AppDB) error) error {
	return s.db.Tx[AppDB](context.Background(), fn, ant.Attempts(5))
}

// UpsertDeliveryAttempt idempotently stores one processing attempt snapshot.
// Root delivery identity is inserted when missing; terminal attempts are
// immutable, while an in-flight attempt (for example a queued replay) is
// finalized in place exactly once. Root summary fields are recomputed from all
// attempts so later replays never overwrite earlier attempt snapshots.
func (s *Store) UpsertDeliveryAttempt(record DeliveryRecord, attempt DeliveryAttempt) error {
	now := s.now()
	record.ProjectID = strings.TrimSpace(record.ProjectID)
	record.Delivery = strings.TrimSpace(record.Delivery)
	attempt.ProjectID = strings.TrimSpace(attempt.ProjectID)
	attempt.RootDelivery = strings.TrimSpace(attempt.RootDelivery)
	attempt.AttemptDelivery = strings.TrimSpace(attempt.AttemptDelivery)
	if record.ProjectID == "" || record.Delivery == "" {
		return errors.New("delivery record project and delivery are required")
	}
	if attempt.ProjectID == "" {
		attempt.ProjectID = record.ProjectID
	}
	if attempt.RootDelivery == "" {
		attempt.RootDelivery = record.Delivery
	}
	if attempt.AttemptDelivery == "" {
		attempt.AttemptDelivery = attempt.RootDelivery
	}
	if strings.TrimSpace(attempt.Trigger) == "" {
		if attempt.RootDelivery == attempt.AttemptDelivery {
			attempt.Trigger = "initial"
		} else {
			attempt.Trigger = "manual_replay"
		}
	}
	if strings.TrimSpace(attempt.Status) == "" {
		attempt.Status = "success"
	}
	if record.ReceivedAt.IsZero() {
		if attempt.RequestedAt != nil && !attempt.RequestedAt.IsZero() {
			record.ReceivedAt = attempt.RequestedAt.UTC()
		} else if attempt.StartedAt != nil && !attempt.StartedAt.IsZero() {
			record.ReceivedAt = attempt.StartedAt.UTC()
		} else if attempt.FinishedAt != nil && !attempt.FinishedAt.IsZero() {
			record.ReceivedAt = attempt.FinishedAt.UTC()
		} else {
			record.ReceivedAt = now
		}
	} else {
		record.ReceivedAt = record.ReceivedAt.UTC()
	}
	return deliveryTx(s, func(tx *AppDB) error {
		root, err := ensureDeliveryRootTx(tx, record, now)
		if err != nil {
			return err
		}
		existing, err := tx.DeliveryAttempts.Where(
			ant.Eq(&DeliveryAttempts.ProjectID, root.ProjectID),
			ant.Eq(&DeliveryAttempts.AttemptDelivery, attempt.AttemptDelivery),
		).First(context.Background())
		switch {
		case err == nil:
			if isTerminalAttemptStatus(existing.Status) && !isInProgressAttemptStatus(existing.Status) {
				// Immutable snapshot: projector retries must not rewrite history.
				return nil
			}
			if existing.AttemptNo > 0 {
				attempt.AttemptNo = existing.AttemptNo
			}
			if existing.Trigger != "" {
				attempt.Trigger = existing.Trigger
			}
			if existing.RootDelivery != "" {
				attempt.RootDelivery = existing.RootDelivery
			}
			if existing.RequestedBy != "" {
				attempt.RequestedBy = existing.RequestedBy
			}
			if existing.RequestedAt != nil && attempt.RequestedAt == nil {
				attempt.RequestedAt = existing.RequestedAt
			}
			if existing.ReplayOf != "" {
				attempt.ReplayOf = existing.ReplayOf
			}
			updated := attempt
			updated.ID = existing.ID
			updated.CreatedAt = existing.CreatedAt
			updated.UpdatedAt = now
			if updated.UsageDelivery == "" {
				updated.UsageDelivery = updated.AttemptDelivery
			}
			if _, err := tx.DeliveryAttempts.Where(ant.Eq(&DeliveryAttempts.ID, existing.ID)).Update(context.Background(),
				ant.Set(&DeliveryAttempts.RootDelivery, updated.RootDelivery),
				ant.Set(&DeliveryAttempts.AttemptNo, updated.AttemptNo),
				ant.Set(&DeliveryAttempts.Trigger, updated.Trigger),
				ant.Set(&DeliveryAttempts.ReplayOf, updated.ReplayOf),
				ant.Set(&DeliveryAttempts.RequestedBy, updated.RequestedBy),
				ant.Set(&DeliveryAttempts.RequestedAt, updated.RequestedAt),
				ant.Set(&DeliveryAttempts.WorkerID, updated.WorkerID),
				ant.Set(&DeliveryAttempts.SessionID, updated.SessionID),
				ant.Set(&DeliveryAttempts.Status, updated.Status),
				ant.Set(&DeliveryAttempts.StartedAt, updated.StartedAt),
				ant.Set(&DeliveryAttempts.FinishedAt, updated.FinishedAt),
				ant.Set(&DeliveryAttempts.DurationMS, updated.DurationMS),
				ant.Set(&DeliveryAttempts.Reason, updated.Reason),
				ant.Set(&DeliveryAttempts.ErrorCode, updated.ErrorCode),
				ant.Set(&DeliveryAttempts.ErrorSummary, updated.ErrorSummary),
				ant.Set(&DeliveryAttempts.ReplyCommentID, updated.ReplyCommentID),
				ant.Set(&DeliveryAttempts.ReplyAction, updated.ReplyAction),
				ant.Set(&DeliveryAttempts.UsageDelivery, updated.UsageDelivery),
				ant.Set(&DeliveryAttempts.ImplementationStatus, updated.ImplementationStatus),
				ant.Set(&DeliveryAttempts.ClaimCommentID, updated.ClaimCommentID),
				ant.Set(&DeliveryAttempts.ImplementationBranch, updated.ImplementationBranch),
				ant.Set(&DeliveryAttempts.ImplementationOwner, updated.ImplementationOwner),
				ant.Set(&DeliveryAttempts.PRNumber, updated.PRNumber),
				ant.Set(&DeliveryAttempts.PRURL, updated.PRURL),
				ant.Set(&DeliveryAttempts.DesignRound, updated.DesignRound),
				ant.Set(&DeliveryAttempts.DesignCommentID, updated.DesignCommentID),
				ant.Set(&DeliveryAttempts.LinkedIssues, updated.LinkedIssues),
				ant.Set(&DeliveryAttempts.UpdatedAt, now),
			); err != nil {
				return fmt.Errorf("update delivery attempt %s: %w", updated.AttemptDelivery, err)
			}
		case errors.Is(err, ant.ErrNotFound):
			if attempt.AttemptNo <= 0 {
				if attempt.Trigger == "initial" {
					attempt.AttemptNo = 1
				} else {
					maxNo, err := maxAttemptNoTx(tx, root.ProjectID, root.Delivery)
					if err != nil {
						return err
					}
					attempt.AttemptNo = maxNo + 1
					if maxNo == 0 {
						// Reserve attempt 1 for the initial delivery when it is
						// recorded after a fast replay was queued first.
						attempt.AttemptNo = 2
					}
				}
			}
			row := attempt
			row.ID = 0
			row.CreatedAt = now
			row.UpdatedAt = now
			if row.Trigger == "" {
				row.Trigger = "initial"
			}
			if row.ReplayOf == "" && row.RootDelivery != row.AttemptDelivery {
				row.ReplayOf = row.RootDelivery
			}
			if row.UsageDelivery == "" {
				row.UsageDelivery = row.AttemptDelivery
			}
			if row.RequestedAt == nil && row.RootDelivery != row.AttemptDelivery && (row.StartedAt != nil || row.FinishedAt != nil) {
				t := now
				if row.StartedAt != nil {
					t = row.StartedAt.UTC()
				} else if row.FinishedAt != nil {
					t = row.FinishedAt.UTC()
				}
				row.RequestedAt = &t
			}
			if err := tx.DeliveryAttempts.Insert(context.Background(), &row); err != nil {
				return fmt.Errorf("insert delivery attempt %s: %w", row.AttemptDelivery, err)
			}
		default:
			return fmt.Errorf("lookup delivery attempt %s: %w", attempt.AttemptDelivery, err)
		}
		return refreshDeliveryRootTx(tx, root, now)
	})
}

// RecordReplayQueued appends a queued manual replay attempt snapshot before
// publishing the replay event. It rejects concurrent replays of the same root
// delivery and is idempotent per replay delivery ID.
func (s *Store) RecordReplayQueued(record DeliveryRecord, attempt DeliveryAttempt) error {
	now := s.now()
	record.ProjectID = strings.TrimSpace(record.ProjectID)
	record.Delivery = strings.TrimSpace(record.Delivery)
	attempt.ProjectID = strings.TrimSpace(attempt.ProjectID)
	if attempt.ProjectID == "" {
		attempt.ProjectID = record.ProjectID
	}
	attempt.RootDelivery = strings.TrimSpace(attempt.RootDelivery)
	if attempt.RootDelivery == "" {
		attempt.RootDelivery = record.Delivery
	}
	attempt.AttemptDelivery = strings.TrimSpace(attempt.AttemptDelivery)
	if record.ProjectID == "" || record.Delivery == "" || attempt.AttemptDelivery == "" {
		return errors.New("replay record project, root delivery and attempt delivery are required")
	}
	if attempt.Trigger == "" {
		attempt.Trigger = "manual_replay"
	}
	attempt.Status = "queued"
	if attempt.ReplayOf == "" {
		attempt.ReplayOf = record.Delivery
	}
	if attempt.RequestedAt == nil {
		attempt.RequestedAt = &now
	}
	if record.ReceivedAt.IsZero() {
		record.ReceivedAt = now
	}
	return deliveryTx(s, func(tx *AppDB) error {
		root, err := ensureDeliveryRootTx(tx, record, now)
		if err != nil {
			return err
		}
		if existing, err := tx.DeliveryAttempts.Where(
			ant.Eq(&DeliveryAttempts.ProjectID, root.ProjectID),
			ant.Eq(&DeliveryAttempts.AttemptDelivery, attempt.AttemptDelivery),
		).First(context.Background()); err == nil {
			_ = existing
			return refreshDeliveryRootTx(tx, root, now)
		} else if !errors.Is(err, ant.ErrNotFound) {
			return fmt.Errorf("lookup replay attempt %s: %w", attempt.AttemptDelivery, err)
		}
		inProgress, err := tx.DeliveryAttempts.Where(
			ant.Eq(&DeliveryAttempts.ProjectID, root.ProjectID),
			ant.Eq(&DeliveryAttempts.RootDelivery, root.Delivery),
			ant.In(&DeliveryAttempts.Status, "queued", "processing", "running", "replaying"),
		).Count(context.Background())
		if err != nil {
			return fmt.Errorf("check replay in progress: %w", err)
		}
		if inProgress > 0 {
			return ErrDeliveryReplayInProgress
		}
		maxNo, err := maxAttemptNoTx(tx, root.ProjectID, root.Delivery)
		if err != nil {
			return err
		}
		attemptNo := maxNo + 1
		if maxNo == 0 {
			attemptNo = 2
		}
		row := attempt
		row.ID = 0
		row.ProjectID = root.ProjectID
		row.RootDelivery = root.Delivery
		row.AttemptNo = attemptNo
		row.CreatedAt = now
		row.UpdatedAt = now
		if row.UsageDelivery == "" {
			row.UsageDelivery = row.AttemptDelivery
		}
		if err := tx.DeliveryAttempts.Insert(context.Background(), &row); err != nil {
			return fmt.Errorf("insert replay attempt %s: %w", row.AttemptDelivery, err)
		}
		return refreshDeliveryRootTx(tx, root, now)
	})
}

func ensureDeliveryRootTx(tx *AppDB, record DeliveryRecord, now time.Time) (*DeliveryRecord, error) {
	ctx := context.Background()
	existing, err := tx.DeliveryRecords.Where(
		ant.Eq(&DeliveryRecords.ProjectID, record.ProjectID),
		ant.Eq(&DeliveryRecords.Delivery, record.Delivery),
	).First(ctx)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, ant.ErrNotFound) {
		return nil, fmt.Errorf("lookup delivery %s/%s: %w", record.ProjectID, record.Delivery, err)
	}
	row := record
	row.ID = 0
	row.ProjectID = strings.TrimSpace(row.ProjectID)
	row.Delivery = strings.TrimSpace(row.Delivery)
	if row.Repo == "" {
		row.Repo = ""
	}
	row.ReplayCount = 0
	row.LatestAttemptNo = 0
	row.LatestStatus = ""
	row.LatestReason = ""
	row.LatestWorkerID = ""
	row.LatestSessionID = ""
	row.LatestImplementationStatus = ""
	row.LatestClaimCommentID = 0
	row.LatestImplementationBranch = ""
	row.LatestImplementationOwner = ""
	row.LatestPRNumber = 0
	row.LatestPRURL = ""
	row.LatestLinkedIssues = ""
	row.CurrentReplyCommentID = 0
	row.OriginalReplyCommentID = 0
	row.ReplayInProgress = false
	row.LastProcessedAt = nil
	row.LastReplayedAt = nil
	row.CreatedAt = now
	row.UpdatedAt = now
	if err := tx.DeliveryRecords.Insert(ctx, &row); err != nil {
		return nil, fmt.Errorf("insert delivery %s/%s: %w", row.ProjectID, row.Delivery, err)
	}
	return &row, nil
}

func maxAttemptNoTx(tx *AppDB, projectID, rootDelivery string) (int, error) {
	rows, err := tx.DeliveryAttempts.Where(
		ant.Eq(&DeliveryAttempts.ProjectID, projectID),
		ant.Eq(&DeliveryAttempts.RootDelivery, rootDelivery),
	).OrderByDesc(&DeliveryAttempts.AttemptNo).Limit(1).All(context.Background())
	if err != nil {
		return 0, fmt.Errorf("list attempts for %s/%s: %w", projectID, rootDelivery, err)
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return rows[0].AttemptNo, nil
}

func refreshDeliveryRootTx(tx *AppDB, root *DeliveryRecord, now time.Time) error {
	ctx := context.Background()
	attempts, err := tx.DeliveryAttempts.Where(
		ant.Eq(&DeliveryAttempts.ProjectID, root.ProjectID),
		ant.Eq(&DeliveryAttempts.RootDelivery, root.Delivery),
	).OrderBy(&DeliveryAttempts.AttemptNo).All(ctx)
	if err != nil {
		return fmt.Errorf("list attempts for root %s/%s: %w", root.ProjectID, root.Delivery, err)
	}
	replayCount := 0
	latestAttemptNo := 0
	latestStatus := ""
	latestReason := ""
	latestWorkerID := ""
	latestSessionID := ""
	latestImplStatus := ""
	var latestClaimID int64
	latestBranch := ""
	latestOwner := ""
	latestPRNumber := 0
	latestPRURL := ""
	latestLinkedIssues := ""
	var lastProcessedAt *time.Time
	var lastReplayedAt *time.Time
	var originalReplyID int64
	var currentReplyID int64
	replayInProgress := false
	for _, a := range attempts {
		if a.Trigger != "" && a.Trigger != "initial" {
			replayCount++
			if a.RequestedAt != nil && (lastReplayedAt == nil || a.RequestedAt.After(*lastReplayedAt)) {
				t := a.RequestedAt.UTC()
				lastReplayedAt = &t
			}
		}
		if isInProgressAttemptStatus(a.Status) {
			replayInProgress = true
			continue
		}
		if !isTerminalAttemptStatus(a.Status) {
			continue
		}
		if a.AttemptNo >= latestAttemptNo {
			latestAttemptNo = a.AttemptNo
			latestStatus = a.Status
			latestReason = a.Reason
			latestWorkerID = a.WorkerID
			latestSessionID = a.SessionID
		}
		if strings.TrimSpace(a.ImplementationStatus) != "" {
			latestImplStatus = a.ImplementationStatus
		}
		if a.ClaimCommentID > 0 {
			latestClaimID = a.ClaimCommentID
		}
		if strings.TrimSpace(a.ImplementationBranch) != "" {
			latestBranch = a.ImplementationBranch
		}
		if strings.TrimSpace(a.ImplementationOwner) != "" {
			latestOwner = a.ImplementationOwner
		}
		if a.PRNumber > 0 {
			latestPRNumber = a.PRNumber
			latestPRURL = a.PRURL
		}
		if strings.TrimSpace(a.LinkedIssues) != "" {
			latestLinkedIssues = a.LinkedIssues
		}
		if a.FinishedAt != nil {
			t := a.FinishedAt.UTC()
			if lastProcessedAt == nil || t.After(*lastProcessedAt) {
				lastProcessedAt = &t
			}
		}
		if a.Status == "success" && a.ReplyCommentID > 0 {
			if originalReplyID == 0 {
				originalReplyID = a.ReplyCommentID
			}
			currentReplyID = a.ReplyCommentID
		}
	}
	if originalReplyID == 0 {
		originalReplyID = root.OriginalReplyCommentID
	}
	if currentReplyID == 0 {
		currentReplyID = root.CurrentReplyCommentID
	}
	updates := []ant.Assignment{
		ant.Set(&DeliveryRecords.ReplayCount, replayCount),
		ant.Set(&DeliveryRecords.LatestAttemptNo, latestAttemptNo),
		ant.Set(&DeliveryRecords.LatestStatus, latestStatus),
		ant.Set(&DeliveryRecords.LatestReason, latestReason),
		ant.Set(&DeliveryRecords.LatestWorkerID, latestWorkerID),
		ant.Set(&DeliveryRecords.LatestSessionID, latestSessionID),
		ant.Set(&DeliveryRecords.LatestImplementationStatus, latestImplStatus),
		ant.Set(&DeliveryRecords.LatestClaimCommentID, latestClaimID),
		ant.Set(&DeliveryRecords.LatestImplementationBranch, latestBranch),
		ant.Set(&DeliveryRecords.LatestImplementationOwner, latestOwner),
		ant.Set(&DeliveryRecords.LatestPRNumber, latestPRNumber),
		ant.Set(&DeliveryRecords.LatestPRURL, latestPRURL),
		ant.Set(&DeliveryRecords.LatestLinkedIssues, latestLinkedIssues),
		ant.Set(&DeliveryRecords.CurrentReplyCommentID, currentReplyID),
		ant.Set(&DeliveryRecords.OriginalReplyCommentID, originalReplyID),
		ant.Set(&DeliveryRecords.ReplayInProgress, replayInProgress),
		ant.Set(&DeliveryRecords.LastProcessedAt, lastProcessedAt),
		ant.Set(&DeliveryRecords.LastReplayedAt, lastReplayedAt),
		ant.Set(&DeliveryRecords.UpdatedAt, now),
	}
	if _, err := tx.DeliveryRecords.Where(ant.Eq(&DeliveryRecords.ID, root.ID)).Update(ctx, updates...); err != nil {
		return fmt.Errorf("refresh delivery root %s/%s: %w", root.ProjectID, root.Delivery, err)
	}
	return nil
}

// ListDeliveries returns long-term history records newest-updated first.
func (s *Store) ListDeliveries(filter DeliveryFilter, limit int) ([]DeliveryRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	ctx := context.Background()
	var conds []ant.Cond
	if project := strings.TrimSpace(filter.Project); project != "" {
		conds = append(conds, ant.Eq(&DeliveryRecords.ProjectID, project))
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		conds = append(conds, ant.Eq(&DeliveryRecords.LatestStatus, status))
	}
	if worker := strings.TrimSpace(filter.WorkerID); worker != "" {
		conds = append(conds, ant.Eq(&DeliveryRecords.LatestWorkerID, worker))
	}
	q := s.db.DeliveryRecords.Query()
	if len(conds) > 0 {
		q = q.Where(conds...)
	}
	rows, err := q.OrderByDesc(&DeliveryRecords.UpdatedAt).Limit(limit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list delivery history: %w", err)
	}
	out := make([]DeliveryRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	return out, nil
}

// GetDelivery returns one root record and its append-only attempt snapshots.
func (s *Store) GetDelivery(project, delivery string) (DeliveryRecord, []DeliveryAttempt, bool, error) {
	ctx := context.Background()
	project = strings.TrimSpace(project)
	delivery = strings.TrimSpace(delivery)
	if project == "" || delivery == "" {
		return DeliveryRecord{}, nil, false, nil
	}
	root, err := s.db.DeliveryRecords.Where(
		ant.Eq(&DeliveryRecords.ProjectID, project),
		ant.Eq(&DeliveryRecords.Delivery, delivery),
	).First(ctx)
	if errors.Is(err, ant.ErrNotFound) {
		return DeliveryRecord{}, nil, false, nil
	}
	if err != nil {
		return DeliveryRecord{}, nil, false, fmt.Errorf("get delivery %s/%s: %w", project, delivery, err)
	}
	attempts, err := s.db.DeliveryAttempts.Where(
		ant.Eq(&DeliveryAttempts.ProjectID, project),
		ant.Eq(&DeliveryAttempts.RootDelivery, delivery),
	).OrderBy(&DeliveryAttempts.AttemptNo).All(ctx)
	if err != nil {
		return DeliveryRecord{}, nil, false, fmt.Errorf("list attempts %s/%s: %w", project, delivery, err)
	}
	outAttempts := make([]DeliveryAttempt, 0, len(attempts))
	for _, a := range attempts {
		outAttempts = append(outAttempts, *a)
	}
	return *root, outAttempts, true, nil
}

// FindDeliveryReplyComment resolves the current successful bot reply comment
// for a root delivery (used by replay after the KV reply cache has expired).
func (s *Store) FindDeliveryReplyComment(delivery string) (int64, bool, error) {
	delivery = strings.TrimSpace(delivery)
	if delivery == "" {
		return 0, false, nil
	}
	rows, err := s.db.DeliveryRecords.Where(ant.Eq(&DeliveryRecords.Delivery, delivery)).Limit(1).All(context.Background())
	if err != nil {
		return 0, false, fmt.Errorf("find delivery %s: %w", delivery, err)
	}
	if len(rows) == 0 {
		return 0, false, nil
	}
	rec := rows[0]
	if rec.CurrentReplyCommentID <= 0 {
		return 0, false, nil
	}
	return rec.CurrentReplyCommentID, true, nil
}
