package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/gen/forgeagent/v1/forgeagentv1connect"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/opencode"
)

// UsageReport is one completed turn reported to the control plane. Token
// counts may be zero when the runtime omits usage metadata.
type UsageReport struct {
	Project      string
	Delivery     string
	SessionID    string
	Model        string
	InputTokens  int64
	OutputTokens int64
	DurationMS   int64
}

// reportWorkerUsage sends a best-effort usage report to the control plane
// with the worker bearer token. Errors only expose the Connect code, never the
// token or server message.
func reportWorkerUsage(ctx context.Context, cfg *Config, report UsageReport) error {
	if cfg == nil || !cfg.IsRegistrationMode() {
		return nil
	}
	token := strings.TrimSpace(cfg.WorkerTokenValue())
	if token == "" {
		return nil
	}
	controlURL := strings.TrimRight(strings.TrimSpace(cfg.ControlURL), "/")
	if controlURL == "" {
		return nil
	}
	httpClient := &http.Client{Timeout: 10 * time.Second}
	client := forgeagentv1connect.NewWorkerServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpClient, controlURL)),
	)
	callCtx, callInfo := connect.NewClientContext(ctx)
	callInfo.RequestHeader().Set("Authorization", "Bearer "+token)
	_, err := client.ReportUsage(callCtx, &v1.ReportUsageRequest{
		WorkerId:     strings.TrimSpace(cfg.WorkerID),
		Project:      report.Project,
		Delivery:     report.Delivery,
		SessionId:    report.SessionID,
		Model:        report.Model,
		InputTokens:  report.InputTokens,
		OutputTokens: report.OutputTokens,
		DurationMs:   report.DurationMS,
	})
	if err != nil {
		var cerr *connect.Error
		if errors.As(err, &cerr) {
			return fmt.Errorf("usage report rejected: %s", cerr.Code().String())
		}
		return fmt.Errorf("usage report failed: %w", err)
	}
	return nil
}

// reportUsage records per-turn usage in the background of a delivery. It is
// best-effort and must never fail the Gitea reply/turn.
func (s *Supervisor) reportUsage(b event.Event, sessionID, model string, durationMS int64, usage opencode.TurnUsage) {
	if s.cfg == nil || !s.cfg.IsRegistrationMode() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	report := UsageReport{
		Project:      b.Project,
		Delivery:     b.Delivery,
		SessionID:    sessionID,
		Model:        model,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		DurationMS:   durationMS,
	}
	if err := reportWorkerUsage(ctx, s.cfg, report); err != nil {
		s.logf("worker: report usage failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		return
	}
	s.logf("worker: usage reported key=%s delivery=%s input=%d output=%d duration_ms=%d",
		b.Key(), b.Delivery, usage.InputTokens, usage.OutputTokens, durationMS)
}
