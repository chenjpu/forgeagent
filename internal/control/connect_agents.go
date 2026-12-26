package control

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

// ---- AgentService (owner/admin only) ----

func agentTokenEnv(workerID string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(workerID)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	suffix := strings.Trim(b.String(), "_")
	if len(suffix) > 40 {
		suffix = strings.TrimRight(suffix[:40], "_")
	}
	if suffix == "" {
		suffix = "WORKER"
	}
	return "FORGEAGENT_WORKER_TOKEN_" + suffix
}

// protoAgentView converts a stored agent record into a secret-free view.
// TokenHash is never copied into the response.
func protoAgentView(a state.AgentRecord) *v1.Agent {
	return &v1.Agent{
		WorkerId:  a.WorkerID,
		Name:      a.Name,
		Disabled:  a.Disabled,
		TokenSet:  strings.TrimSpace(a.TokenHash) != "",
		TokenEnv:  agentTokenEnv(a.WorkerID),
		CreatedAt: a.CreatedAt,
		UpdatedAt: a.UpdatedAt,
		CreatedBy: a.CreatedBy,
		RotatedAt: a.RotatedAt,
	}
}

func normalizeAgentName(raw, fallback string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		name = fallback
	}
	if len(name) > 128 {
		return "", fmt.Errorf("agent name is too long")
	}
	return name, nil
}

// clearWorkerSnapshot removes the relay heartbeat snapshot for a worker whose
// agent token was just rotated, disabled or deleted, so stale online state does
// not linger until the heartbeat TTL expires. Failures are logged only since
// the agent change itself has already been persisted.
func clearWorkerSnapshot(s *Server, workerID string) {
	if err := s.backend.DeleteWorker(workerID); err != nil {
		s.logf("control: clear worker snapshot %s failed: %v", workerID, err)
	}
}

func (h *connectService) ListAgents(ctx context.Context, _ *v1.ListAgentsRequest) (*v1.ListAgentsResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	agents, err := h.s.backend.ListAgents()
	if err != nil {
		h.s.logf("control: list agents failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list agents")
	}
	resp := &v1.ListAgentsResponse{}
	for _, a := range agents {
		resp.Agents = append(resp.Agents, protoAgentView(a))
	}
	return resp, nil
}

func (h *connectService) CreateAgent(ctx context.Context, req *v1.CreateAgentRequest) (*v1.CreateAgentResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	workerID, err := settings.NormalizeWorkerID(req.GetWorkerId())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker_id")
	}
	name, err := normalizeAgentName(req.GetName(), workerID)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	if _, exists, err := s.backend.GetAgent(workerID); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to check agent")
	} else if exists {
		return nil, connectErr(connect.CodeAlreadyExists, "agent already exists")
	}
	token, tokenHash, err := auth.NewSessionToken()
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to generate agent token")
	}
	now := s.now().UTC().Format(time.RFC3339)
	rec := state.AgentRecord{
		WorkerID: workerID, Name: name, TokenHash: tokenHash,
		CreatedAt: now, UpdatedAt: now, CreatedBy: actor.Username,
	}
	if err := s.backend.PutAgent(rec); err != nil {
		s.logf("control: create agent %s failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to create agent")
	}
	s.logf("control: agent %s created by=%s", workerID, actor.Username)
	return &v1.CreateAgentResponse{Agent: protoAgentView(rec), Token: token}, nil
}

func (h *connectService) RotateAgentToken(ctx context.Context, req *v1.RotateAgentTokenRequest) (*v1.RotateAgentTokenResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	workerID, err := settings.NormalizeWorkerID(req.GetWorkerId())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker_id")
	}
	rec, found, err := s.backend.GetAgent(workerID)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	token, tokenHash, err := auth.NewSessionToken()
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to generate agent token")
	}
	now := s.now().UTC().Format(time.RFC3339)
	rec.TokenHash = tokenHash
	rec.UpdatedAt = now
	rec.RotatedAt = now
	if err := s.backend.PutAgent(rec); err != nil {
		s.logf("control: rotate agent %s token failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to rotate agent token")
	}
	clearWorkerSnapshot(s, workerID)
	s.logf("control: agent %s token rotated by=%s", workerID, actor.Username)
	return &v1.RotateAgentTokenResponse{Agent: protoAgentView(rec), Token: token}, nil
}

func (h *connectService) SetAgentDisabled(ctx context.Context, req *v1.SetAgentDisabledRequest) (*v1.SetAgentDisabledResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	workerID, err := settings.NormalizeWorkerID(req.GetWorkerId())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker_id")
	}
	rec, found, err := s.backend.GetAgent(workerID)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	disabled := req.GetDisabled()
	if rec.Disabled != disabled {
		rec.Disabled = disabled
		rec.UpdatedAt = s.now().UTC().Format(time.RFC3339)
		if err := s.backend.PutAgent(rec); err != nil {
			s.logf("control: update agent %s failed: %v", workerID, err)
			return nil, connectErr(connect.CodeUnavailable, "failed to update agent")
		}
		if disabled {
			clearWorkerSnapshot(s, workerID)
		}
		s.logf("control: agent %s disabled=%t by=%s", workerID, disabled, actor.Username)
	}
	return &v1.SetAgentDisabledResponse{Agent: protoAgentView(rec)}, nil
}

func (h *connectService) DeleteAgent(ctx context.Context, req *v1.DeleteAgentRequest) (*v1.DeleteAgentResponse, error) {
	s := h.s
	actor, err := requireRole(ctx, auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	workerID, err := settings.NormalizeWorkerID(req.GetWorkerId())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker_id")
	}
	if _, found, err := s.backend.GetAgent(workerID); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	} else if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	if err := s.backend.DeleteAgent(workerID); err != nil {
		s.logf("control: delete agent %s failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to delete agent")
	}
	clearWorkerSnapshot(s, workerID)
	s.logf("control: agent %s deleted by=%s", workerID, actor.Username)
	return &v1.DeleteAgentResponse{Deleted: workerID}, nil
}

// ---- WorkerService.Bootstrap ----

// Bootstrap exchanges a registered worker's bearer token for the shared
// NATS/KV/relay connection settings. The procedure is publicly reachable so
// the token is validated here; disabled tokens and worker_id mismatches return
// permission_denied (403) while missing/unknown tokens return unauthenticated
// (401). The token is never logged or echoed.
func (h *connectService) Bootstrap(ctx context.Context, req *v1.BootstrapRequest) (*v1.BootstrapResponse, error) {
	s := h.s
	header := ""
	if info, ok := connect.CallInfoForServerContext(ctx); ok && info.RequestHeader() != nil {
		header = info.RequestHeader().Get("Authorization")
	}
	token := auth.BearerToken(header)
	if token == "" {
		return nil, connectErr(connect.CodeUnauthenticated, "worker token required")
	}
	tokenHash := auth.HashSessionToken(token)
	rec, found, err := s.backend.GetAgentByTokenHash(tokenHash)
	if err != nil {
		s.logf("control: bootstrap agent lookup failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to verify worker token")
	}
	if !found {
		return nil, connectErr(connect.CodeUnauthenticated, "invalid worker token")
	}
	if rec.Disabled {
		return nil, connectErr(connect.CodePermissionDenied, "worker token is disabled")
	}
	workerID := strings.TrimSpace(req.GetWorkerId())
	if workerID == "" || workerID != rec.WorkerID {
		return nil, connectErr(connect.CodePermissionDenied, "worker_id does not match token")
	}
	es := s.cfg.EventStreamConfig()
	s.logf("control: worker %s bootstrapped", rec.WorkerID)
	return &v1.BootstrapResponse{
		WorkerId:      rec.WorkerID,
		NatsUrl:       s.cfg.NATSURL,
		KvPrefix:      s.cfg.KVPrefix,
		RelayUrl:      s.cfg.WebhookBaseURL,
		EventTtl:      es.EventTTL.String(),
		AckWait:       es.AckWait.String(),
		MaxDeliver:    int32(es.MaxDeliver),
		DlqTtl:        s.cfg.DLQRetention().String(),
		SweepInterval: s.cfg.SweepPeriod().String(),
		InflightTtl:   s.cfg.InflightTTL().String(),
	}, nil
}
