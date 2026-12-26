package control

import (
	"context"
	"strings"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
)

// ReportUsage records one completed model turn reported by a registered
// worker. The worker bearer token and worker_id are verified here; the worker
// identity always comes from the token record, never from the request body.
func (h *connectService) ReportUsage(ctx context.Context, req *v1.ReportUsageRequest) (*v1.ReportUsageResponse, error) {
	s := h.s
	rec, err := h.authenticateWorker(ctx, req.GetWorkerId(), "usage report")
	if err != nil {
		return nil, err
	}
	entry := UsageEntry{
		Project:      strings.TrimSpace(req.GetProject()),
		WorkerID:     rec.WorkerID,
		Delivery:     strings.TrimSpace(req.GetDelivery()),
		SessionID:    strings.TrimSpace(req.GetSessionId()),
		Model:        strings.TrimSpace(req.GetModel()),
		InputTokens:  req.GetInputTokens(),
		OutputTokens: req.GetOutputTokens(),
		DurationMS:   req.GetDurationMs(),
	}
	if entry.Project == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project is required")
	}
	if entry.InputTokens < 0 || entry.OutputTokens < 0 || entry.DurationMS < 0 {
		return nil, connectErr(connect.CodeInvalidArgument, "usage metrics must not be negative")
	}
	if len(entry.Project) > 128 || len(entry.Delivery) > 256 || len(entry.SessionID) > 256 || len(entry.Model) > 256 {
		return nil, connectErr(connect.CodeInvalidArgument, "usage metadata field is too long")
	}
	sink, ok := s.backend.(UsageBackend)
	if !ok {
		// NATS-only mode has no relational usage table; accept as no-op so
		// workers do not log spurious failures.
		return &v1.ReportUsageResponse{Recorded: false}, nil
	}
	if err := sink.RecordUsage(entry); err != nil {
		s.logf("control: record usage failed worker=%s project=%s delivery=%s: %v", entry.WorkerID, entry.Project, entry.Delivery, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to record usage")
	}
	return &v1.ReportUsageResponse{Recorded: true}, nil
}
