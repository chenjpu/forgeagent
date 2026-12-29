package control

import (
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/database"
)

const ignoredReceiptRetention = 7 * 24 * time.Hour

// IgnoredReceiptRecord is one replayable relay-ignored webhook (normalized
// metadata only, never raw payload/comment text).
type IgnoredReceiptRecord struct {
	ProjectID           string
	Delivery            string
	Event               string
	Domain              string
	Number              int
	Kind                string
	Action              string
	Actor               string
	URL                 string
	ReasonCode          string
	ReceivedAt          time.Time
	Status              string
	RedeliveredDelivery string
	RedeliveredBy       string
	RedeliveredAt       *time.Time
}

// IgnoredReceiptBackend persists replayable ignored receipts and their
// redelivery lifecycle. NATS-only deployments do not implement it.
type IgnoredReceiptBackend interface {
	UpsertIgnoredReceipt(rec IgnoredReceiptRecord) error
	ListIgnoredReceipts(project string, limit int) ([]IgnoredReceiptRecord, error)
	GetIgnoredReceipt(project, delivery string) (IgnoredReceiptRecord, bool, error)
	MarkIgnoredReceiptRedelivered(project, delivery, newDelivery, actor string, at time.Time) (IgnoredReceiptRecord, error)
	PruneIgnoredReceipts(before time.Time) (int64, error)
}

func ignoredReceiptFromDB(r database.IgnoredReceipt) IgnoredReceiptRecord {
	return IgnoredReceiptRecord{
		ProjectID: r.ProjectID, Delivery: r.Delivery, Event: r.Event, Domain: r.Domain,
		Number: r.Number, Kind: r.Kind, Action: r.Action, Actor: r.Actor, URL: r.URL,
		ReasonCode: r.ReasonCode, ReceivedAt: r.ReceivedAt, Status: r.Status,
		RedeliveredDelivery: r.RedeliveredDelivery, RedeliveredBy: r.RedeliveredBy,
		RedeliveredAt: r.RedeliveredAt,
	}
}

func ignoredReceiptToDB(r IgnoredReceiptRecord) database.IgnoredReceipt {
	return database.IgnoredReceipt{
		ProjectID: r.ProjectID, Delivery: r.Delivery, Event: r.Event, Domain: r.Domain,
		Number: r.Number, Kind: r.Kind, Action: r.Action, Actor: r.Actor, URL: r.URL,
		ReasonCode: r.ReasonCode, ReceivedAt: r.ReceivedAt, Status: r.Status,
		RedeliveredDelivery: r.RedeliveredDelivery, RedeliveredBy: r.RedeliveredBy,
		RedeliveredAt: r.RedeliveredAt,
	}
}

// UpsertIgnoredReceipt persists one replayable ignored receipt.
func (b *DBBackend) UpsertIgnoredReceipt(rec IgnoredReceiptRecord) error {
	return b.db.UpsertIgnoredReceipt(ignoredReceiptToDB(rec))
}

// ListIgnoredReceipts returns replayable ignored receipts newest first.
func (b *DBBackend) ListIgnoredReceipts(project string, limit int) ([]IgnoredReceiptRecord, error) {
	rows, err := b.db.ListIgnoredReceipts(project, limit)
	if err != nil {
		return nil, err
	}
	out := make([]IgnoredReceiptRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, ignoredReceiptFromDB(row))
	}
	return out, nil
}

// GetIgnoredReceipt returns one replayable ignored receipt.
func (b *DBBackend) GetIgnoredReceipt(project, delivery string) (IgnoredReceiptRecord, bool, error) {
	row, found, err := b.db.GetIgnoredReceipt(project, delivery)
	if err != nil || !found {
		return IgnoredReceiptRecord{}, found, err
	}
	return ignoredReceiptFromDB(row), true, nil
}

// MarkIgnoredReceiptRedelivered records the new accepted delivery produced by
// a manual redelivery.
func (b *DBBackend) MarkIgnoredReceiptRedelivered(project, delivery, newDelivery, actor string, at time.Time) (IgnoredReceiptRecord, error) {
	row, err := b.db.MarkIgnoredReceiptRedelivered(project, delivery, newDelivery, actor, at)
	return ignoredReceiptFromDB(row), err
}

// PruneIgnoredReceipts deletes receipts older than the retention cutoff.
func (b *DBBackend) PruneIgnoredReceipts(before time.Time) (int64, error) {
	return b.db.PruneIgnoredReceipts(before)
}

func (s *Server) ignoredReceipts() (IgnoredReceiptBackend, bool) {
	b, ok := s.backend.(IgnoredReceiptBackend)
	return b, ok
}

// replayableIgnoreReasonCode maps a relay ignore reason to the small allowlist
// of reasons that can be redelivered after the condition is resolved.
func replayableIgnoreReasonCode(reason string) string {
	lower := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case strings.Contains(lower, "project paused"):
		return "project_paused"
	default:
		return ""
	}
}
