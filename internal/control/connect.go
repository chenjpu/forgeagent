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
	"github.com/chenjpu/forgeagent/gen/forgeagent/v1/forgeagentv1connect"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/designrules"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

// connectService adapts the control Server to the ConnectRPC service handlers.
// The protobuf contract is the canonical API; legacy REST handlers remain for
// compatibility with existing scripts while the React console uses Connect.
type connectService struct {
	s *Server
}

var (
	_ forgeagentv1connect.SystemServiceHandler   = (*connectService)(nil)
	_ forgeagentv1connect.ProjectServiceHandler  = (*connectService)(nil)
	_ forgeagentv1connect.WebhookServiceHandler  = (*connectService)(nil)
	_ forgeagentv1connect.EventServiceHandler    = (*connectService)(nil)
	_ forgeagentv1connect.DeliveryServiceHandler = (*connectService)(nil)
	_ forgeagentv1connect.DLQServiceHandler      = (*connectService)(nil)
	_ forgeagentv1connect.WorkerServiceHandler   = (*connectService)(nil)
	_ forgeagentv1connect.StateServiceHandler    = (*connectService)(nil)
	_ forgeagentv1connect.ReplyServiceHandler    = (*connectService)(nil)
	_ forgeagentv1connect.AgentServiceHandler    = (*connectService)(nil)
	_ forgeagentv1connect.UsageServiceHandler    = (*connectService)(nil)
	_ forgeagentv1connect.AuditServiceHandler    = (*connectService)(nil)
	_ forgeagentv1connect.ConfigServiceHandler   = (*connectService)(nil)
)

func connectErr(code connect.Code, msg string) error {
	return connect.NewError(code, msg)
}

func clampLimit(limit, def, max int32) int {
	if limit <= 0 {
		return int(def)
	}
	if limit > max {
		return int(max)
	}
	return int(limit)
}

// ---- converters ----

func protoTriggersFromSettings(t settings.Triggers) *v1.Triggers {
	out := &v1.Triggers{
		MentionNames:        append([]string(nil), t.MentionNames...),
		SlashCommands:       append([]string(nil), t.SlashCommands...),
		Labels:              append([]string(nil), t.Labels...),
		OnAssign:            t.OnAssign,
		OnReviewRequest:     t.OnReviewRequest,
		OnPrOpen:            t.OnPROpen,
		OnPrSync:            t.OnPRSync,
		ReplyWithoutMention: t.ReplyWithoutMention,
	}
	if len(t.LabelPrompts) > 0 {
		out.LabelPrompts = make(map[string]string, len(t.LabelPrompts))
		for k, v := range t.LabelPrompts {
			out.LabelPrompts[k] = v
		}
	}
	return out
}

func settingsTriggersFromProto(t *v1.Triggers) settings.Triggers {
	if t == nil {
		return settings.Triggers{}
	}
	out := settings.Triggers{
		MentionNames:        append([]string(nil), t.GetMentionNames()...),
		SlashCommands:       append([]string(nil), t.GetSlashCommands()...),
		Labels:              append([]string(nil), t.GetLabels()...),
		OnAssign:            t.GetOnAssign(),
		OnReviewRequest:     t.GetOnReviewRequest(),
		OnPROpen:            t.GetOnPrOpen(),
		OnPRSync:            t.GetOnPrSync(),
		ReplyWithoutMention: t.GetReplyWithoutMention(),
	}
	if len(t.GetLabelPrompts()) > 0 {
		out.LabelPrompts = make(map[string]string, len(t.GetLabelPrompts()))
		for k, v := range t.GetLabelPrompts() {
			out.LabelPrompts[k] = v
		}
	}
	return out
}

func protoWorkflowFromSettings(w *settings.WorkflowConfig) *v1.WorkflowConfig {
	if w == nil {
		return nil
	}
	rules := designrules.DefaultRules()
	out := &v1.WorkflowConfig{
		Enabled: w.Enabled, ParticipantsOnly: w.ParticipantsOnly,
		SemanticIntentEnabled: w.SemanticIntentEnabled,
		ConfirmationRules: &v1.DesignConfirmationRules{
			StrongPhrases:    rules.StrongPhrases,
			PolitePhrases:    rules.PolitePhrases,
			NormalizePhrases: rules.NormalizePhrases,
			RejectPhrases:    rules.RejectPhrases,
			MaxRunes:         int32(rules.MaxRunes),
		},
	}
	if w.Design != nil {
		out.Design = &v1.DesignWorkflowConfig{
			InProgressLabel: w.Design.InProgressLabel,
			ReviewLabel:     w.Design.ReviewLabel,
			ApprovedLabel:   w.Design.ApprovedLabel,
			PlaceholderText: w.Design.PlaceholderText,
			Prompt:          w.Design.Prompt,
			ReviewPrompt:    w.Design.ReviewPrompt,
			StartCommands:   append([]string(nil), w.Design.StartCommands...),
			ConfirmCommands: append([]string(nil), w.Design.ConfirmCommands...),
		}
	}
	if w.Implementation != nil {
		out.Implementation = &v1.ImplementationWorkflowConfig{
			Enabled:    w.Implementation.Enabled,
			ClaimLabel: w.Implementation.ClaimLabel,
			Prompt:     w.Implementation.Prompt,
		}
	}
	if w.PR != nil {
		out.Pr = &v1.PRWorkflowConfig{
			ReviewLabel:      w.PR.ReviewLabel,
			AutoMerge:        w.PR.AutoMerge,
			AutoMergeDelay:   w.PR.AutoMergeDelay,
			MergeMethod:      w.PR.MergeMethod,
			SkipChecks:       w.PR.SkipChecks,
			Cleanup:          w.PR.Cleanup,
			LabelNewPr:       w.PR.LabelNewPR,
			DefaultAssignees: append([]string(nil), w.PR.DefaultAssignees...),
			DefaultReviewers: append([]string(nil), w.PR.DefaultReviewers...),
			HighRiskPaths:    append([]string(nil), w.PR.HighRiskPaths...),
			MergeCommands:    append([]string(nil), w.PR.MergeCommands...),
			Prompt:           w.PR.Prompt,
			PostMergePrompt:  w.PR.PostMergePrompt,
		}
	}
	return out
}

func settingsWorkflowFromProto(w *v1.WorkflowConfig) *settings.WorkflowConfig {
	if w == nil {
		return nil
	}
	out := &settings.WorkflowConfig{
		Enabled: w.GetEnabled(), ParticipantsOnly: w.GetParticipantsOnly(),
		SemanticIntentEnabled: w.GetSemanticIntentEnabled(),
	}
	if d := w.GetDesign(); d != nil {
		out.Design = &settings.DesignWorkflowConfig{
			InProgressLabel: d.GetInProgressLabel(),
			ReviewLabel:     d.GetReviewLabel(),
			ApprovedLabel:   d.GetApprovedLabel(),
			PlaceholderText: d.GetPlaceholderText(),
			Prompt:          d.GetPrompt(),
			ReviewPrompt:    d.GetReviewPrompt(),
			StartCommands:   append([]string(nil), d.GetStartCommands()...),
			ConfirmCommands: append([]string(nil), d.GetConfirmCommands()...),
		}
	}
	if impl := w.GetImplementation(); impl != nil {
		out.Implementation = &settings.ImplementationWorkflowConfig{
			Enabled:    impl.GetEnabled(),
			ClaimLabel: impl.GetClaimLabel(),
			Prompt:     impl.GetPrompt(),
		}
	}
	if p := w.GetPr(); p != nil {
		out.PR = &settings.PRWorkflowConfig{
			ReviewLabel:      p.GetReviewLabel(),
			AutoMerge:        p.GetAutoMerge(),
			AutoMergeDelay:   p.GetAutoMergeDelay(),
			MergeMethod:      p.GetMergeMethod(),
			SkipChecks:       p.GetSkipChecks(),
			Cleanup:          p.GetCleanup(),
			LabelNewPR:       p.GetLabelNewPr(),
			DefaultAssignees: append([]string(nil), p.GetDefaultAssignees()...),
			DefaultReviewers: append([]string(nil), p.GetDefaultReviewers()...),
			HighRiskPaths:    append([]string(nil), p.GetHighRiskPaths()...),
			MergeCommands:    append([]string(nil), p.GetMergeCommands()...),
			Prompt:           p.GetPrompt(),
			PostMergePrompt:  p.GetPostMergePrompt(),
		}
	}
	return out
}

// protoProjectView returns a secret-free project view for API responses.
func protoProjectView(p settings.Project) *v1.Project {
	out := &v1.Project{
		Id:          p.ID,
		Name:        p.Name,
		Provider:    p.Provider,
		GiteaUrl:    p.GiteaURL,
		Repo:        p.Repo,
		Paused:      p.Paused,
		Guardrails:  protoGuardrails(p.Guardrails),
		BotUsername: p.BotUsername,
		Agent:       p.Agent,
		Workdir:     p.Workdir,
		ToolProfile: p.ToolProfile,
		Model:       p.Model,
		Publish: &v1.PublishConfig{
			Enabled:      p.Publish.Enabled,
			BaseBranch:   p.Publish.BaseBranch,
			BranchPrefix: p.Publish.BranchPrefix,
		},
		Triggers:         protoTriggersFromSettings(p.Triggers),
		Workflow:         protoWorkflowFromSettings(p.Workflow),
		PrimaryWorker:    p.PrimaryWorker,
		StandbyWorkers:   append([]string(nil), p.StandbyWorkers...),
		TokenSet:         p.Token != "",
		BotTokenSet:      p.BotToken != "",
		WebhookSecretSet: p.WebhookSecret != "",
	}
	for _, r := range p.Permissions {
		out.Permissions = append(out.Permissions, &v1.PermissionRule{Action: r.Action, Resource: r.Resource, Effect: r.Effect})
	}
	return out
}

func settingsProjectFromProto(in *v1.Project) settings.Project {
	if in == nil {
		return settings.Project{}
	}
	out := settings.Project{
		ID:            in.GetId(),
		Name:          in.GetName(),
		Provider:      in.GetProvider(),
		GiteaURL:      in.GetGiteaUrl(),
		Repo:          in.GetRepo(),
		Paused:        in.GetPaused(),
		Guardrails:    guardrailsFromProto(in.GetGuardrails()),
		BotUsername:   in.GetBotUsername(),
		Token:         in.GetToken(),
		BotToken:      in.GetBotToken(),
		WebhookSecret: in.GetWebhookSecret(),
		Agent:         in.GetAgent(),
		Workdir:       in.GetWorkdir(),
		ToolProfile:   in.GetToolProfile(),
		Model:         in.GetModel(),
		Publish: settings.PublishConfig{
			Enabled:      in.GetPublish().GetEnabled(),
			BaseBranch:   in.GetPublish().GetBaseBranch(),
			BranchPrefix: in.GetPublish().GetBranchPrefix(),
		},
		Triggers:       settingsTriggersFromProto(in.GetTriggers()),
		Workflow:       settingsWorkflowFromProto(in.GetWorkflow()),
		PrimaryWorker:  in.GetPrimaryWorker(),
		StandbyWorkers: append([]string(nil), in.GetStandbyWorkers()...),
	}
	for _, r := range in.GetPermissions() {
		out.Permissions = append(out.Permissions, settings.PermissionRule{Action: r.GetAction(), Resource: r.GetResource(), Effect: r.GetEffect()})
	}
	return out
}

func protoEventFromState(b event.Event) *v1.Event {
	return &v1.Event{
		Schema: b.Schema, Delivery: b.Delivery, Provider: b.Provider, Project: b.Project,
		RepoId: b.RepoID, Repo: b.Repo, Domain: b.Domain, Number: int32(b.Number),
		Kind: b.Kind, Action: b.Action, Actor: b.Actor, Url: b.URL, Ts: b.TS, Replay: b.Replay,
		ReplayOf: b.ReplayOf, ReplyCommentId: b.ReplyCommentID,
		TriggerCommentId: b.TriggerCommentID,
	}
}

func protoHookEvent(ev state.HookEvent) *v1.HookEvent {
	return &v1.HookEvent{
		Time: ev.Time, Project: ev.Project, Delivery: ev.Delivery, Event: ev.Event,
		Status: ev.Status, Reason: ev.Reason, Subject: ev.Subject, Actor: ev.Actor,
		Kind: ev.Kind, Action: ev.Action, Domain: ev.Domain, Number: int32(ev.Number),
		WorkerState: ev.WorkerState, WorkerError: ev.WorkerError,
		WorkerErrorAt: ev.WorkerErrorAt, WorkerErrorSource: ev.WorkerErrorSource,
		ProcessingState: ev.ProcessingState, Url: ev.URL, WorkerId: ev.WorkerID,
	}
}

func protoDLQRecord(rec state.DLQRecord) *v1.DLQRecord {
	out := &v1.DLQRecord{
		Id: rec.ID, Delivery: rec.Delivery, Project: rec.Project, Key: rec.Key,
		Domain: rec.Domain, Number: int32(rec.Number), Kind: rec.Kind, Action: rec.Action,
		Reason: rec.Reason, Error: rec.Error, Attempts: int32(rec.Attempts),
		NumDelivered: rec.NumDelivered, Stream: rec.Stream, Consumer: rec.Consumer,
		StreamSeq: rec.StreamSeq, Subject: rec.Subject, FailedAt: rec.FailedAt,
	}
	out.Event = protoEventFromState(rec.Event)
	return out
}

func protoHook(h hookView) *v1.Hook {
	return &v1.Hook{
		Id: h.ID, Url: h.URL, Active: h.Active, Events: append([]string(nil), h.Events...),
		ContentType: h.ContentType, CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt,
	}
}

func protoWorkerSummary(sum *state.WorkerSummary) *v1.WorkerSummary {
	if sum == nil {
		return nil
	}
	out := &v1.WorkerSummary{
		PendingTotal:           int32(sum.PendingTotal),
		ProcessingKeys:         append([]string(nil), sum.ProcessingKeys...),
		LastReconcileAt:        sum.LastReconcileAt,
		LastReconcileChecked:   int32(sum.LastReconcileChecked),
		LastReconcileSubmitted: int32(sum.LastReconcileSubmitted),
	}
	if sum.Processing != nil {
		n := int32(*sum.Processing)
		out.Processing = &n
	}
	for _, s := range sum.Sessions {
		out.Sessions = append(out.Sessions, &v1.SessionSummary{
			Key: s.Key, Domain: s.Domain, Number: int32(s.Number), SessionId: s.SessionID,
			Title: s.Title, Deliveries: int32(s.Deliveries), LastCommentId: s.LastCommentID,
			UpdatedAt: s.UpdatedAt,
		})
	}
	for _, p := range sum.Pending {
		out.Pending = append(out.Pending, &v1.PendingSummary{
			Key: p.Key, Count: int32(p.Count), Deliveries: append([]string(nil), p.Deliveries...),
		})
	}
	for _, e := range sum.RecentErrors {
		out.RecentErrors = append(out.RecentErrors, &v1.WorkerError{
			Key: e.Key, Delivery: e.Delivery, Kind: e.Kind, Action: e.Action, Error: e.Error, At: e.At,
		})
	}
	return out
}

func protoWorker(w state.WorkerStatus) *v1.Worker {
	return &v1.Worker{
		WorkerId: w.WorkerID, Hostname: w.Hostname, Version: w.Version,
		Projects: append([]string(nil), w.Projects...), StartedAt: w.StartedAt,
		ActiveProjects:  append([]string(nil), w.ActiveProjects...),
		IntervalSeconds: int32(w.IntervalSeconds), Ts: w.TS, Online: w.Online,
		LastSeen: w.LastSeen, RemoteAddr: w.RemoteAddr, StaleAfterSeconds: int32(w.StaleAfterSecs),
		Summary:          protoWorkerSummary(w.Summary),
		VersionStatus:    w.VersionStatus,
		VersionWarning:   w.VersionWarning,
		ServerVersion:    w.ServerVersion,
		MinWorkerVersion: w.MinWorkerVersion,
		Compatible:       w.Compatible,
		Available:        w.Available,
		ObserveOnly:      w.ObserveOnly,
	}
}

func protoResourceCheckpoint(cp *state.ResourceCheckpoint) *v1.ResourceCheckpoint {
	if cp == nil {
		return nil
	}
	return &v1.ResourceCheckpoint{
		Version: int32(cp.Version), Goal: cp.Goal, Stage: cp.Stage,
		Confirmed:     append([]string(nil), cp.Confirmed...),
		OpenQuestions: append([]string(nil), cp.OpenQuestions...),
		KeyFiles:      append([]string(nil), cp.KeyFiles...),
		Verification:  append([]string(nil), cp.Verification...),
		NextSteps:     append([]string(nil), cp.NextSteps...),
		Branch:        cp.Branch, PullRequestUrl: cp.PullRequestURL,
		LastReplyId: cp.LastReplyID, LastReplyExcerpt: cp.LastReplyExcerpt,
		UpdatedAt: cp.UpdatedAt, UpdatedByDelivery: cp.UpdatedByDelivery, Source: cp.Source,
	}
}

func protoProjectLease(v projectLeaseView) *v1.ProjectLease {
	return &v1.ProjectLease{
		ProjectId: v.ProjectID, WorkerId: v.WorkerID, InstanceId: v.InstanceID,
		Hostname: v.Hostname, Epoch: v.Epoch, ExpiresAtMs: v.ExpiresAtMs,
		ExpiresAt: v.ExpiresAt, Active: v.Active,
	}
}

// ---- SystemService ----

func (h *connectService) Health(_ context.Context, _ *v1.HealthRequest) (*v1.HealthResponse, error) {
	return &v1.HealthResponse{Status: "ok", Version: version.Version}, nil
}

func (h *connectService) GetOverview(ctx context.Context, _ *v1.GetOverviewRequest) (*v1.GetOverviewResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	s := h.s
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	workers, _, err := s.listWorkersWithAgents()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list workers")
	}
	resources, err := s.backend.Resources()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list resources")
	}
	pendingByKey, err := s.backend.PendingByKey()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list pending events")
	}
	pendingTotal := 0
	for _, list := range pendingByKey {
		pendingTotal += len(list)
	}
	online := 0
	available := 0
	outdated := 0
	incompatible := 0
	var lastReconcileAt string
	var lastChecked, lastSubmitted int
	for _, wk := range workers {
		if wk.Online {
			online++
		}
		if wk.Available {
			available++
		}
		switch wk.VersionStatus {
		case version.StatusOutdated:
			outdated++
		case version.StatusUnsupported:
			incompatible++
		}
		if wk.Summary != nil && wk.Summary.LastReconcileAt != "" && wk.Summary.LastReconcileAt > lastReconcileAt {
			lastReconcileAt = wk.Summary.LastReconcileAt
			lastChecked = wk.Summary.LastReconcileChecked
			lastSubmitted = wk.Summary.LastReconcileSubmitted
		}
	}
	dlqTotal := 0
	if b, ok := s.dlqBackend(); ok {
		if records, derr := b.ListDLQ(500); derr == nil {
			dlqTotal = len(records)
		}
	}
	return &v1.GetOverviewResponse{
		Version: version.Version, Projects: uint32(len(doc.Projects)), ConfigRevision: doc.Revision,
		ConfigUpdatedAt: doc.UpdatedAt, WorkersTotal: uint32(len(workers)), WorkersOnline: uint32(online),
		Resources: uint32(len(resources)), Pending: uint32(pendingTotal), Dlq: uint32(dlqTotal),
		LastReconcileAt: lastReconcileAt, LastReconcileChecked: uint32(lastChecked),
		LastReconcileSubmitted: uint32(lastSubmitted),
		MinWorkerVersion:       h.s.cfg.MinWorkerVersionValue(),
		WorkersOutdated:        uint32(outdated),
		WorkersIncompatible:    uint32(incompatible),
		WorkersAvailable:       uint32(available),
	}, nil
}

// ---- ProjectService ----

func (h *connectService) ListProjects(ctx context.Context, _ *v1.ListProjectsRequest) (*v1.ListProjectsResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	doc, _, err := h.s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	out := make([]*v1.Project, 0, len(doc.Projects))
	for _, p := range doc.Projects {
		out = append(out, protoProjectView(p))
	}
	sortProjects(out)
	return &v1.ListProjectsResponse{Revision: doc.Revision, UpdatedAt: doc.UpdatedAt, Projects: out}, nil
}

func sortProjects(list []*v1.Project) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j-1].GetId() > list[j].GetId(); j-- {
			list[j-1], list[j] = list[j], list[j-1]
		}
	}
}

func (h *connectService) GetProject(ctx context.Context, req *v1.GetProjectRequest) (*v1.GetProjectResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(req.GetId())
	doc, _, err := h.s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	return &v1.GetProjectResponse{Project: protoProjectView(doc.Projects[idx])}, nil
}

func (h *connectService) PutProject(ctx context.Context, req *v1.PutProjectRequest) (*v1.PutProjectResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	s := h.s
	in := settingsProjectFromProto(req.GetProject())
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project id is required")
	}
	in.ID = id
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, id)
	if idx >= 0 {
		old := doc.Projects[idx]
		if isMasked(in.Token) {
			in.Token = old.Token
		}
		if isMasked(in.BotToken) {
			in.BotToken = old.BotToken
		}
		if isMasked(in.WebhookSecret) {
			in.WebhookSecret = old.WebhookSecret
		}
	}
	if token := defaultGiteaTokenFromEnv(); token != "" {
		in.Token = token
	}
	if err := validateProject(&in); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	if idx >= 0 {
		doc.Projects[idx] = in
	} else {
		doc.Projects = append(doc.Projects, in)
	}
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		s.logf("control: save platform config failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to save platform config")
	}
	s.audit(ctx, "project.save", "project:"+id, fmt.Sprintf("revision=%d created=%t", saved.Revision, idx < 0))
	s.logf("control: project %s saved (revision=%d, projects=%d)", id, saved.Revision, len(saved.Projects))
	return &v1.PutProjectResponse{Project: protoProjectView(in), Revision: saved.Revision, UpdatedAt: saved.UpdatedAt}, nil
}

func (h *connectService) DeleteProject(ctx context.Context, req *v1.DeleteProjectRequest) (*v1.DeleteProjectResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOwner); err != nil {
		return nil, err
	}
	s := h.s
	id := strings.TrimSpace(req.GetId())
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	doc.Projects = append(doc.Projects[:idx], doc.Projects[idx+1:]...)
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to save platform config")
	}
	resp := &v1.DeleteProjectResponse{Deleted: id, Revision: saved.Revision}
	if req.GetPurge() {
		n, err := s.backend.DeleteProjectState(id)
		if err != nil {
			s.logf("control: purge project %s state failed: %v", id, err)
			resp.PurgeError = "failed to purge project state"
		} else {
			resp.PurgedKeys = int32(n)
		}
	}
	s.audit(ctx, "project.delete", "project:"+id, fmt.Sprintf("revision=%d purge=%t", saved.Revision, req.GetPurge()))
	s.logf("control: project %s deleted (revision=%d)", id, saved.Revision)
	return resp, nil
}

func (h *connectService) GetWorkflowKit(ctx context.Context, req *v1.GetWorkflowKitRequest) (*v1.GetWorkflowKitResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(req.GetProjectId())
	if projectID == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project id is required")
	}
	doc, _, err := h.s.loadDoc()
	if err != nil {
		h.s.logf("control: load platform config for workflow kit failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, projectID)
	if idx < 0 {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	kit, err := buildWorkflowKitWithTemplates(doc.Projects[idx], doc.WorkflowKitTemplates, h.s.now())
	if err != nil {
		h.s.logf("control: build workflow kit for project %s failed: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to render workflow kit templates")
	}
	resp := &v1.GetWorkflowKitResponse{
		ProjectId:       kit.ProjectID,
		TemplateVersion: kit.TemplateVersion,
		GeneratedAt:     kit.GeneratedAt,
	}
	for _, l := range kit.Labels {
		resp.Labels = append(resp.Labels, &v1.WorkflowKitLabel{Name: l.Name, Color: l.Color, Description: l.Description})
	}
	for _, f := range kit.Files {
		resp.Files = append(resp.Files, &v1.WorkflowKitFile{Path: f.Path, Content: f.Content, Description: f.Description})
	}
	return resp, nil
}

func (h *connectService) CheckBot(ctx context.Context, req *v1.CheckBotRequest) (*v1.CheckBotResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	s := h.s
	id := strings.TrimSpace(req.GetId())
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	p := doc.Projects[idx]
	token, source, err := resolveBotCredential(p)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "bot credential unavailable: "+err.Error())
	}
	gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	acct, err := gc.CurrentUser(callCtx)
	if err != nil {
		s.logf("control: verify bot account failed project=%s source=%s: %v", p.ID, source, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to verify bot account via Gitea")
	}
	login := acct.EffectiveLogin()
	configured := strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
	matches := configured != "" && strings.EqualFold(configured, login)
	mention := ""
	if login != "" {
		mention = "@" + login
	} else if configured != "" {
		mention = "@" + configured
	}
	return &v1.CheckBotResponse{
		Project: p.ID, BotUsername: configured, Login: login, AccountId: acct.ID,
		Source: source, Matches: matches, Mention: mention,
	}, nil
}

// ---- WebhookService ----

func (s *Server) projectByID(id string) (settings.Project, bool, error) {
	doc, _, err := s.loadDoc()
	if err != nil {
		return settings.Project{}, false, err
	}
	idx := findProject(&doc, strings.TrimSpace(id))
	if idx < 0 {
		return settings.Project{}, false, nil
	}
	return doc.Projects[idx], true, nil
}

func (h *connectService) GetWebhook(ctx context.Context, req *v1.GetWebhookRequest) (*v1.GetWebhookResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	s := h.s
	p, found, err := s.projectByID(req.GetId())
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	gc, _, err := s.projectGiteaClient(p)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	hooks, err := gc.ListHooks(callCtx)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list Gitea hooks")
	}
	wantURL := s.defaultWebhookURL(p.ID)
	resp := &v1.GetWebhookResponse{
		Project: p.ID, WebhookUrl: wantURL, DefaultEvents: append([]string(nil), defaultHookEvents...),
	}
	for _, hk := range hooks {
		if hk.URL() == wantURL {
			resp.Hooks = append(resp.Hooks, protoHook(viewHook(hk)))
		}
	}
	resp.Configured = len(resp.Hooks) > 0
	return resp, nil
}

func (h *connectService) RegisterWebhook(ctx context.Context, req *v1.RegisterWebhookRequest) (*v1.RegisterWebhookResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	s := h.s
	p, found, err := s.projectByID(req.GetId())
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	gc, secret, err := s.projectGiteaClient(p)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	hookURL := strings.TrimSpace(req.GetUrl())
	if hookURL == "" {
		hookURL = s.defaultWebhookURL(p.ID)
	}
	if err := validateHTTPURL(hookURL); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "webhook url must be an absolute http(s) URL")
	}
	events := append([]string(nil), req.GetEvents()...)
	if len(events) == 0 {
		events = append([]string(nil), defaultHookEvents...)
	}
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hooks, err := gc.ListHooks(callCtx)
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list Gitea hooks")
	}
	var existing *gitea.Hook
	for i := range hooks {
		if hooks[i].URL() == hookURL {
			existing = &hooks[i]
			break
		}
	}
	action := "created"
	var hook *gitea.Hook
	if existing != nil {
		hook, err = gc.UpdateHook(callCtx, existing.ID, hookURL, secret, events, true)
		action = "updated"
	} else {
		hook, err = gc.CreateHook(callCtx, hookURL, secret, events)
	}
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to register Gitea webhook")
	}
	s.audit(ctx, "webhook.register", "project:"+p.ID, fmt.Sprintf("action=%s hook_id=%d", action, hook.ID))
	s.logf("control: webhook %s for project=%s hook_id=%d url=%s", action, p.ID, hook.ID, hookURL)
	return &v1.RegisterWebhookResponse{
		Action: action, Project: p.ID, WebhookUrl: hookURL, Hook: protoHook(viewHook(*hook)),
	}, nil
}

// ---- EventService ----

func (h *connectService) ListEvents(ctx context.Context, req *v1.ListEventsRequest) (*v1.ListEventsResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	events, err := h.s.backend.ListEvents(clampLimit(req.GetLimit(), 100, 500))
	if err != nil {
		h.s.logf("control: list events failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list events")
	}
	events = h.s.attachWorkerStates(events)
	events = h.s.attachEventErrors(events)
	events = h.s.attachProcessingStates(events)
	events = h.s.attachEventWorkers(events)
	events = h.s.attachEventURLs(events)
	resp := &v1.ListEventsResponse{}
	for _, ev := range events {
		resp.Events = append(resp.Events, protoHookEvent(ev))
	}
	return resp, nil
}

func (h *connectService) ReplayEvent(ctx context.Context, req *v1.ReplayEventRequest) (*v1.ReplayEventResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	s := h.s
	projectID := strings.TrimSpace(req.GetProject())
	domain := strings.TrimSpace(req.GetDomain())
	number := int(req.GetNumber())
	kind := strings.TrimSpace(req.GetKind())
	action := strings.TrimSpace(req.GetAction())
	actor := strings.TrimSpace(req.GetActor())
	url := req.GetUrl()
	deliveryLookup := req.GetDelivery()
	if deliveryLookup != "" && (projectID == "" || number == 0) {
		events, err := s.backend.ListEvents(500)
		if err != nil {
			return nil, connectErr(connect.CodeUnavailable, "failed to look up event")
		}
		for _, ev := range events {
			if ev.Delivery == deliveryLookup && ev.Project != "" && ev.Number > 0 {
				projectID, domain, number = ev.Project, ev.Domain, ev.Number
				kind, action, actor = ev.Kind, ev.Action, ev.Actor
				break
			}
		}
		if projectID == "" || number == 0 {
			return nil, connectErr(connect.CodeNotFound, "event delivery not found or has no resource")
		}
	}
	if domain == "" {
		domain = event.DomainIssue
	}
	if kind == "" {
		kind = "comment"
	}
	if action == "" {
		action = "created"
	}
	if number <= 0 {
		return nil, connectErr(connect.CodeInvalidArgument, "number is required")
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
	if strings.TrimSpace(url) == "" {
		url = resourceURL(p, domain, number)
	}
	now := s.now()
	delivery := fmt.Sprintf("replay-%d-%d", now.UnixNano(), s.replay.Add(1))
	replayOf, replyCommentID := s.replayReplyTarget(deliveryLookup)
	b := event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: p.ID, Repo: p.Repo, Domain: domain, Number: number,
		Kind: kind, Action: action, Actor: actor, URL: url,
		TS: now.Format(time.RFC3339), Replay: true,
		ReplayOf: replayOf, ReplyCommentID: replyCommentID,
		TriggerCommentID: triggerCommentIDFromURL(url),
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
	return &v1.ReplayEventResponse{
		Status: "published", Delivery: b.Delivery, Subject: subject, Event: protoEventFromState(b),
	}, nil
}

// ---- DLQService ----

func (h *connectService) ListDLQ(ctx context.Context, req *v1.ListDLQRequest) (*v1.ListDLQResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	b, ok := h.s.dlqBackend()
	if !ok {
		return &v1.ListDLQResponse{Supported: false}, nil
	}
	records, err := b.ListDLQ(clampLimit(req.GetLimit(), 100, 500))
	if err != nil {
		h.s.logf("control: list dlq failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list dead letters")
	}
	resp := &v1.ListDLQResponse{Supported: true}
	for _, rec := range records {
		resp.Records = append(resp.Records, protoDLQRecord(rec))
	}
	return resp, nil
}

func (h *connectService) GetDLQ(ctx context.Context, req *v1.GetDLQRequest) (*v1.GetDLQResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "dead-letter id is required")
	}
	b, ok := h.s.dlqBackend()
	if !ok {
		return nil, connectErr(connect.CodeUnimplemented, "dead-letter queue is not supported by this backend")
	}
	rec, found, err := b.GetDLQ(id)
	if err != nil {
		h.s.logf("control: get dlq %s failed: %v", id, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load dead letter")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "dead letter not found")
	}
	return &v1.GetDLQResponse{Record: protoDLQRecord(rec)}, nil
}

func (h *connectService) DeleteDLQ(ctx context.Context, req *v1.DeleteDLQRequest) (*v1.DeleteDLQResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "dead-letter id is required")
	}
	b, ok := h.s.dlqBackend()
	if !ok {
		return nil, connectErr(connect.CodeUnimplemented, "dead-letter queue is not supported by this backend")
	}
	if err := b.DeleteDLQ(id); err != nil {
		h.s.logf("control: delete dlq %s failed: %v", id, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to delete dead letter")
	}
	h.s.audit(ctx, "dlq.delete", "dlq:"+id, "")
	h.s.logf("control: dead letter deleted id=%s", id)
	return &v1.DeleteDLQResponse{Deleted: id}, nil
}

func (h *connectService) ReplayDLQ(ctx context.Context, req *v1.ReplayDLQRequest) (*v1.ReplayDLQResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	s := h.s
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "dead-letter id is required")
	}
	b, ok := s.dlqBackend()
	if !ok {
		return nil, connectErr(connect.CodeUnimplemented, "dead-letter queue is not supported by this backend")
	}
	rec, found, err := b.GetDLQ(id)
	if err != nil {
		s.logf("control: get dlq %s failed: %v", id, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load dead letter")
	}
	if !found {
		return nil, connectErr(connect.CodeNotFound, "dead letter not found")
	}
	stored := rec.Event
	projectID := strings.TrimSpace(stored.Project)
	if projectID == "" {
		projectID = strings.TrimSpace(rec.Project)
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
	domain := strings.TrimSpace(stored.Domain)
	if domain == "" {
		domain = strings.TrimSpace(rec.Domain)
	}
	if domain == "" {
		domain = event.DomainIssue
	}
	number := stored.Number
	if number <= 0 {
		number = rec.Number
	}
	kind := strings.TrimSpace(stored.Kind)
	if kind == "" {
		kind = strings.TrimSpace(rec.Kind)
	}
	if kind == "" {
		kind = "comment"
	}
	action := strings.TrimSpace(stored.Action)
	if action == "" {
		action = strings.TrimSpace(rec.Action)
	}
	if action == "" {
		action = "created"
	}
	now := s.now()
	delivery := fmt.Sprintf("replay-%d-%d", now.UnixNano(), s.replay.Add(1))
	originalDelivery := strings.TrimSpace(stored.ReplayOf)
	if originalDelivery == "" {
		originalDelivery = strings.TrimSpace(stored.Delivery)
	}
	if originalDelivery == "" {
		originalDelivery = strings.TrimSpace(rec.Delivery)
	}
	replayOf, replyCommentID := s.replayReplyTarget(originalDelivery)
	triggerCommentID := stored.TriggerCommentID
	if triggerCommentID <= 0 {
		triggerCommentID = triggerCommentIDFromURL(stored.URL)
	}
	nb := event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: p.ID, Repo: p.Repo, Domain: domain, Number: number,
		Kind: kind, Action: action, Actor: stored.Actor, URL: stored.URL,
		TS: now.Format(time.RFC3339), Replay: true,
		ReplayOf: replayOf, ReplyCommentID: replyCommentID,
		TriggerCommentID: triggerCommentID,
	}
	if strings.TrimSpace(nb.URL) == "" {
		nb.URL = resourceURL(p, domain, number)
	}
	if err := nb.Validate(); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid dead-letter event: "+err.Error())
	}
	raw, err := json.Marshal(nb)
	if err != nil {
		return nil, connectErr(connect.CodeInternal, "failed to encode replay event")
	}
	reason := "dlq replay"
	if rec.Reason != "" {
		reason += " (" + rec.Reason + ")"
	}
	subject, err := s.publishReplay(ctx, nb, raw, "dlq_replay", reason)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, connectErr(connect.CodeDeadlineExceeded, "failed to publish replay event")
		}
		return nil, connectErr(connect.CodeUnavailable, "failed to publish replay event")
	}
	return &v1.ReplayDLQResponse{
		Status: "published", Delivery: nb.Delivery, Subject: subject, Event: protoEventFromState(nb),
	}, nil
}

// ---- WorkerService ----

func (h *connectService) ListWorkers(ctx context.Context, _ *v1.ListWorkersRequest) (*v1.ListWorkersResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	workers, agents, err := h.s.listWorkersWithAgents()
	if err != nil {
		h.s.logf("control: list workers failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list workers")
	}
	resp := &v1.ListWorkersResponse{}
	for _, w := range workers {
		pw := protoWorker(w)
		if agent, ok := agents[w.WorkerID]; ok {
			pw.Registered = true
			pw.Disabled = agent.Disabled
			pw.Name = agent.Name
		}
		resp.Workers = append(resp.Workers, pw)
	}
	for _, lease := range h.s.projectLeaseViews() {
		resp.ProjectLeases = append(resp.ProjectLeases, protoProjectLease(lease))
	}
	doc, _, err := h.s.loadDoc()
	if err != nil {
		h.s.logf("control: load platform config failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if len(doc.Workers) > 0 {
		resp.Settings = make(map[string]*v1.WorkerSettings, len(doc.Workers))
		for id, ws := range doc.Workers {
			resp.Settings[id] = &v1.WorkerSettings{
				Projects: append([]string(nil), ws.Projects...),
				Model:    ws.Model,
				Role:     ws.Role,
				Mcp:      protoMcpConfig(ws.MCP),
			}
		}
	}
	return resp, nil
}

func (h *connectService) UpdateWorkerSettings(ctx context.Context, req *v1.UpdateWorkerSettingsRequest) (*v1.UpdateWorkerSettingsResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	id, err := settings.NormalizeWorkerID(req.GetWorkerId())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker id")
	}
	ws, err := settings.NormalizeWorkerSettings(settings.WorkerSettings{
		Projects: append([]string(nil), req.GetSettings().GetProjects()...),
		Model:    req.GetSettings().GetModel(),
		Role:     req.GetSettings().GetRole(),
		MCP:      mcpConfigFromProto(req.GetSettings().GetMcp()),
	})
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker settings: "+err.Error())
	}
	s := h.s
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if ws.MCP != nil {
		if ws.MCP.ClearToken {
			ws.MCP.Token = ""
		} else if isMasked(ws.MCP.Token) {
			if old := doc.Workers[id]; old.MCP != nil {
				ws.MCP.Token = old.MCP.Token
			}
		}
		ws.MCP.ClearToken = false
	}
	if len(ws.Projects) == 0 && ws.Model == "" && strings.TrimSpace(req.GetSettings().GetRole()) == "" && ws.MCP == nil {
		delete(doc.Workers, id)
	} else {
		if doc.Workers == nil {
			doc.Workers = map[string]settings.WorkerSettings{}
		}
		doc.Workers[id] = ws
	}
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		s.logf("control: save platform config failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to save platform config")
	}
	s.audit(ctx, "worker.update", "worker:"+id, fmt.Sprintf("revision=%d projects=%d model=%s", saved.Revision, len(ws.Projects), ws.Model))
	s.logf("control: worker %s settings saved (revision=%d, projects=%d, model=%s)", id, saved.Revision, len(ws.Projects), ws.Model)
	return &v1.UpdateWorkerSettingsResponse{
		Settings: &v1.WorkerSettings{
			Projects: append([]string(nil), ws.Projects...),
			Model:    ws.Model,
			Role:     ws.Role,
			Mcp:      protoMcpConfig(ws.MCP),
		},
		Revision: saved.Revision, UpdatedAt: saved.UpdatedAt,
	}, nil
}

func (h *connectService) DeleteWorker(ctx context.Context, req *v1.DeleteWorkerRequest) (*v1.DeleteWorkerResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "worker id is required")
	}
	if err := h.s.backend.DeleteWorker(id); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to delete worker")
	}
	h.s.audit(ctx, "worker.delete", "worker:"+id, "")
	return &v1.DeleteWorkerResponse{Deleted: id}, nil
}

// ---- StateService ----

func (h *connectService) GetState(ctx context.Context, _ *v1.GetStateRequest) (*v1.GetStateResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	s := h.s
	resources, err := s.backend.Resources()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list resources")
	}
	resp := &v1.GetStateResponse{}
	for key, rec := range resources {
		project, domain, number, _ := splitResourceKey(key)
		resp.Resources = append(resp.Resources, &v1.Resource{
			Key: key, Project: project, Domain: domain, Number: int32(number), SessionId: rec.SessionID,
			Title: rec.Title, Deliveries: int32(rec.Deliveries), LastCommentId: rec.LastCommentID,
			CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
			Branch: rec.Branch, PullRequestUrl: rec.PullRequestURL,
			SessionWorkerId: rec.SessionWorkerID, SessionInstanceId: rec.SessionInstanceID,
			ContextStartedAt: rec.ContextStartedAt, ContextTurns: int32(rec.ContextTurns),
			ContextStage: rec.ContextStage, ContextRotatedAt: rec.ContextRotatedAt,
			LastRotationReason: rec.LastRotationReason, Checkpoint: protoResourceCheckpoint(rec.Checkpoint),
			ApprovedBy: rec.ApprovedBy, ApprovedAt: rec.ApprovedAt, ApprovedRound: int32(rec.ApprovedRound),
			ApprovedCommentId: rec.ApprovedCommentID, ApprovedDesignCommentId: rec.ApprovedDesignCommentID,
		})
	}
	for i := 1; i < len(resp.Resources); i++ {
		for j := i; j > 0 && resp.Resources[j-1].GetKey() > resp.Resources[j].GetKey(); j-- {
			resp.Resources[j-1], resp.Resources[j] = resp.Resources[j], resp.Resources[j-1]
		}
	}
	pendingByKey, err := s.backend.PendingByKey()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to list pending events")
	}
	for key, list := range pendingByKey {
		for _, item := range list {
			project, domain, number, _ := splitResourceKey(key)
			resp.Pending = append(resp.Pending, &v1.Pending{
				Key: key, Project: project, Domain: domain, Number: int32(number),
				Delivery: item.Event.Delivery, Kind: item.Event.Kind, Action: item.Event.Action,
				Actor: item.Event.Actor, ReceivedAt: item.ReceivedAt, Seq: item.Seq,
			})
		}
	}
	for i := 1; i < len(resp.Pending); i++ {
		for j := i; j > 0; j-- {
			a, b := resp.Pending[j-1], resp.Pending[j]
			if a.GetSeq() < b.GetSeq() || (a.GetSeq() == b.GetSeq() && a.GetKey() <= b.GetKey()) {
				break
			}
			resp.Pending[j-1], resp.Pending[j] = b, a
		}
	}
	return resp, nil
}

func (h *connectService) ResetSession(ctx context.Context, req *v1.ResetSessionRequest) (*v1.ResetSessionResponse, error) {
	if _, err := requireRole(ctx, auth.RoleOperator); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(req.GetKey())
	if key == "" {
		if strings.TrimSpace(req.GetProject()) == "" || strings.TrimSpace(req.GetDomain()) == "" || req.GetNumber() <= 0 {
			return nil, connectErr(connect.CodeInvalidArgument, "key or project/domain/number is required")
		}
		key = fmt.Sprintf("%s/%s/%s/%d", event.ProviderGitea, strings.TrimSpace(req.GetProject()), strings.TrimSpace(req.GetDomain()), req.GetNumber())
	}
	if _, domain, number, ok := splitResourceKey(key); !ok || (domain != event.DomainIssue && domain != event.DomainPR) || number <= 0 {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid resource key")
	}
	if err := h.s.backend.ResetSession(key); err != nil {
		h.s.logf("control: reset session %s failed: %v", key, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to reset session mapping")
	}
	h.s.audit(ctx, "session.reset", "resource:"+key, "")
	h.s.logf("control: session mapping reset key=%s", key)
	return &v1.ResetSessionResponse{Status: "ok", Key: key}, nil
}

// ---- ReplyService ----

func (h *connectService) ListReplies(ctx context.Context, req *v1.ListRepliesRequest) (*v1.ListRepliesResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
		return nil, err
	}
	replies, err := h.s.backend.ListReplies(clampLimit(req.GetLimit(), 50, 500))
	if err != nil {
		h.s.logf("control: list replies failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list replies")
	}
	resp := &v1.ListRepliesResponse{}
	for _, r := range replies {
		resp.Replies = append(resp.Replies, &v1.Reply{
			Time: r.Time, WorkerId: r.WorkerID, Project: r.Project, Key: r.Key, Domain: r.Domain,
			Number: int32(r.Number), Delivery: r.Delivery, SessionId: r.SessionID,
			Bytes: int32(r.Bytes), Excerpt: r.Excerpt,
			CommentId: r.CommentID, ReplayOf: r.ReplayOf,
		})
	}
	return resp, nil
}
