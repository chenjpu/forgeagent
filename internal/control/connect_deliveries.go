package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
)

func formatHistoryTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func formatHistoryTimeValue(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func protoDeliveryAttempt(a DeliveryAttemptRecord) *v1.DeliveryAttempt {
	return &v1.DeliveryAttempt{
		AttemptNo: int32(a.AttemptNo), AttemptDelivery: a.AttemptDelivery, Trigger: a.Trigger,
		ReplayOf: a.ReplayOf, RequestedBy: a.RequestedBy, RequestedAt: formatHistoryTime(a.RequestedAt),
		WorkerId: a.WorkerID, SessionId: a.SessionID, Status: a.Status,
		StartedAt: formatHistoryTime(a.StartedAt), FinishedAt: formatHistoryTime(a.FinishedAt),
		DurationMs: a.DurationMS, ErrorCode: a.ErrorCode, ErrorSummary: a.ErrorSummary,
		ReplyCommentId: a.ReplyCommentID, ReplyAction: a.ReplyAction, UsageDelivery: a.UsageDelivery,
	}
}

func protoDeliveryRecord(rec DeliveryHistoryRecord, attempts []DeliveryAttemptRecord) *v1.DeliveryRecord {
	out := &v1.DeliveryRecord{
		Project: rec.Project, Delivery: rec.Delivery, Repo: rec.Repo, Domain: rec.Domain,
		Number: int32(rec.Number), Kind: rec.Kind, Action: rec.Action, Actor: rec.Actor,
		Url: rec.URL, TriggerCommentId: rec.TriggerCommentID,
		ReceivedAt: formatHistoryTimeValue(rec.ReceivedAt), Status: rec.LatestStatus,
		WorkerId: rec.LatestWorkerID, SessionId: rec.LatestSessionID,
		ReplyCommentId: rec.CurrentReplyCommentID, OriginalReplyCommentId: rec.OriginalReplyCommentID,
		ReplayCount: int32(rec.ReplayCount), LatestAttemptNo: int32(rec.LatestAttemptNo),
		LastProcessedAt:  formatHistoryTime(rec.LastProcessedAt),
		LastReplayedAt:   formatHistoryTime(rec.LastReplayedAt),
		ReplayInProgress: rec.ReplayInProgress,
	}
	for _, a := range attempts {
		out.Attempts = append(out.Attempts, protoDeliveryAttempt(a))
	}
	return out
}

// ListDeliveries returns persisted long-term delivery history newest-updated
// first. NATS-only deployments report available=false.
func (h *connectService) ListDeliveries(ctx context.Context, req *v1.ListDeliveriesRequest) (*v1.ListDeliveriesResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	history, ok := h.s.deliveryHistory()
	if !ok {
		return &v1.ListDeliveriesResponse{Available: false}, nil
	}
	if err := h.s.SyncDeliveryHistory(ctx); err != nil {
		h.s.logf("control: sync delivery history before list failed: %v", err)
	}
	rows, err := history.ListDeliveryHistory(DeliveryHistoryQuery{
		Project:  strings.TrimSpace(req.GetProject()),
		Status:   strings.TrimSpace(req.GetStatus()),
		WorkerID: strings.TrimSpace(req.GetWorkerId()),
	}, clampLimit(req.GetLimit(), 100, 500))
	if err != nil {
		h.s.logf("control: list delivery history failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list delivery history")
	}
	resp := &v1.ListDeliveriesResponse{Available: true}
	for _, rec := range rows {
		resp.Deliveries = append(resp.Deliveries, protoDeliveryRecord(rec, nil))
	}
	return resp, nil
}

// GetDelivery returns one root record with its append-only attempts.
func (h *connectService) GetDelivery(ctx context.Context, req *v1.GetDeliveryRequest) (*v1.GetDeliveryResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	history, ok := h.s.deliveryHistory()
	if !ok {
		return &v1.GetDeliveryResponse{Available: false}, nil
	}
	project := strings.TrimSpace(req.GetProject())
	delivery := strings.TrimSpace(req.GetDelivery())
	if project == "" || delivery == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project and delivery are required")
	}
	if err := h.s.SyncDeliveryHistory(ctx); err != nil {
		h.s.logf("control: sync delivery history before get failed: %v", err)
	}
	rec, attempts, found, err := history.GetDeliveryHistory(project, delivery)
	if err != nil {
		h.s.logf("control: get delivery history %s/%s failed: %v", project, delivery, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load delivery history")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "delivery history not found")
	}
	return &v1.GetDeliveryResponse{
		Available: true,
		Delivery:  protoDeliveryRecord(rec, attempts),
	}, nil
}

// ReplayDelivery creates a manual replay from a long-term history record. The
// replay event is folded back into the same root record as a new queued
// attempt snapshot; no second root history row is created.
func (h *connectService) ReplayDelivery(ctx context.Context, req *v1.ReplayDeliveryRequest) (*v1.ReplayDeliveryResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	s := h.s
	history, ok := s.deliveryHistory()
	if !ok {
		return nil, connectErr(connect.CodeUnimplemented, "delivery history is not available on this backend")
	}
	projectID := strings.TrimSpace(req.GetProject())
	delivery := strings.TrimSpace(req.GetDelivery())
	if projectID == "" || delivery == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project and delivery are required")
	}
	if err := s.SyncDeliveryHistory(ctx); err != nil {
		s.logf("control: sync delivery history before replay failed: %v", err)
	}
	rec, attempts, found, err := history.GetDeliveryHistory(projectID, delivery)
	if err != nil {
		s.logf("control: load delivery history for replay failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load delivery history")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "delivery history not found")
	}
	if rec.ReplayInProgress {
		return nil, connectErr(connect.CodeFailedPrecondition, "replay already in progress")
	}
	for _, a := range attempts {
		if a.Status == "queued" || a.Status == "processing" || a.Status == "running" || a.Status == "replaying" {
			return nil, connectErr(connect.CodeFailedPrecondition, "replay already in progress")
		}
	}
	domain := strings.TrimSpace(rec.Domain)
	if domain == "" {
		domain = event.DomainIssue
	}
	number := rec.Number
	if number <= 0 {
		return nil, connectErr(connect.CodeFailedPrecondition, "delivery has no issue or pull request resource")
	}
	kind := strings.TrimSpace(rec.Kind)
	if kind == "" {
		kind = "comment"
	}
	action := strings.TrimSpace(rec.Action)
	if action == "" {
		action = "created"
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, projectID)
	if idx < 0 {
		return nil, connectErr(connect.CodeInvalidArgument, "project is not configured")
	}
	p := doc.Projects[idx]
	url := strings.TrimSpace(rec.URL)
	if url == "" {
		url = resourceURL(p, domain, number)
	}
	now := s.now()
	replayDelivery := fmt.Sprintf("replay-%d-%d", now.UnixNano(), s.replay.Add(1))
	replyCommentID := rec.CurrentReplyCommentID
	if replyCommentID <= 0 {
		_, replyCommentID = s.replayReplyTarget(delivery)
	}
	b := event.Event{
		Schema: event.SchemaV1, Delivery: replayDelivery, Provider: event.ProviderGitea,
		Project: p.ID, Repo: p.Repo, Domain: domain, Number: number,
		Kind: kind, Action: action, Actor: rec.Actor, URL: url,
		TS: now.Format(time.RFC3339), Replay: true,
		ReplayOf: rec.Delivery, ReplyCommentID: replyCommentID,
	}
	if err := b.Validate(); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid replay event: "+err.Error())
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to encode replay event")
	}
	subject, err := s.publishReplay(ctx, b, raw, "replay", "manual replay")
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, connectErr(connect.CodeDeadlineExceeded, "failed to publish replay event")
		}
		return nil, connectErr(connect.CodeUnavailable, "failed to publish replay event")
	}
	return &v1.ReplayDeliveryResponse{
		Status: "published", Delivery: b.Delivery, Subject: subject, Event: protoEventFromState(b),
	}, nil
}
