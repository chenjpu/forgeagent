package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

type statusPRCacheEntry struct {
	number  int
	expires time.Time
}

const (
	statusPRResolveTimeout = 10 * time.Second
	statusPRPositiveTTL    = 5 * time.Minute
	statusPRNegativeTTL    = 30 * time.Second
	statusEventDedupeTTL   = 15 * time.Second
)

// Server serves the webhook ingress, the worker heartbeat API and the recent
// webhook audit feed.
type Server struct {
	cfg        *Config
	mu         sync.RWMutex
	projects   map[string]*ProjectConfig
	pub        Publisher
	logger     *log.Logger
	dedupe     *dedupeCache
	coord      Coord
	now        func() time.Time
	statusMu   sync.Mutex
	statusPRs  map[string]statusPRCacheEntry
	statusSeen map[string]time.Time
}

// NewServer creates a relay server backed by an in-memory coordinator. pub is
// usually a NATSPublisher.
func NewServer(cfg *Config, pub Publisher, logger *log.Logger) (*Server, error) {
	return NewServerWithCoord(cfg, pub, nil, logger)
}

// NewServerWithCoord creates a relay server with the given coordinator
// (normally a *state.KVStore connected to JetStream). A nil coord falls back
// to memory-only storage.
func NewServerWithCoord(cfg *Config, pub Publisher, coord Coord, logger *log.Logger) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("relay config is nil")
	}
	if pub == nil {
		return nil, errors.New("relay publisher is nil")
	}
	if cfg.dedupeTTL <= 0 {
		cfg.dedupeTTL = 24 * time.Hour
	}
	if cfg.publishTimeout <= 0 {
		cfg.publishTimeout = 5 * time.Second
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	if coord == nil {
		coord = newMemoryCoord()
	}
	s := &Server{
		cfg:        cfg,
		projects:   make(map[string]*ProjectConfig, len(cfg.Projects)),
		pub:        pub,
		logger:     logger,
		dedupe:     newDedupeCache(cfg.dedupeTTL, 10000),
		coord:      coord,
		now:        func() time.Time { return time.Now().UTC() },
		statusPRs:  make(map[string]statusPRCacheEntry),
		statusSeen: make(map[string]time.Time),
	}
	if err := s.ApplyProjects(cfg.Projects); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) project(id string) (*ProjectConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.projects[id]
	return p, ok
}

func (s *Server) projectCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.projects)
}

// ApplyProjects atomically replaces the active project map. It is used at
// startup and by the KV config watcher for hot reloads. Invalid projects are
// skipped (and logged) instead of rejecting the whole set, so one incomplete
// project cannot take webhook ingress offline for every other project.
func (s *Server) ApplyProjects(projects []ProjectConfig) error {
	next := make(map[string]*ProjectConfig, len(projects))
	for i := range projects {
		p := projects[i]
		if err := validateProject(&p); err != nil {
			s.logf("relay: skipping invalid project %q: %v", p.ID, err)
			continue
		}
		if _, dup := next[p.ID]; dup {
			s.logf("relay: skipping duplicate project %q", p.ID)
			continue
		}
		cp := p
		next[p.ID] = &cp
	}
	s.mu.Lock()
	s.projects = next
	s.mu.Unlock()
	return nil
}

func validateProject(p *ProjectConfig) error {
	p.ID = strings.TrimSpace(p.ID)
	p.Repo = strings.TrimSpace(p.Repo)
	p.GiteaURL = strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
	p.BotUsername = strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
	if !event.ValidProject(p.ID) {
		return fmt.Errorf("invalid project id %q", p.ID)
	}
	provider, err := settings.NormalizeProvider(p.Provider)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Provider = provider
	if _, _, err := event.OwnerRepo(p.Repo); err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	if p.GiteaURL != "" {
		u, err := url.ParseRequestURI(p.GiteaURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("project %q has invalid gitea_url", p.ID)
		}
	} else {
		return fmt.Errorf("project %q: gitea_url is required", p.ID)
	}
	guardrails, err := settings.NormalizeGuardrails(p.Guardrails)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Guardrails = guardrails
	p.WebhookSecret = strings.TrimSpace(p.WebhookSecret)
	if p.WebhookSecret == "" {
		return fmt.Errorf("project %q: webhook_secret is required", p.ID)
	}
	return nil
}

func statusEventKey(projectID string, st gitea.CommitStatus) string {
	return projectID + ":" + strings.ToLower(strings.TrimSpace(st.SHA)) + ":" +
		strings.ToLower(strings.TrimSpace(st.Context)) + ":" + strings.ToLower(strings.TrimSpace(st.State))
}

// statusEventDuplicate reports whether the same commit, context and state was
// recently accepted. Different contexts still pass so the final context that
// makes combined status successful is never dropped.
func (s *Server) statusEventDuplicate(projectID string, st gitea.CommitStatus, now time.Time) bool {
	key := statusEventKey(projectID, st)
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	expires, ok := s.statusSeen[key]
	return ok && now.Before(expires)
}

func (s *Server) markStatusEventSeen(projectID string, st gitea.CommitStatus, now time.Time) {
	key := statusEventKey(projectID, st)
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if len(s.statusSeen) > 512 {
		for k, expires := range s.statusSeen {
			if !now.Before(expires) {
				delete(s.statusSeen, k)
			}
		}
	}
	s.statusSeen[key] = now.Add(statusEventDedupeTTL)
}

// resolveStatusPR maps a commit status SHA to an open pull request number.
// Results (including short negative results) are cached per project and SHA so
// multiple commit contexts for the same head do not hammer the Gitea API.
func (s *Server) resolveStatusPR(ctx context.Context, project *ProjectConfig, sha string) (int, error) {
	sha = strings.TrimSpace(sha)
	if project == nil || sha == "" {
		return 0, nil
	}
	cacheKey := project.ID + ":" + strings.ToLower(sha)
	now := s.now()
	s.statusMu.Lock()
	if entry, ok := s.statusPRs[cacheKey]; ok && now.Before(entry.expires) {
		number := entry.number
		s.statusMu.Unlock()
		return number, nil
	}
	s.statusMu.Unlock()

	token := strings.TrimSpace(project.BotToken)
	if token == "" {
		token = strings.TrimSpace(project.Token)
	}
	if token == "" {
		return 0, errors.New("project Gitea token is empty")
	}
	gc, err := gitea.NewClient(project.GiteaURL, token, project.Repo)
	if err != nil {
		return 0, err
	}
	pr, err := gc.FindOpenPullRequestBySHA(ctx, sha)
	if err != nil {
		return 0, err
	}
	number := 0
	if pr != nil && pr.Number > 0 {
		number = pr.Number
	}
	ttl := statusPRNegativeTTL
	if number > 0 {
		ttl = statusPRPositiveTTL
	}
	s.statusMu.Lock()
	if len(s.statusPRs) > 512 {
		for key, entry := range s.statusPRs {
			if !s.now().Before(entry.expires) {
				delete(s.statusPRs, key)
			}
		}
	}
	s.statusPRs[cacheKey] = statusPRCacheEntry{number: number, expires: s.now().Add(ttl)}
	s.statusMu.Unlock()
	return number, nil
}

// replyPausedMention best-effort replies in Gitea when a human explicitly
// @mentions the bot while the project is paused (webhooks are otherwise
// ignored at ingress and never reach a worker).
func (s *Server) replyPausedMention(ctx context.Context, project *ProjectConfig, b event.Event, eventType string, payload []byte) {
	if b.Kind != "comment" || b.TriggerCommentID <= 0 {
		return
	}
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "issue_comment", "pull_request_comment":
	default:
		return
	}
	body := gitea.PayloadCommentBody(payload)
	if strings.TrimSpace(body) == "" || !gitea.MentionsBot(body, project.BotUsername, project.Triggers.MentionNames) {
		return
	}
	token := strings.TrimSpace(project.BotToken)
	if token == "" {
		token = strings.TrimSpace(project.Token)
	}
	if token == "" {
		return
	}
	gc, err := gitea.NewClient(project.GiteaURL, token, project.Repo)
	if err != nil {
		s.logf("relay: paused mention reply client project=%s delivery=%s failed: %v", project.ID, b.Delivery, err)
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	marker := fmt.Sprintf("<!-- forgeagent:v1 delivery=%s msg=paused-%s worker_id=relay -->", b.Delivery, b.Delivery)
	if comments, err := gc.ListComments(callCtx, b.Number); err == nil {
		for _, c := range comments {
			if strings.Contains(c.Body, "<!-- forgeagent:v1 delivery="+b.Delivery+" ") {
				return
			}
		}
	}
	reply := fmt.Sprintf("这条 @ 指令未被处理：项目当前处于暂停状态。\n\n建议：请联系管理员在控制台解除项目暂停后重试。\n\n%s", marker)
	if _, err := gc.CreateComment(callCtx, b.Number, reply); err != nil {
		s.logf("relay: paused mention reply project=%s delivery=%s failed: %v", project.ID, b.Delivery, err)
		return
	}
	s.logf("relay: paused mention reply posted project=%s delivery=%s number=%d", project.ID, b.Delivery, b.Number)
}

func (s *Server) logf(format string, args ...any) {
	s.logger.Printf(format, args...)
}

// Handler returns the HTTP routes of the relay.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hooks/{project}", s.handleHook)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("POST /api/workers/heartbeat", s.handleHeartbeat)
	mux.HandleFunc("POST /api/workers/offline", s.handleWorkerOffline)
	mux.HandleFunc("GET /api/workers", s.handleWorkers)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	return mux
}

func (s *Server) record(ev state.HookEvent) {
	if ev.Time == "" {
		ev.Time = s.now().Format(time.RFC3339Nano)
	}
	if err := s.coord.AddEvent(ev); err != nil {
		s.logf("relay: record audit event failed project=%s delivery=%s: %v", ev.Project, ev.Delivery, err)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"projects": s.projectCount(),
		"version":  version.Version,
	})
}

func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("project")
	project, ok := s.project(projectID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown project"})
		return
	}
	eventType := strings.TrimSpace(r.Header.Get("X-Gitea-Event"))
	delivery := strings.TrimSpace(r.Header.Get("X-Gitea-Delivery"))
	audit := state.HookEvent{Project: project.ID, Delivery: delivery, Event: eventType}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBodyBytes))
	if err != nil {
		status := http.StatusBadRequest
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		audit.Status, audit.Reason = "invalid", "failed to read webhook body"
		s.record(audit)
		writeJSON(w, status, map[string]string{"error": "failed to read webhook body"})
		return
	}
	signature := strings.TrimSpace(r.Header.Get("X-Gitea-Signature"))
	if signature == "" {
		signature = strings.TrimSpace(r.Header.Get("X-Hub-Signature-256"))
	}
	if delivery == "" {
		audit.Status, audit.Reason = "rejected", "missing X-Gitea-Delivery"
		s.record(audit)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing X-Gitea-Delivery"})
		return
	}
	if !gitea.VerifySignature(project.WebhookSecret, body, signature) {
		s.logf("relay: project=%s delivery=%s rejected: invalid signature", project.ID, delivery)
		audit.Status, audit.Reason = "rejected", "invalid signature"
		s.record(audit)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	now := s.now()
	if s.dedupe.seen(delivery, now) {
		s.logf("relay: project=%s delivery=%s duplicate ignored", project.ID, delivery)
		audit.Status, audit.Reason = "duplicate", "already accepted"
		s.record(audit)
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}

	var b event.Event
	var reason string
	var statusForDedupe *gitea.CommitStatus
	if strings.EqualFold(strings.TrimSpace(eventType), gitea.EventTypeStatus) {
		st, ignoreReason, perr := gitea.ParseCommitStatus(body)
		if perr != nil {
			s.logf("relay: project=%s delivery=%s bad status payload: %v", project.ID, delivery, perr)
			audit.Status, audit.Reason = "invalid", "invalid webhook payload"
			s.record(audit)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid webhook payload"})
			return
		}
		if ignoreReason != "" {
			s.logf("relay: project=%s delivery=%s event=%s %s", project.ID, delivery, eventType, ignoreReason)
			audit.Status, audit.Reason = "ignored", ignoreReason
			s.record(audit)
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": ignoreReason})
			return
		}
		audit.Actor, audit.Kind, audit.Action, audit.Domain = st.Actor, "status", st.State, event.DomainPR
		if !strings.EqualFold(st.Repo, project.Repo) {
			s.logf("relay: project=%s delivery=%s repository mismatch: got=%s want=%s", project.ID, delivery, st.Repo, project.Repo)
			audit.Status, audit.Reason = "rejected", "repository mismatch"
			s.record(audit)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repository does not match project configuration"})
			return
		}
		if s.statusEventDuplicate(project.ID, st, now) {
			s.logf("relay: project=%s delivery=%s event=%s ignored: duplicate commit status", project.ID, delivery, eventType)
			audit.Status, audit.Reason = "ignored", "duplicate commit status"
			s.record(audit)
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "duplicate commit status"})
			return
		}
		stCopy := st
		statusForDedupe = &stCopy
		resolveCtx, cancel := context.WithTimeout(r.Context(), statusPRResolveTimeout)
		number, rerr := s.resolveStatusPR(resolveCtx, project, st.SHA)
		cancel()
		if rerr != nil {
			s.logf("relay: project=%s delivery=%s status commit %s PR lookup failed: %v", project.ID, delivery, st.SHA, rerr)
			audit.Status, audit.Reason = "error", "failed to resolve commit status pull request"
			s.record(audit)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to resolve status pull request"})
			return
		}
		if number <= 0 {
			s.logf("relay: project=%s delivery=%s status commit %s has no open pull request", project.ID, delivery, st.SHA)
			audit.Status, audit.Reason = "ignored", "commit status has no open pull request"
			s.record(audit)
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "commit status has no open pull request"})
			return
		}
		b, err = gitea.NormalizeCommitStatus(project.ID, project.GiteaURL, delivery, st, number, now)
	} else {
		b, reason, err = gitea.Normalize(project.ID, project.GiteaURL, project.BotUsername, eventType, delivery, body, now)
	}
	if err != nil {
		s.logf("relay: project=%s delivery=%s bad payload: %v", project.ID, delivery, err)
		audit.Status, audit.Reason = "invalid", "invalid webhook payload"
		s.record(audit)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid webhook payload"})
		return
	}
	if reason != "" {
		s.logf("relay: project=%s delivery=%s event=%s %s", project.ID, delivery, eventType, reason)
		audit.Status, audit.Reason = "ignored", reason
		s.record(audit)
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": reason})
		return
	}
	if !strings.EqualFold(b.Repo, project.Repo) {
		s.logf("relay: project=%s delivery=%s repository mismatch: got=%s want=%s", project.ID, delivery, b.Repo, project.Repo)
		audit.Status, audit.Reason = "rejected", "repository mismatch"
		s.record(audit)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repository does not match project configuration"})
		return
	}
	audit.URL = gitea.MessageURL(eventType, b.URL, body)
	audit.Actor, audit.Kind, audit.Action, audit.Domain, audit.Number = b.Actor, b.Kind, b.Action, b.Domain, b.Number
	if project.Paused {
		s.replyPausedMention(r.Context(), project, b, eventType, body)
		s.logf("relay: project=%s delivery=%s ignored: project paused", project.ID, delivery)
		audit.Status, audit.Reason = "ignored", "project paused"
		s.record(audit)
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "project paused"})
		return
	}

	raw, err := json.Marshal(b)
	if err != nil {
		audit.Status, audit.Reason = "error", "failed to encode event"
		s.record(audit)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to encode event"})
		return
	}
	subject := b.SubjectForPrefix(s.cfg.KVPrefix)
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.publishTimeout)
	defer cancel()
	if err := s.pub.Publish(ctx, subject, raw); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		s.logf("relay: project=%s delivery=%s publish subject=%s failed: %v", project.ID, delivery, subject, err)
		audit.Status, audit.Subject, audit.Reason = "error", subject, "failed to publish event"
		s.record(audit)
		writeJSON(w, status, map[string]string{"error": "failed to publish event"})
		return
	}
	s.dedupe.mark(delivery, now)
	if statusForDedupe != nil {
		s.markStatusEventSeen(project.ID, *statusForDedupe, now)
	}
	s.logf("relay: project=%s delivery=%s subject=%s accepted", project.ID, delivery, subject)
	audit.Status, audit.Subject = "accepted", subject
	s.record(audit)
	writeJSON(w, http.StatusOK, map[string]string{
		"status":   "accepted",
		"delivery": delivery,
		"subject":  subject,
	})
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	// Authenticate the worker before reading its payload. Missing/unknown
	// tokens are 401; disabled tokens and worker_id mismatches are 403.
	token := auth.BearerToken(r.Header.Get("Authorization"))
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "worker token required"})
		return
	}
	agent, found, err := s.coord.GetAgentByTokenHash(auth.HashSessionToken(token))
	if err != nil {
		s.logf("relay: lookup worker token failed: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "failed to verify worker token"})
		return
	}
	if !found {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid worker token"})
		return
	}
	if agent.Disabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "worker token is disabled"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}
	var hb WorkerHeartbeat
	if err := json.Unmarshal(body, &hb); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	hb.WorkerID = strings.TrimSpace(hb.WorkerID)
	if hb.WorkerID == "" || len(hb.WorkerID) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "worker_id is required"})
		return
	}
	if hb.WorkerID != agent.WorkerID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "worker_id does not match token"})
		return
	}
	if hb.IntervalSeconds <= 0 {
		hb.IntervalSeconds = 15
	}
	now := s.now()
	ttl := 60 * time.Second
	if d := 3 * time.Duration(hb.IntervalSeconds) * time.Second; d > ttl {
		ttl = d
	}
	compat := version.Check(version.Version, s.cfg.MinWorkerVersionValue(), hb.Version)
	hb.VersionStatus = compat.Status
	hb.VersionWarning = compat.Warning
	hb.ServerVersion = compat.ServerVersion
	hb.MinWorkerVersion = compat.MinWorkerVersion
	if compat.Status == version.StatusUnsupported && !hb.ObserveOnly {
		// Legacy incompatible workers do not support observe-only mode: persist
		// an offline snapshot and return 403 so they stop heartbeat instead of
		// continuing to consume events/leases.
		if err := s.coord.UpsertWorker(hb, remoteHost(r), ttl, now); err != nil {
			s.logf("relay: persist incompatible heartbeat worker_id=%s failed: %v", hb.WorkerID, err)
		}
		s.logf("relay: worker heartbeat rejected unsupported version worker_id=%s version=%s", hb.WorkerID, compat.WorkerVersion)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":              compat.Warning,
			"code":               "unsupported_version",
			"server_version":     compat.ServerVersion,
			"min_worker_version": compat.MinWorkerVersion,
			"worker_version":     compat.WorkerVersion,
		})
		return
	}
	if err := s.coord.UpsertWorker(hb, remoteHost(r), ttl, now); err != nil {
		s.logf("relay: persist heartbeat worker_id=%s failed: %v", hb.WorkerID, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "failed to persist heartbeat"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"worker_id":             hb.WorkerID,
		"server_time":           now.Format(time.RFC3339),
		"interval_hint_seconds": 15,
		"version_status":        compat.Status,
		"version_warning":       compat.Warning,
		"server_version":        compat.ServerVersion,
		"min_worker_version":    compat.MinWorkerVersion,
		"observe_only":          hb.ObserveOnly,
	})
}

// handleWorkerOffline marks a worker offline immediately on graceful shutdown.
// It uses the same bearer-token/worker_id binding as heartbeat.
func (s *Server) handleWorkerOffline(w http.ResponseWriter, r *http.Request) {
	token := auth.BearerToken(r.Header.Get("Authorization"))
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "worker token required"})
		return
	}
	agent, found, err := s.coord.GetAgentByTokenHash(auth.HashSessionToken(token))
	if err != nil {
		s.logf("relay: lookup worker token failed: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "failed to verify worker token"})
		return
	}
	if !found {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid worker token"})
		return
	}
	if agent.Disabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "worker token is disabled"})
		return
	}
	var req struct {
		WorkerID string `json:"worker_id"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
	}
	workerID := strings.TrimSpace(req.WorkerID)
	if workerID == "" || len(workerID) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "worker_id is required"})
		return
	}
	if workerID != agent.WorkerID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "worker_id does not match token"})
		return
	}
	if err := s.coord.MarkWorkerOffline(workerID); err != nil {
		s.logf("relay: mark worker offline worker_id=%s failed: %v", workerID, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "failed to mark worker offline"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "worker_id": workerID, "status": "offline"})
}

func (s *Server) handleWorkers(w http.ResponseWriter, _ *http.Request) {
	list, err := s.coord.ListWorkers(s.now())
	if err != nil {
		s.logf("relay: list workers failed: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "failed to list workers"})
		return
	}
	if list == nil {
		list = []WorkerStatus{}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].WorkerID < list[j].WorkerID })
	writeJSON(w, http.StatusOK, map[string]any{"workers": list})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}
	events, err := s.coord.ListEvents(limit)
	if err != nil {
		s.logf("relay: list events failed: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "failed to list events"})
		return
	}
	if events == nil {
		events = []HookEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// ProjectCount returns the number of currently active projects.
func (s *Server) ProjectCount() int { return s.projectCount() }

func (s *Server) String() string {
	return fmt.Sprintf("relay(projects=%d)", s.projectCount())
}
