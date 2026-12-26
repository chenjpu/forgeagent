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
	"github.com/chenjpu/forgeagent/internal/state"
)

const (
	// GuardrailsBackendKV is the NATS JetStream KV shared guardrails fallback.
	GuardrailsBackendKV = "kv"
	// GuardrailsBackendDatabase directs workers to call the control-plane
	// WorkerService project guardrail RPCs backed by the relational database.
	GuardrailsBackendDatabase = "database"

	guardRPCTimeout = 10 * time.Second
)

// controlProjectGuard implements state.ProjectGuardStore by calling the
// control plane's database-backed WorkerService RPCs. Worker bearer auth is
// sent only in the Authorization header and errors expose only the Connect
// code, never the token or server message.
type controlProjectGuard struct {
	client   forgeagentv1connect.WorkerServiceClient
	workerID string
	token    string
}

// NewControlProjectGuard builds a remote shared guardrail store for a
// registered worker. It must only be used when Bootstrap reported the
// database guardrails backend.
func NewControlProjectGuard(cfg *Config) (state.ProjectGuardStore, error) {
	if cfg == nil || !cfg.IsRegistrationMode() {
		return nil, errors.New("control project guard requires control_url")
	}
	token := strings.TrimSpace(cfg.WorkerTokenValue())
	if token == "" {
		return nil, errors.New("control project guard requires worker token")
	}
	workerID := strings.TrimSpace(cfg.WorkerID)
	if workerID == "" {
		return nil, errors.New("control project guard requires worker_id")
	}
	controlURL := strings.TrimRight(strings.TrimSpace(cfg.ControlURL), "/")
	httpClient := &http.Client{Timeout: guardRPCTimeout}
	client := forgeagentv1connect.NewWorkerServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpClient, controlURL)),
	)
	return &controlProjectGuard{client: client, workerID: workerID, token: token}, nil
}

func (g *controlProjectGuard) callContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), guardRPCTimeout)
	ctx, callInfo := connect.NewClientContext(ctx)
	callInfo.RequestHeader().Set("Authorization", "Bearer "+g.token)
	return ctx, cancel
}

func guardRPCError(action string, err error) error {
	if err == nil {
		return nil
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return fmt.Errorf("project guard %s rejected: %s", action, cerr.Code().String())
	}
	return fmt.Errorf("project guard %s failed: %w", action, err)
}

func guardPolicyToProto(policy state.ProjectGuardPolicy) *v1.Guardrails {
	interval := policy.MinTriggerInterval.String()
	if policy.MinTriggerInterval < 0 {
		interval = "0s"
	}
	cooldown := policy.Cooldown.String()
	if policy.Cooldown <= 0 {
		// Empty lets the control plane apply the default cooldown instead of
		// failing validation on an explicit 0s.
		cooldown = ""
	}
	return &v1.Guardrails{
		MaxConcurrentTurns:     int32(policy.MaxConcurrent),
		MinTriggerInterval:     interval,
		MaxTriggersPerMinute:   int32(policy.MaxPerMinute),
		MaxTriggersPerDay:      int32(policy.MaxPerDay),
		MaxConsecutiveFailures: int32(policy.MaxFailures),
		Cooldown:               cooldown,
	}
}

func (g *controlProjectGuard) AdmitProjectGuard(project, key, delivery string, policy state.ProjectGuardPolicy, _ time.Time, slotTTL time.Duration) (string, bool, string, error) {
	ctx, cancel := g.callContext()
	defer cancel()
	resp, err := g.client.AdmitProjectGuard(ctx, &v1.AdmitProjectGuardRequest{
		WorkerId:    g.workerID,
		Project:     project,
		ResourceKey: key,
		Delivery:    delivery,
		Policy:      guardPolicyToProto(policy),
		SlotTtlMs:   slotTTL.Milliseconds(),
	})
	if err != nil {
		return "", false, "", guardRPCError("admit", err)
	}
	if !resp.GetAvailable() {
		return "", false, "", errors.New("project guard database backend unavailable")
	}
	return resp.GetSlotId(), resp.GetAllowed(), resp.GetReason(), nil
}

func (g *controlProjectGuard) ReleaseProjectGuard(project, slotID string) error {
	if strings.TrimSpace(project) == "" || strings.TrimSpace(slotID) == "" {
		return nil
	}
	ctx, cancel := g.callContext()
	defer cancel()
	_, err := g.client.ReleaseProjectGuard(ctx, &v1.ReleaseProjectGuardRequest{
		WorkerId: g.workerID,
		Project:  project,
		SlotId:   slotID,
	})
	return guardRPCError("release", err)
}

func (g *controlProjectGuard) RecordProjectGuardSuccess(project string) error {
	if strings.TrimSpace(project) == "" {
		return nil
	}
	ctx, cancel := g.callContext()
	defer cancel()
	_, err := g.client.RecordProjectGuardSuccess(ctx, &v1.RecordProjectGuardSuccessRequest{
		WorkerId: g.workerID,
		Project:  project,
	})
	return guardRPCError("success", err)
}

func (g *controlProjectGuard) RecordProjectGuardFailure(project string, _ time.Time, maxFailures int, cooldown time.Duration) (bool, error) {
	if strings.TrimSpace(project) == "" || maxFailures <= 0 {
		return false, nil
	}
	ctx, cancel := g.callContext()
	defer cancel()
	resp, err := g.client.RecordProjectGuardFailure(ctx, &v1.RecordProjectGuardFailureRequest{
		WorkerId:               g.workerID,
		Project:                project,
		MaxConsecutiveFailures: int32(maxFailures),
		CooldownMs:             cooldown.Milliseconds(),
	})
	if err != nil {
		return false, guardRPCError("failure", err)
	}
	if !resp.GetAvailable() {
		return false, nil
	}
	return resp.GetTripped(), nil
}
