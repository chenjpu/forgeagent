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
	// ErrIgnoredReceiptNotFound is returned when no ignored receipt matches.
	ErrIgnoredReceiptNotFound = errors.New("ignored receipt not found")
	// ErrIgnoredReceiptHandled is returned when a receipt was already redelivered.
	ErrIgnoredReceiptHandled = errors.New("ignored receipt already handled")
)

// UpsertIgnoredReceipt records one replayable ignored webhook keyed by
// project + delivery. Re-delivery of the same ignored delivery is idempotent
// and never resets an already-redelivered receipt.
func (s *Store) UpsertIgnoredReceipt(rec IgnoredReceipt) error {
	rec.ProjectID = strings.TrimSpace(rec.ProjectID)
	rec.Delivery = strings.TrimSpace(rec.Delivery)
	if rec.ProjectID == "" || rec.Delivery == "" {
		return errors.New("ignored receipt project and delivery are required")
	}
	if strings.TrimSpace(rec.Status) == "" {
		rec.Status = "pending"
	}
	if rec.ReceivedAt.IsZero() {
		rec.ReceivedAt = s.now()
	} else {
		rec.ReceivedAt = rec.ReceivedAt.UTC()
	}
	now := s.now()
	ctx := context.Background()
	existing, err := s.db.IgnoredReceipts.Where(
		ant.Eq(&IgnoredReceipts.ProjectID, rec.ProjectID),
		ant.Eq(&IgnoredReceipts.Delivery, rec.Delivery),
	).First(ctx)
	if err == nil {
		// Preserve the lifecycle state and redelivery audit fields; only fill
		// metadata that was empty when the receipt was first observed.
		_, err = s.db.IgnoredReceipts.Where(ant.Eq(&IgnoredReceipts.ID, existing.ID)).Update(ctx,
			ant.Set(&IgnoredReceipts.Event, firstNonEmpty(rec.Event, existing.Event)),
			ant.Set(&IgnoredReceipts.Domain, firstNonEmpty(rec.Domain, existing.Domain)),
			ant.Set(&IgnoredReceipts.Number, firstNonZero(rec.Number, existing.Number)),
			ant.Set(&IgnoredReceipts.Kind, firstNonEmpty(rec.Kind, existing.Kind)),
			ant.Set(&IgnoredReceipts.Action, firstNonEmpty(rec.Action, existing.Action)),
			ant.Set(&IgnoredReceipts.Actor, firstNonEmpty(rec.Actor, existing.Actor)),
			ant.Set(&IgnoredReceipts.URL, firstNonEmpty(rec.URL, existing.URL)),
			ant.Set(&IgnoredReceipts.ReasonCode, firstNonEmpty(existing.ReasonCode, rec.ReasonCode)),
			ant.Set(&IgnoredReceipts.UpdatedAt, now),
		)
		if err != nil {
			return fmt.Errorf("update ignored receipt %s/%s: %w", rec.ProjectID, rec.Delivery, err)
		}
		return nil
	}
	if !errors.Is(err, ant.ErrNotFound) {
		return fmt.Errorf("lookup ignored receipt %s/%s: %w", rec.ProjectID, rec.Delivery, err)
	}
	row := rec
	row.ID = 0
	row.Status = "pending"
	row.RedeliveredDelivery = ""
	row.RedeliveredBy = ""
	row.RedeliveredAt = nil
	row.CreatedAt = now
	row.UpdatedAt = now
	if err := s.db.IgnoredReceipts.Insert(ctx, &row); err != nil {
		return fmt.Errorf("insert ignored receipt %s/%s: %w", rec.ProjectID, rec.Delivery, err)
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func firstNonZero(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// ListIgnoredReceipts returns replayable ignored receipts newest first.
func (s *Store) ListIgnoredReceipts(project string, limit int) ([]IgnoredReceipt, error) {
	if limit <= 0 {
		limit = 100
	}
	ctx := context.Background()
	q := s.db.IgnoredReceipts.Query()
	if p := strings.TrimSpace(project); p != "" {
		q = q.Where(ant.Eq(&IgnoredReceipts.ProjectID, p))
	}
	rows, err := q.OrderByDesc(&IgnoredReceipts.ReceivedAt).Limit(limit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list ignored receipts: %w", err)
	}
	out := make([]IgnoredReceipt, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	return out, nil
}

// GetIgnoredReceipt returns one replayable ignored receipt.
func (s *Store) GetIgnoredReceipt(project, delivery string) (IgnoredReceipt, bool, error) {
	project = strings.TrimSpace(project)
	delivery = strings.TrimSpace(delivery)
	if project == "" || delivery == "" {
		return IgnoredReceipt{}, false, nil
	}
	row, err := s.db.IgnoredReceipts.Where(
		ant.Eq(&IgnoredReceipts.ProjectID, project),
		ant.Eq(&IgnoredReceipts.Delivery, delivery),
	).First(context.Background())
	if errors.Is(err, ant.ErrNotFound) {
		return IgnoredReceipt{}, false, nil
	}
	if err != nil {
		return IgnoredReceipt{}, false, fmt.Errorf("get ignored receipt %s/%s: %w", project, delivery, err)
	}
	return *row, true, nil
}

// MarkIgnoredReceiptRedelivered atomically transitions a pending receipt to
// redelivered and records the newly published delivery and operator.
func (s *Store) MarkIgnoredReceiptRedelivered(project, delivery, newDelivery, actor string, at time.Time) (IgnoredReceipt, error) {
	project = strings.TrimSpace(project)
	delivery = strings.TrimSpace(delivery)
	newDelivery = strings.TrimSpace(newDelivery)
	if project == "" || delivery == "" || newDelivery == "" {
		return IgnoredReceipt{}, errors.New("project, delivery and redelivered delivery are required")
	}
	if at.IsZero() {
		at = s.now()
	} else {
		at = at.UTC()
	}
	actor = strings.TrimSpace(actor)
	ctx := context.Background()
	var out IgnoredReceipt
	err := deliveryTx(s, func(tx *AppDB) error {
		row, err := tx.IgnoredReceipts.Where(
			ant.Eq(&IgnoredReceipts.ProjectID, project),
			ant.Eq(&IgnoredReceipts.Delivery, delivery),
		).First(ctx)
		if errors.Is(err, ant.ErrNotFound) {
			return ErrIgnoredReceiptNotFound
		}
		if err != nil {
			return fmt.Errorf("lookup ignored receipt %s/%s: %w", project, delivery, err)
		}
		if strings.TrimSpace(row.Status) == "redelivered" && row.RedeliveredDelivery != "" {
			out = *row
			return ErrIgnoredReceiptHandled
		}
		if _, err := tx.IgnoredReceipts.Where(ant.Eq(&IgnoredReceipts.ID, row.ID)).Update(ctx,
			ant.Set(&IgnoredReceipts.Status, "redelivered"),
			ant.Set(&IgnoredReceipts.RedeliveredDelivery, newDelivery),
			ant.Set(&IgnoredReceipts.RedeliveredBy, actor),
			ant.Set(&IgnoredReceipts.RedeliveredAt, &at),
			ant.Set(&IgnoredReceipts.UpdatedAt, at),
		); err != nil {
			return fmt.Errorf("mark ignored receipt redelivered %s/%s: %w", project, delivery, err)
		}
		row.Status = "redelivered"
		row.RedeliveredDelivery = newDelivery
		row.RedeliveredBy = actor
		row.RedeliveredAt = &at
		out = *row
		return nil
	})
	return out, err
}

// PruneIgnoredReceipts removes receipts older than the retention cutoff.
func (s *Store) PruneIgnoredReceipts(before time.Time) (int64, error) {
	if before.IsZero() {
		return 0, nil
	}
	n, err := s.db.IgnoredReceipts.Where(ant.Lt(&IgnoredReceipts.ReceivedAt, before.UTC())).Delete(context.Background())
	if err != nil {
		return 0, fmt.Errorf("prune ignored receipts: %w", err)
	}
	return n, nil
}
