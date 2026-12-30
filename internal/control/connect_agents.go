package control

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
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

func protoGuardrails(g *settings.GuardrailsConfig) *v1.Guardrails {
	if g == nil {
		return nil
	}
	return &v1.Guardrails{
		Disable:                g.Disable,
		MaxConcurrentTurns:     int32(g.MaxConcurrentTurns),
		MinTriggerInterval:     g.MinTriggerInterval,
		MaxTriggersPerMinute:   int32(g.MaxTriggersPerMinute),
		MaxTriggersPerDay:      int32(g.MaxTriggersPerDay),
		MaxConsecutiveFailures: int32(g.MaxConsecutiveFailures),
		Cooldown:               g.Cooldown,
	}
}

func guardrailsFromProto(in *v1.Guardrails) *settings.GuardrailsConfig {
	if in == nil {
		return nil
	}
	return &settings.GuardrailsConfig{
		Disable:                in.GetDisable(),
		MaxConcurrentTurns:     int(in.GetMaxConcurrentTurns()),
		MinTriggerInterval:     in.GetMinTriggerInterval(),
		MaxTriggersPerMinute:   int(in.GetMaxTriggersPerMinute()),
		MaxTriggersPerDay:      int(in.GetMaxTriggersPerDay()),
		MaxConsecutiveFailures: int(in.GetMaxConsecutiveFailures()),
		Cooldown:               in.GetCooldown(),
	}
}

func protoMcpConfig(in *settings.MCPConfig) *v1.McpConfig {
	if in == nil {
		return nil
	}
	return &v1.McpConfig{
		Enabled:      in.Enabled,
		ServerName:   in.ServerName,
		Url:          in.URL,
		TokenSet:     strings.TrimSpace(in.Token) != "",
		AllowedTools: append([]string(nil), in.AllowedTools...),
	}
}

func mcpConfigFromProto(in *v1.McpConfig) *settings.MCPConfig {
	if in == nil {
		return nil
	}
	return &settings.MCPConfig{
		Enabled:      in.GetEnabled(),
		ServerName:   in.GetServerName(),
		URL:          in.GetUrl(),
		Token:        in.GetToken(),
		AllowedTools: append([]string(nil), in.GetAllowedTools()...),
		ClearToken:   in.GetClearToken(),
	}
}

func protoAgentSettings(ws settings.AgentSettings) *v1.AgentSettings {
	return &v1.AgentSettings{
		Projects:   append([]string(nil), ws.Projects...),
		Model:      ws.Model,
		Role:       ws.Role,
		Guardrails: protoGuardrails(ws.Guardrails),
		Mcp:        protoMcpConfig(ws.MCP),
	}
}

func settingsFromProto(in *v1.AgentSettings) settings.AgentSettings {
	if in == nil {
		return settings.AgentSettings{}
	}
	return settings.AgentSettings{
		Projects:   append([]string(nil), in.GetProjects()...),
		Model:      in.GetModel(),
		Role:       in.GetRole(),
		Guardrails: guardrailsFromProto(in.GetGuardrails()),
		MCP:        mcpConfigFromProto(in.GetMcp()),
	}
}

// protoAgentView converts a stored agent record into a secret-free view.
// TokenHash is never copied into the response. w carries the latest worker
// heartbeat version/compatibility snapshot when available.
func protoAgentView(a state.AgentRecord, ws settings.AgentSettings, w *state.WorkerStatus) *v1.Agent {
	out := &v1.Agent{
		WorkerId:  a.WorkerID,
		Name:      a.Name,
		Disabled:  a.Disabled,
		TokenSet:  strings.TrimSpace(a.TokenHash) != "",
		TokenEnv:  agentTokenEnv(a.WorkerID),
		CreatedAt: a.CreatedAt,
		UpdatedAt: a.UpdatedAt,
		CreatedBy: a.CreatedBy,
		RotatedAt: a.RotatedAt,
		Settings:  protoAgentSettings(ws),
	}
	if w != nil {
		out.Version = w.Version
		out.Online = w.Online
		out.VersionStatus = w.VersionStatus
		out.VersionWarning = w.VersionWarning
		out.ServerVersion = w.ServerVersion
		out.MinWorkerVersion = w.MinWorkerVersion
		out.Compatible = w.Compatible
		out.Available = w.Available
		out.ObserveOnly = w.ObserveOnly
		out.LastSeen = w.LastSeen
	}
	return out
}

// unknownAgentWorker returns the synthetic compatibility view for an agent
// that has not connected yet.
func (s *Server) unknownAgentWorker(workerID string, disabled bool) *state.WorkerStatus {
	minVersion := s.cfg.MinWorkerVersionValue()
	return &state.WorkerStatus{
		WorkerHeartbeat: state.WorkerHeartbeat{
			WorkerID:         workerID,
			VersionStatus:    version.StatusUnknown,
			VersionWarning:   "worker has not reported a version yet",
			ServerVersion:    version.Version,
			MinWorkerVersion: minVersion,
		},
		Compatible: true,
		Available:  false,
	}
}

// agentViewWithWorker loads the latest worker snapshot for an agent mutation
// response and enriches it with current compatibility fields.
func (s *Server) agentViewWithWorker(a state.AgentRecord, ws settings.AgentSettings) *v1.Agent {
	var snapshot *state.WorkerStatus
	if workers, err := s.backend.ListWorkers(s.now()); err == nil {
		for i := range workers {
			if workers[i].WorkerID != a.WorkerID {
				continue
			}
			s.applyWorkerCompatibility(&workers[i], a.Disabled)
			cp := workers[i]
			snapshot = &cp
			break
		}
	}
	if snapshot == nil {
		snapshot = s.unknownAgentWorker(a.WorkerID, a.Disabled)
	}
	return protoAgentView(a, ws, snapshot)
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

func normalizedAgentSettings(doc settings.Document, workerID string) settings.AgentSettings {
	ws, err := settings.NormalizeWorkerSettings(doc.WorkerConfig(workerID))
	if err != nil {
		return settings.AgentSettings{Role: settings.AgentRoleViewer}
	}
	return ws
}

func agentManagedProjects(ws settings.AgentSettings, doc settings.Document) []string {
	if len(ws.Projects) > 0 {
		return append([]string(nil), ws.Projects...)
	}
	ids := make([]string, 0, len(doc.Projects))
	for _, p := range doc.Projects {
		ids = append(ids, p.ID)
	}
	return ids
}

type agentSettingsError struct {
	code    connect.Code
	message string
}

func (e *agentSettingsError) Error() string { return e.message }

// validateAgentSettings enforces project assignment rules, shared-project role
// consistency and the Gitea token permission intersection. A committer requires
// push permission on every managed project; a viewer requires pull (read). The
// role remains the capability ceiling, so a viewer with a push-capable token
// still stays read-only and never publishes.
func (s *Server) validateAgentSettings(ctx context.Context, doc settings.Document, agents []state.AgentRecord, targetID string, ws settings.AgentSettings) error {
	projectByID := make(map[string]settings.Project, len(doc.Projects))
	for _, p := range doc.Projects {
		projectByID[p.ID] = p
	}
	managed := agentManagedProjects(ws, doc)
	if len(ws.Projects) > 0 {
		for _, id := range ws.Projects {
			if _, ok := projectByID[id]; !ok {
				return &agentSettingsError{connect.CodeInvalidArgument, fmt.Sprintf("unknown project %q", id)}
			}
		}
	}

	targetManaged := make(map[string]bool, len(managed))
	for _, id := range managed {
		targetManaged[id] = true
	}
	for _, other := range agents {
		if other.WorkerID == targetID || other.Disabled {
			continue
		}
		otherWS := normalizedAgentSettings(doc, other.WorkerID)
		if otherWS.Role == ws.Role {
			continue
		}
		for _, id := range agentManagedProjects(otherWS, doc) {
			if targetManaged[id] {
				return &agentSettingsError{
					connect.CodeFailedPrecondition,
					fmt.Sprintf("project %q is shared with worker %q using role %q; workers on the same project must use the same role", id, other.WorkerID, otherWS.Role),
				}
			}
		}
	}

	if len(managed) == 0 {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	for _, id := range managed {
		p := projectByID[id]
		token, source, err := resolveBotCredential(p)
		if err != nil {
			s.logf("control: agent %s validation project=%s bot credential unavailable source=%s: %v", targetID, id, source, err)
			return &agentSettingsError{connect.CodeFailedPrecondition, fmt.Sprintf("project %q has no usable Gitea bot credential", id)}
		}
		gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo)
		if err != nil {
			s.logf("control: agent %s validation project=%s invalid gitea config: %v", targetID, id, err)
			return &agentSettingsError{connect.CodeFailedPrecondition, fmt.Sprintf("project %q has invalid Gitea configuration", id)}
		}
		repo, err := gc.GetRepository(callCtx)
		if err != nil {
			s.logf("control: agent %s validation project=%s gitea permission check failed: %v", targetID, id, err)
			return &agentSettingsError{connect.CodeUnavailable, fmt.Sprintf("failed to verify Gitea permissions for project %q", id)}
		}
		switch ws.Role {
		case settings.AgentRoleCommitter:
			if !repo.Permissions.Push || !repo.Permissions.Pull {
				return &agentSettingsError{connect.CodeFailedPrecondition, fmt.Sprintf("project %q bot token lacks push permission required by role %q", id, ws.Role)}
			}
		default:
			if !repo.Permissions.Pull {
				return &agentSettingsError{connect.CodeFailedPrecondition, fmt.Sprintf("project %q bot token lacks pull permission required by role %q", id, ws.Role)}
			}
		}
	}
	return nil
}

func (s *Server) validateAgentSettingsOrConnectErr(ctx context.Context, doc settings.Document, agents []state.AgentRecord, targetID string, ws settings.AgentSettings) error {
	if err := s.validateAgentSettings(ctx, doc, agents, targetID, ws); err != nil {
		var aerr *agentSettingsError
		if errors.As(err, &aerr) {
			return connectErr(aerr.code, aerr.message)
		}
		s.logf("control: validate agent %s settings failed: %v", targetID, err)
		return connectErr(connect.CodeUnavailable, "failed to validate agent settings")
	}
	return nil
}

func saveAgentSettings(doc *settings.Document, workerID string, ws settings.AgentSettings) {
	if doc.Workers == nil {
		doc.Workers = map[string]settings.AgentSettings{}
	}
	doc.Workers[workerID] = ws
}

func removeAgentSettings(doc *settings.Document, workerID string) bool {
	if doc.Workers == nil {
		return false
	}
	if _, ok := doc.Workers[workerID]; !ok {
		return false
	}
	delete(doc.Workers, workerID)
	if len(doc.Workers) == 0 {
		doc.Workers = nil
	}
	return true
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
	doc, _, err := h.s.loadDoc()
	if err != nil {
		h.s.logf("control: load platform config failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	workers, _, werr := h.s.listWorkersWithAgents()
	workerByID := make(map[string]*state.WorkerStatus, len(workers))
	if werr == nil {
		for i := range workers {
			cp := workers[i]
			workerByID[workers[i].WorkerID] = &cp
		}
	}
	resp := &v1.ListAgentsResponse{}
	for _, a := range agents {
		w := workerByID[a.WorkerID]
		if w == nil {
			w = h.s.unknownAgentWorker(a.WorkerID, a.Disabled)
		}
		resp.Agents = append(resp.Agents, protoAgentView(a, normalizedAgentSettings(doc, a.WorkerID), w))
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
	ws, err := settings.NormalizeAgentSettings(settingsFromProto(req.GetSettings()))
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid agent settings: "+err.Error())
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if _, exists, err := s.backend.GetAgent(workerID); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to check agent")
	} else if exists {
		return nil, connectErr(connect.CodeAlreadyExists, "agent already exists")
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	agents, err := s.backend.ListAgents()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list agents")
	}
	if err := s.validateAgentSettingsOrConnectErr(ctx, doc, agents, workerID, ws); err != nil {
		return nil, err
	}
	saveAgentSettings(&doc, workerID, ws)
	if _, err := s.backend.SavePlatformConfig(doc); err != nil {
		s.logf("control: create agent %s save settings failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to save agent settings")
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
	s.audit(ctx, "agent.create", "agent:"+workerID, fmt.Sprintf("role=%s projects=%d", ws.Role, len(ws.Projects)))
	s.logf("control: agent %s created by=%s role=%s projects=%d", workerID, actor.Username, ws.Role, len(ws.Projects))
	return &v1.CreateAgentResponse{Agent: s.agentViewWithWorker(rec, ws), Token: token}, nil
}

func (h *connectService) UpdateAgent(ctx context.Context, req *v1.UpdateAgentRequest) (*v1.UpdateAgentResponse, error) {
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
	ws, err := settings.NormalizeAgentSettings(settingsFromProto(req.GetSettings()))
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid agent settings: "+err.Error())
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	rec, found, err := s.backend.GetAgent(workerID)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if ws.MCP != nil {
		if ws.MCP.ClearToken {
			ws.MCP.Token = ""
		} else if isMasked(ws.MCP.Token) {
			if old := normalizedAgentSettings(doc, workerID); old.MCP != nil {
				ws.MCP.Token = old.MCP.Token
			}
		}
		ws.MCP.ClearToken = false
	}
	agents, err := s.backend.ListAgents()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list agents")
	}
	if !rec.Disabled {
		if err := s.validateAgentSettingsOrConnectErr(ctx, doc, agents, workerID, ws); err != nil {
			return nil, err
		}
	} else if len(ws.Projects) > 0 {
		for _, id := range ws.Projects {
			found := false
			for _, p := range doc.Projects {
				if p.ID == id {
					found = true
					break
				}
			}
			if !found {
				return nil, connectErr(connect.CodeInvalidArgument, fmt.Sprintf("unknown project %q", id))
			}
		}
	}
	saveAgentSettings(&doc, workerID, ws)
	if _, err := s.backend.SavePlatformConfig(doc); err != nil {
		s.logf("control: update agent %s save settings failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to save agent settings")
	}
	now := s.now().UTC().Format(time.RFC3339)
	rec.Name = name
	rec.UpdatedAt = now
	if err := s.backend.PutAgent(rec); err != nil {
		s.logf("control: update agent %s failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to update agent")
	}
	s.audit(ctx, "agent.update", "agent:"+workerID, fmt.Sprintf("role=%s projects=%d disabled=%t", ws.Role, len(ws.Projects), rec.Disabled))
	s.logf("control: agent %s updated by=%s role=%s projects=%d", workerID, actor.Username, ws.Role, len(ws.Projects))
	return &v1.UpdateAgentResponse{Agent: s.agentViewWithWorker(rec, ws)}, nil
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
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	s.audit(ctx, "agent.rotate_token", "agent:"+workerID, "")
	s.logf("control: agent %s token rotated by=%s", workerID, actor.Username)
	return &v1.RotateAgentTokenResponse{Agent: s.agentViewWithWorker(rec, normalizedAgentSettings(doc, workerID)), Token: token}, nil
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
	disabled := req.GetDisabled()
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	rec, found, err := s.backend.GetAgent(workerID)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if !disabled && rec.Disabled {
		agents, err := s.backend.ListAgents()
		if err != nil {
			return nil, connectErr(connect.CodeUnavailable, "failed to list agents")
		}
		ws := normalizedAgentSettings(doc, workerID)
		if err := s.validateAgentSettingsOrConnectErr(ctx, doc, agents, workerID, ws); err != nil {
			return nil, err
		}
	}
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
		s.audit(ctx, "agent.set_disabled", "agent:"+workerID, fmt.Sprintf("disabled=%t", disabled))
		s.logf("control: agent %s disabled=%t by=%s", workerID, disabled, actor.Username)
	}
	return &v1.SetAgentDisabledResponse{Agent: s.agentViewWithWorker(rec, normalizedAgentSettings(doc, workerID))}, nil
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
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if _, found, err := s.backend.GetAgent(workerID); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	} else if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if removeAgentSettings(&doc, workerID) {
		if _, err := s.backend.SavePlatformConfig(doc); err != nil {
			s.logf("control: delete agent %s settings failed: %v", workerID, err)
			return nil, connectErr(connect.CodeUnavailable, "failed to delete agent settings")
		}
	}
	if err := s.backend.DeleteAgent(workerID); err != nil {
		s.logf("control: delete agent %s failed: %v", workerID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to delete agent")
	}
	clearWorkerSnapshot(s, workerID)
	s.audit(ctx, "agent.delete", "agent:"+workerID, "")
	s.logf("control: agent %s deleted by=%s", workerID, actor.Username)
	return &v1.DeleteAgentResponse{Deleted: workerID}, nil
}

// ---- WorkerService.ReleaseProjectLease (manual failback) ----

func (h *connectService) ReleaseProjectLease(ctx context.Context, req *v1.ReleaseProjectLeaseRequest) (*v1.ReleaseProjectLeaseResponse, error) {
	actor, err := requireRole(ctx, auth.RoleOperator)
	if err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(req.GetProjectId())
	if !event.ValidProject(projectID) {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid project id")
	}
	admin, ok := h.s.backend.(ProjectLeaseAdminBackend)
	if !ok {
		return nil, connectErr(connect.CodeUnimplemented, "project lease release is not supported by this backend")
	}
	if err := admin.ForceReleaseProjectLease(projectID); err != nil {
		h.s.logf("control: force release project lease %s failed: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to release project lease")
	}
	h.s.audit(ctx, "project.lease.release", "project:"+projectID, "by="+actor.Username)
	h.s.logf("control: project lease force released project=%s by=%s", projectID, actor.Username)
	return &v1.ReleaseProjectLeaseResponse{ProjectId: projectID, Released: true}, nil
}

// ---- WorkerService.Bootstrap ----

// authenticateWorker validates a worker bearer token against the Agent
// registry and checks worker_id binding. Disabled tokens and worker_id
// mismatches return permission_denied; missing/unknown tokens return
// unauthenticated. The token is never logged or echoed.
func (h *connectService) authenticateWorker(ctx context.Context, workerID string, action string) (state.AgentRecord, error) {
	s := h.s
	header := ""
	if info, ok := connect.CallInfoForServerContext(ctx); ok && info.RequestHeader() != nil {
		header = info.RequestHeader().Get("Authorization")
	}
	token := auth.BearerToken(header)
	if token == "" {
		return state.AgentRecord{}, connectErr(connect.CodeUnauthenticated, "worker token required")
	}
	tokenHash := auth.HashSessionToken(token)
	rec, found, err := s.backend.GetAgentByTokenHash(tokenHash)
	if err != nil {
		s.logf("control: %s agent lookup failed: %v", action, err)
		return state.AgentRecord{}, connectErr(connect.CodeUnavailable, "failed to verify worker token")
	}
	if !found {
		return state.AgentRecord{}, connectErr(connect.CodeUnauthenticated, "invalid worker token")
	}
	if rec.Disabled {
		return state.AgentRecord{}, connectErr(connect.CodePermissionDenied, "worker token is disabled")
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" || workerID != rec.WorkerID {
		return state.AgentRecord{}, connectErr(connect.CodePermissionDenied, "worker_id does not match token")
	}
	return rec, nil
}

// Bootstrap exchanges a registered worker's bearer token for the shared
// NATS/KV/relay connection settings. The procedure is publicly reachable so
// the token is validated here; disabled tokens and worker_id mismatches return
// permission_denied (403) while missing/unknown tokens return unauthenticated
// (401). The token is never logged or echoed.
func (h *connectService) Bootstrap(ctx context.Context, req *v1.BootstrapRequest) (*v1.BootstrapResponse, error) {
	s := h.s
	rec, err := h.authenticateWorker(ctx, req.GetWorkerId(), "bootstrap")
	if err != nil {
		return nil, err
	}
	es := s.cfg.EventStreamConfig()
	guardrailsBackend := "kv"
	if b, ok := s.backend.(ProjectGuardBackend); ok && b.ProjectGuardsInDatabase() {
		guardrailsBackend = "database"
	}
	clientVersion := strings.TrimSpace(req.GetClientVersion())
	compat := version.Check(version.Version, s.cfg.MinWorkerVersionValue(), clientVersion)
	if compat.Status == version.StatusUnsupported {
		// Keep a snapshot so the console can show which worker was rejected for
		// an incompatible version, but never mark it online/available.
		if wb, ok := s.backend.(WorkerSnapshotBackend); ok {
			hb := state.WorkerHeartbeat{
				WorkerID:         rec.WorkerID,
				Version:          clientVersion,
				VersionStatus:    compat.Status,
				VersionWarning:   compat.Warning,
				ServerVersion:    compat.ServerVersion,
				MinWorkerVersion: compat.MinWorkerVersion,
			}
			if err := wb.UpsertWorker(hb, "", 60*time.Second, s.now()); err != nil {
				s.logf("control: persist incompatible bootstrap snapshot worker=%s failed: %v", rec.WorkerID, err)
			}
		}
		s.logf("control: worker %s bootstrap rejected unsupported version=%s min=%s",
			rec.WorkerID, compat.WorkerVersion, compat.MinWorkerVersion)
	} else {
		if compat.Warning != "" {
			s.logf("control: worker %s bootstrap version_status=%s warning=%s",
				rec.WorkerID, compat.Status, compat.Warning)
		}
		s.logf("control: worker %s bootstrapped guardrails_backend=%s", rec.WorkerID, guardrailsBackend)
	}
	return &v1.BootstrapResponse{
		WorkerId:          rec.WorkerID,
		NatsUrl:           s.cfg.NATSURLDisplay(),
		KvPrefix:          s.cfg.KVPrefix,
		RelayUrl:          s.cfg.WebhookBaseURL,
		EventTtl:          es.EventTTL.String(),
		AckWait:           es.AckWait.String(),
		MaxDeliver:        int32(es.MaxDeliver),
		DlqTtl:            s.cfg.DLQRetention().String(),
		SweepInterval:     s.cfg.SweepPeriod().String(),
		InflightTtl:       s.cfg.InflightTTL().String(),
		NatsUsername:      s.cfg.NATSUsernameValue(),
		GuardrailsBackend: guardrailsBackend,
		ServerVersion:     compat.ServerVersion,
		MinWorkerVersion:  compat.MinWorkerVersion,
		VersionStatus:     compat.Status,
		VersionWarning:    compat.Warning,
	}, nil
}
