package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/chenjpu/forgeagent/gen/forgeagent/v1/forgeagentv1connect"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

const (
	maxControlBodyBytes = 1 << 20
	publishTimeout      = 5 * time.Second
)

// Server is the HTTP control plane.
type Server struct {
	cfg     *Config
	backend Backend
	pub     Publisher
	logger  *log.Logger
	now     func() time.Time

	setupMu   sync.Mutex // serialises read-modify-write of the platform doc
	historyMu sync.Mutex // serialises delivery history projection within this process
	replay    atomic.Uint64
}

// NewServer builds a control server. logger may be nil.
func NewServer(cfg *Config, backend Backend, pub Publisher, logger *log.Logger) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("control config is nil")
	}
	if backend == nil {
		return nil, errors.New("control backend is nil")
	}
	if pub == nil {
		return nil, errors.New("control publisher is nil")
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	s := &Server{
		cfg:     cfg,
		backend: backend,
		pub:     pub,
		logger:  logger,
		now:     func() time.Time { return time.Now().UTC() },
	}
	if err := s.ensureBootstrapOwner(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) logf(format string, args ...any) { s.logger.Printf(format, args...) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxControlBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errors.New("request body too large")
		}
		return errors.New("failed to read request body")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return errors.New("request body is empty")
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("invalid JSON body")
	}
	return nil
}

// spaRoutes are the client-side routes of the React console. They are public
// SPA entry points (the app authenticates through Connect bearer tokens) and
// are also served by the static index.html when control.web_dir is set.
// Keep in sync with web/src/router.tsx.
var spaRoutes = []string{"/login", "/projects", "/deliveries", "/sessions", "/replies", "/usage", "/audit", "/revisions", "/dlq", "/users", "/agents"}

// Handler returns the authenticated HTTP handler (UI + Connect + legacy REST).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /{$}", s.handleUI)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("GET /api/projects/{id}", s.handleGetProject)
	mux.HandleFunc("PUT /api/projects/{id}", s.handlePutProject)
	mux.HandleFunc("DELETE /api/projects/{id}", s.handleDeleteProject)
	mux.HandleFunc("GET /api/projects/{id}/webhook", s.handleGetWebhook)
	mux.HandleFunc("POST /api/projects/{id}/webhook", s.handleRegisterWebhook)
	mux.HandleFunc("GET /api/projects/{id}/bot", s.handleGetBot)
	mux.HandleFunc("GET /api/workers", s.handleWorkers)
	mux.HandleFunc("DELETE /api/workers/{id}", s.handleDeleteWorker)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/replies", s.handleReplies)
	mux.HandleFunc("GET /api/dlq", s.handleListDLQ)
	mux.HandleFunc("GET /api/dlq/{id}", s.handleGetDLQ)
	mux.HandleFunc("DELETE /api/dlq/{id}", s.handleDeleteDLQ)
	mux.HandleFunc("POST /api/dlq/{id}/replay", s.handleReplayDLQ)
	mux.HandleFunc("POST /api/replay", s.handleReplay)
	mux.HandleFunc("POST /api/resources/reset-session", s.handleResetSession)

	// ConnectRPC is the canonical control API (protobuf contract generated into
	// gen/ and web/src/gen); legacy REST handlers remain mounted above for
	// compatibility with scripts while the React console uses Connect.
	connectSvc := &connectService{s: s}
	connectServer := connect.NewServer()
	forgeagentv1connect.RegisterSystemServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterProjectServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterWebhookServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterEventServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterDeliveryServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterDLQServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterWorkerServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterStateServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterReplyServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterAuthServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterUserServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterAgentServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterUsageServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterAuditServiceHandler(connectServer, connectSvc)
	forgeagentv1connect.RegisterConfigServiceHandler(connectServer, connectSvc)
	connecthttp.Mount(mux, connectServer)

	// Optional React static SPA hosting: when web_dir points at the Vite build
	// (web/dist), serve index.html for the SPA routes and immutable /assets/*.
	// In production Nginx/object storage can serve the same dist externally.
	if s.cfg.WebDir != "" {
		mux.Handle("GET /assets/", http.FileServer(http.Dir(s.cfg.WebDir)))
		for _, route := range spaRoutes {
			mux.HandleFunc("GET "+route, s.handleUI)
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || s.isPublicSPA(r.URL.Path) || isPublicConnectPath(r.URL.Path) {
			mux.ServeHTTP(w, r)
			return
		}
		principal, ok := s.authenticate(r)
		if !ok {
			if strings.HasPrefix(r.URL.Path, "/forgeagent.v1.") {
				writeJSON(w, http.StatusUnauthorized, map[string]string{
					"code": "unauthenticated", "message": "authentication required",
				})
			} else {
				w.Header().Set("WWW-Authenticate", `Basic realm="forgeagent-control", charset="UTF-8"`)
				writeError(w, http.StatusUnauthorized, "authentication required")
			}
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && !restAllowed(principal.Role, r.Method, r.URL.Path) {
			writeError(w, http.StatusForbidden, "insufficient permissions")
			return
		}
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), principal)))
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version.Version})
}

func (s *Server) isPublicSPA(path string) bool {
	if s.cfg.WebDir == "" || strings.HasPrefix(path, "/forgeagent.v1.") || strings.HasPrefix(path, "/api/") {
		return false
	}
	if path == "/" || strings.HasPrefix(path, "/assets/") {
		return true
	}
	for _, route := range spaRoutes {
		if path == route {
			return true
		}
	}
	return false
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	if s.cfg.WebDir != "" {
		if data, err := os.ReadFile(filepath.Join(s.cfg.WebDir, "index.html")); err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(uiHTML)
}

// ---- project views ----

type projectView struct {
	settings.Project
	TokenSet         bool `json:"token_set"`
	BotTokenSet      bool `json:"bot_token_set"`
	WebhookSecretSet bool `json:"webhook_secret_set"`
}

func viewOf(p settings.Project) projectView {
	v := projectView{
		Project:          p,
		TokenSet:         p.Token != "",
		BotTokenSet:      p.BotToken != "",
		WebhookSecretSet: p.WebhookSecret != "",
	}
	v.Token = ""
	v.BotToken = ""
	v.WebhookSecret = ""
	return v
}

func isMasked(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	return strings.Trim(s, "*•") == ""
}

func findProject(doc *settings.Document, id string) int {
	for i := range doc.Projects {
		if doc.Projects[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *Server) loadDoc() (settings.Document, bool, error) {
	return s.backend.LoadPlatformConfig()
}

func (s *Server) handleListProjects(w http.ResponseWriter, _ *http.Request) {
	doc, _, err := s.loadDoc()
	if err != nil {
		s.logf("control: load platform config failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	views := make([]projectView, 0, len(doc.Projects))
	for _, p := range doc.Projects {
		views = append(views, viewOf(p))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].ID < views[j].ID })
	writeJSON(w, http.StatusOK, map[string]any{
		"revision":   doc.Revision,
		"updated_at": doc.UpdatedAt,
		"projects":   views,
	})
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	writeJSON(w, http.StatusOK, viewOf(doc.Projects[idx]))
}

func (s *Server) handlePutProject(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var in settings.Project
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if bodyID := strings.TrimSpace(in.ID); bodyID != "" && bodyID != id {
		writeError(w, http.StatusBadRequest, "project id in body does not match path")
		return
	}
	in.ID = id

	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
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
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if idx >= 0 {
		doc.Projects[idx] = in
	} else {
		doc.Projects = append(doc.Projects, in)
	}
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		s.logf("control: save platform config failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to save platform config")
		return
	}
	s.audit(r.Context(), "project.save", "project:"+id, fmt.Sprintf("revision=%d created=%t", saved.Revision, idx < 0))
	s.logf("control: project %s saved (revision=%d, projects=%d)", id, saved.Revision, len(saved.Projects))
	writeJSON(w, http.StatusOK, map[string]any{
		"project":    viewOf(in),
		"revision":   saved.Revision,
		"updated_at": saved.UpdatedAt,
	})
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	doc.Projects = append(doc.Projects[:idx], doc.Projects[idx+1:]...)
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to save platform config")
		return
	}
	resp := map[string]any{"deleted": id, "revision": saved.Revision}
	if purge := strings.TrimSpace(r.URL.Query().Get("purge")); purge == "1" || strings.EqualFold(purge, "true") {
		n, err := s.backend.DeleteProjectState(id)
		if err != nil {
			s.logf("control: purge project %s state failed: %v", id, err)
			resp["purge_error"] = "failed to purge project state"
		} else {
			resp["purged_keys"] = n
		}
	}
	s.audit(r.Context(), "project.delete", "project:"+id, fmt.Sprintf("revision=%d", saved.Revision))
	s.logf("control: project %s deleted (revision=%d)", id, saved.Revision)
	writeJSON(w, http.StatusOK, resp)
}

// ---- webhook registration ----

var defaultHookEvents = []string{
	"issues",
	"issue_comment",
	"pull_request",
	"pull_request_comment",
	"pull_request_review",
	"pull_request_review_comment",
	"pull_request_review_request",
	"pull_request_sync",
	"issue_label",
	"issue_assign",
	"pull_request_label",
	"pull_request_assign",
	"status",
}

type hookView struct {
	ID          int64    `json:"id"`
	URL         string   `json:"url"`
	Active      bool     `json:"active"`
	Events      []string `json:"events"`
	ContentType string   `json:"content_type,omitempty"`
	CreatedAt   string   `json:"created_at,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

func viewHook(h gitea.Hook) hookView {
	events := append([]string{}, h.Events...)
	return hookView{
		ID: h.ID, URL: h.URL(), Active: h.Active, Events: events,
		ContentType: h.ContentType(), CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt,
	}
}

// defaultGiteaTokenEnv is the deployment-level default Gitea API token read
// from the control process environment. It avoids re-entering the same token
// for every project; a project's online token still takes precedence.
const defaultGiteaTokenEnv = "GITEA_TOKEN"

func defaultGiteaTokenFromEnv() string {
	return strings.TrimSpace(os.Getenv(defaultGiteaTokenEnv))
}

// resolveWebhookGiteaToken picks the Gitea credential for control-plane webhook
// operations. The deployment-level GITEA_TOKEN is the single console↔Gitea API
// credential and takes precedence; legacy project tokens/bot tokens remain
// fallbacks for compatibility. The resolved literal is stored on project save
// so relay/worker can use it from the shared platform document.
func resolveWebhookGiteaToken(p settings.Project) (string, error) {
	if token := defaultGiteaTokenFromEnv(); token != "" {
		return token, nil
	}
	if token := strings.TrimSpace(p.Token); token != "" {
		return token, nil
	}
	if token := strings.TrimSpace(p.BotToken); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("gitea token is required (set %s in control .env)", defaultGiteaTokenEnv)
}

func (s *Server) projectGiteaClient(p settings.Project) (*gitea.Client, string, error) {
	token, err := resolveWebhookGiteaToken(p)
	if err != nil {
		return nil, "", err
	}
	secret := strings.TrimSpace(p.WebhookSecret)
	if secret == "" {
		return nil, "", errors.New("webhook secret is required")
	}
	gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo)
	if err != nil {
		return nil, "", err
	}
	return gc, secret, nil
}

func (s *Server) defaultWebhookURL(projectID string) string {
	return strings.TrimRight(s.cfg.WebhookBaseURL, "/") + "/hooks/" + projectID
}

func (s *Server) findProjectForHook(r *http.Request) (settings.Project, bool, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	doc, _, err := s.loadDoc()
	if err != nil {
		return settings.Project{}, false, err
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		return settings.Project{}, false, nil
	}
	return doc.Projects[idx], true, nil
}

func (s *Server) handleGetWebhook(w http.ResponseWriter, r *http.Request) {
	p, found, err := s.findProjectForHook(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	gc, _, err := s.projectGiteaClient(p)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	hooks, err := gc.ListHooks(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list Gitea hooks: "+err.Error())
		return
	}
	wantURL := s.defaultWebhookURL(p.ID)
	views := make([]hookView, 0, len(hooks))
	for _, h := range hooks {
		if h.URL() == wantURL {
			views = append(views, viewHook(h))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"project":        p.ID,
		"webhook_url":    wantURL,
		"configured":     len(views) > 0,
		"hooks":          views,
		"default_events": defaultHookEvents,
	})
}

func (s *Server) handleRegisterWebhook(w http.ResponseWriter, r *http.Request) {
	p, found, err := s.findProjectForHook(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	gc, secret, err := s.projectGiteaClient(p)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req); err != nil && err.Error() != "request body is empty" {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	hookURL := strings.TrimSpace(req.URL)
	if hookURL == "" {
		hookURL = s.defaultWebhookURL(p.ID)
	}
	if err := validateHTTPURL(hookURL); err != nil {
		writeError(w, http.StatusBadRequest, "webhook url must be an absolute http(s) URL")
		return
	}
	events := req.Events
	if len(events) == 0 {
		events = append([]string{}, defaultHookEvents...)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	hooks, err := gc.ListHooks(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list Gitea hooks: "+err.Error())
		return
	}
	var existing *gitea.Hook
	for i := range hooks {
		if hooks[i].URL() == hookURL {
			existing = &hooks[i]
			break
		}
	}
	var (
		action = "created"
		hook   *gitea.Hook
	)
	if existing != nil {
		hook, err = gc.UpdateHook(ctx, existing.ID, hookURL, secret, events, true)
		action = "updated"
	} else {
		hook, err = gc.CreateHook(ctx, hookURL, secret, events)
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to register Gitea webhook: "+err.Error())
		return
	}
	s.audit(r.Context(), "webhook.register", "project:"+p.ID, fmt.Sprintf("action=%s hook_id=%d", action, hook.ID))
	s.logf("control: webhook %s for project=%s hook_id=%d url=%s", action, p.ID, hook.ID, hookURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"action":      action,
		"project":     p.ID,
		"webhook_url": hookURL,
		"hook":        viewHook(*hook),
	})
}

// ---- bot account verification ----

// resolveBotCredential picks the worker's Gitea credential: a dedicated bot
// token when configured, otherwise the legacy operator token.
func resolveBotCredential(p settings.Project) (token, source string, err error) {
	if token := strings.TrimSpace(p.BotToken); token != "" {
		return token, "bot_token", nil
	}
	if token := defaultGiteaTokenFromEnv(); token != "" {
		return token, "operator_token", nil
	}
	if token := strings.TrimSpace(p.Token); token != "" {
		return token, "operator_token", nil
	}
	return "", "", errors.New("credential is empty")
}

type botAccountView struct {
	Project     string `json:"project"`
	BotUsername string `json:"bot_username,omitempty"`
	Login       string `json:"login,omitempty"`
	AccountID   int64  `json:"account_id,omitempty"`
	Source      string `json:"source"`
	Matches     bool   `json:"matches"`
	Mention     string `json:"mention,omitempty"`
}

// handleGetBot verifies the effective worker/bot Gitea credential against
// GET /api/v1/user. It never returns the token or its environment value.
func (s *Server) handleGetBot(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	idx := findProject(&doc, id)
	if idx < 0 {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	p := doc.Projects[idx]
	token, source, err := resolveBotCredential(p)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bot credential unavailable: "+err.Error())
		return
	}
	gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	acct, err := gc.CurrentUser(ctx)
	if err != nil {
		s.logf("control: verify bot account failed project=%s source=%s: %v", p.ID, source, err)
		writeError(w, http.StatusBadGateway, "failed to verify bot account via Gitea")
		return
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
	writeJSON(w, http.StatusOK, botAccountView{
		Project: p.ID, BotUsername: configured, Login: login, AccountID: acct.ID,
		Source: source, Matches: matches, Mention: mention,
	})
}

// ---- workers / state / events / replies ----

// listWorkersWithAgents returns relay heartbeat snapshots merged with the
// registered Agent identities. Disabled or offline registered agents stay
// visible (without a heartbeat snapshot) so operators can bring them back
// online; legacy unregistered workers are returned as well.
func (s *Server) listWorkersWithAgents() ([]state.WorkerStatus, map[string]state.AgentRecord, error) {
	workers, err := s.backend.ListWorkers(s.now())
	if err != nil {
		return nil, nil, err
	}
	agents, err := s.backend.ListAgents()
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]state.AgentRecord, len(agents))
	for _, a := range agents {
		byID[a.WorkerID] = a
	}
	seen := make(map[string]bool, len(workers))
	for _, w := range workers {
		seen[w.WorkerID] = true
	}
	for id := range byID {
		if seen[id] {
			continue
		}
		workers = append(workers, state.WorkerStatus{
			WorkerHeartbeat: state.WorkerHeartbeat{WorkerID: id},
			Online:          false,
		})
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].WorkerID < workers[j].WorkerID })
	for i := range workers {
		disabled := false
		if a, ok := byID[workers[i].WorkerID]; ok {
			disabled = a.Disabled
		}
		s.applyWorkerCompatibility(&workers[i], disabled)
	}
	return workers, byID, nil
}

// applyWorkerCompatibility derives the version compatibility/availability
// fields from the heartbeat version using the control plane's current server
// and minimum supported worker versions. Manual disabled state is kept
// separate from version compatibility; unsupported workers are never
// available. A legacy/synthetic snapshot without any reported version stays
// "unknown" and compatible until a heartbeat carries a real version.
func (s *Server) applyWorkerCompatibility(w *state.WorkerStatus, disabled bool) {
	if w == nil {
		return
	}
	serverVersion := version.Version
	minVersion := s.cfg.MinWorkerVersionValue()
	rawVersion := strings.TrimSpace(w.Version)
	storedStatus := strings.TrimSpace(w.VersionStatus)
	if rawVersion == "" && storedStatus != version.StatusUnsupported {
		w.VersionStatus = version.StatusUnknown
		if storedStatus == "" {
			w.VersionWarning = "worker has not reported a version yet"
		}
		w.ServerVersion = serverVersion
		w.MinWorkerVersion = minVersion
		w.Compatible = true
		w.Available = w.Online && !disabled && !w.ObserveOnly
		return
	}
	compat := version.Check(serverVersion, minVersion, w.Version)
	w.VersionStatus = compat.Status
	w.VersionWarning = compat.Warning
	w.ServerVersion = compat.ServerVersion
	w.MinWorkerVersion = compat.MinWorkerVersion
	w.Compatible = compat.Compatible
	// Online reflects real heartbeat connectivity; version compatibility only
	// controls routing availability and must not overwrite online state.
	w.Available = w.Online && !disabled && w.Compatible && !w.ObserveOnly
}

type workerRESTView struct {
	state.WorkerStatus
	Registered bool   `json:"registered"`
	Disabled   bool   `json:"disabled"`
	Name       string `json:"name,omitempty"`
}

type projectLeaseView struct {
	ProjectID   string `json:"project_id"`
	WorkerID    string `json:"worker_id"`
	InstanceID  string `json:"instance_id"`
	Hostname    string `json:"hostname,omitempty"`
	Epoch       uint64 `json:"epoch"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	ExpiresAt   string `json:"expires_at"`
	Active      bool   `json:"active"`
}

// projectLeaseViews returns the current project-level active-worker leases
// (sticky Phase 0) for observability in /api/workers and ListWorkers.
func (s *Server) projectLeaseViews() []projectLeaseView {
	lister, ok := s.backend.(ProjectLeaseLister)
	if !ok {
		return nil
	}
	records, err := lister.ListProjectLeases()
	if err != nil {
		s.logf("control: list project leases failed: %v", err)
		return nil
	}
	now := s.now().UnixMilli()
	out := make([]projectLeaseView, 0, len(records))
	for _, rec := range records {
		out = append(out, projectLeaseView{
			ProjectID: rec.ProjectID, WorkerID: rec.WorkerID, InstanceID: rec.InstanceID,
			Hostname: rec.Hostname, Epoch: rec.Epoch, ExpiresAtMs: rec.ExpiresAt,
			ExpiresAt: time.UnixMilli(rec.ExpiresAt).UTC().Format(time.RFC3339),
			Active:    rec.ExpiresAt > now,
		})
	}
	return out
}

func (s *Server) handleWorkers(w http.ResponseWriter, _ *http.Request) {
	workers, agents, err := s.listWorkersWithAgents()
	if err != nil {
		s.logf("control: list workers failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to list workers")
		return
	}
	views := make([]workerRESTView, 0, len(workers))
	for _, w := range workers {
		view := workerRESTView{WorkerStatus: w}
		if agent, ok := agents[w.WorkerID]; ok {
			view.Registered = true
			view.Disabled = agent.Disabled
			view.Name = agent.Name
		}
		views = append(views, view)
	}
	resp := map[string]any{"workers": views}
	if _, ok := s.backend.(ProjectLeaseLister); ok {
		resp["project_leases"] = s.projectLeaseViews()
	}
	writeJSON(w, http.StatusOK, resp)
}

// projectWorkerStates computes the current routing state per configured
// project for delivery diagnostics: a project with no matching worker is
// "unassigned", one whose workers are assigned but offline is "offline", and
// one with at least one online worker is "online".
func (s *Server) projectWorkerStates() map[string]string {
	states := map[string]string{}
	doc, _, err := s.loadDoc()
	if err != nil {
		s.logf("control: compute project worker states: load config failed: %v", err)
		return states
	}
	workers, agents, err := s.listWorkersWithAgents()
	if err != nil {
		s.logf("control: compute project worker states: list workers failed: %v", err)
		return states
	}
	for _, p := range doc.Projects {
		states[p.ID] = "unassigned"
	}
	assigned := map[string]bool{}
	for _, ws := range doc.Workers {
		if len(ws.Projects) == 0 {
			for _, p := range doc.Projects {
				assigned[p.ID] = true
			}
			continue
		}
		for _, pid := range ws.Projects {
			assigned[pid] = true
		}
	}
	for _, w := range workers {
		for _, pid := range w.Projects {
			assigned[pid] = true
		}
	}
	for pid := range assigned {
		if _, ok := states[pid]; ok {
			states[pid] = "offline"
		}
	}
	for _, w := range workers {
		if !w.Available {
			continue
		}
		if agent, ok := agents[w.WorkerID]; ok && agent.Disabled {
			continue
		}
		for _, pid := range w.Projects {
			if _, ok := states[pid]; ok {
				states[pid] = "online"
			}
		}
	}
	return states
}

// attachWorkerStates annotates accepted events with their current project
// routing state without persisting the derived field.
func (s *Server) attachWorkerStates(events []state.HookEvent) []state.HookEvent {
	states := s.projectWorkerStates()
	out := make([]state.HookEvent, len(events))
	for i, ev := range events {
		ev.WorkerState = ""
		if ev.Status == "accepted" {
			if st, ok := states[ev.Project]; ok {
				ev.WorkerState = st
			} else {
				ev.WorkerState = "unassigned"
			}
		}
		out[i] = ev
	}
	return out
}

type eventErrorInfo struct {
	Error  string
	At     string
	Source string
}

// attachProcessingStates derives a per-delivery processing state for accepted
// events from worker pending/processing keys, processed markers, errors and
// project worker routing state. The derived field is not persisted.
func (s *Server) attachProcessingStates(events []state.HookEvent) []state.HookEvent {
	// Per-resource serialization means one worker processes at most one
	// delivery for a resource key at a time. The oldest pending delivery for
	// an actively processed key is the one currently running; any newer
	// pending deliveries for the same key are queued behind it.
	pendingByKey := map[string][]string{}
	if byKey, err := s.backend.PendingByKey(); err == nil {
		for rawKey, list := range byKey {
			key := strings.ReplaceAll(rawKey, ".", "/")
			sorted := append([]state.PendingEvent(nil), list...)
			sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })
			deliveries := make([]string, 0, len(sorted))
			for _, pending := range sorted {
				if pending.Event.Delivery != "" {
					deliveries = append(deliveries, pending.Event.Delivery)
				}
			}
			pendingByKey[key] = deliveries
		}
	}
	processingKeys := map[string]bool{}
	if workers, agents, err := s.listWorkersWithAgents(); err == nil {
		for _, w := range workers {
			if !w.Online {
				continue
			}
			if agent, ok := agents[w.WorkerID]; ok && agent.Disabled {
				continue
			}
			if w.Summary == nil {
				continue
			}
			for _, key := range w.Summary.ProcessingKeys {
				processingKeys[key] = true
			}
		}
	}
	type processedChecker interface {
		IsProcessed(delivery string) (bool, error)
	}
	checker, hasChecker := s.backend.(processedChecker)
	out := make([]state.HookEvent, len(events))
	for i, ev := range events {
		ev.ProcessingState = ""
		if ev.Status != "accepted" {
			out[i] = ev
			continue
		}
		key := fmt.Sprintf("%s/%s/%s/%d", "gitea", ev.Project, ev.Domain, ev.Number)
		processed := false
		if hasChecker && ev.Delivery != "" {
			// Processed markers are keyed by project + ":" + delivery (the
			// worker records recID = project:delivery).
			if ok, err := checker.IsProcessed(ev.Project + ":" + ev.Delivery); err == nil && ok {
				processed = true
			}
		}
		activeDelivery := ""
		if processingKeys[key] && len(pendingByKey[key]) > 0 {
			activeDelivery = pendingByKey[key][0]
		}
		switch {
		case ev.WorkerError != "":
			ev.ProcessingState = "error"
		case processed:
			ev.ProcessingState = "success"
		case ev.WorkerState == "unassigned":
			ev.ProcessingState = "unassigned"
		case ev.WorkerState == "offline":
			ev.ProcessingState = "offline"
		case activeDelivery != "" && ev.Delivery == activeDelivery:
			ev.ProcessingState = "processing"
		default:
			ev.ProcessingState = "queued"
		}
		out[i] = ev
	}
	return out
}

// attachEventErrors joins delivery events with terminal DLQ errors and live
// recent worker errors so the delivery list/detail can show why processing
// failed. The joined fields are derived on read and never modify the stored
// event audit record.
func (s *Server) attachEventErrors(events []state.HookEvent) []state.HookEvent {
	byDelivery := map[string]eventErrorInfo{}
	if b, ok := s.dlqBackend(); ok {
		if records, err := b.ListDLQ(500); err == nil {
			for _, rec := range records {
				if strings.TrimSpace(rec.Delivery) == "" || strings.TrimSpace(rec.Error) == "" {
					continue
				}
				byDelivery[rec.Delivery] = eventErrorInfo{
					Error: rec.Error, At: rec.FailedAt, Source: "dlq",
				}
			}
		}
	}
	if workers, _, err := s.listWorkersWithAgents(); err == nil {
		for _, w := range workers {
			if w.Summary == nil {
				continue
			}
			for _, re := range w.Summary.RecentErrors {
				if strings.TrimSpace(re.Delivery) == "" || strings.TrimSpace(re.Error) == "" {
					continue
				}
				if _, exists := byDelivery[re.Delivery]; exists {
					continue
				}
				byDelivery[re.Delivery] = eventErrorInfo{
					Error: re.Error, At: re.At, Source: "worker",
				}
			}
		}
	}
	out := make([]state.HookEvent, len(events))
	for i, ev := range events {
		ev.WorkerError, ev.WorkerErrorAt, ev.WorkerErrorSource = "", "", ""
		if info, ok := byDelivery[ev.Delivery]; ok {
			ev.WorkerError, ev.WorkerErrorAt, ev.WorkerErrorSource = info.Error, info.At, info.Source
		}
		out[i] = ev
	}
	return out
}

// resourceURL builds the Gitea web URL for an issue or pull request in a
// configured project. It is used to backfill older audit events and replayed
// events that were created without an explicit URL.
func resourceURL(p settings.Project, domain string, number int) string {
	base := strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
	repo := strings.TrimSpace(p.Repo)
	if base == "" || repo == "" || number <= 0 {
		return ""
	}
	if domain == event.DomainPR {
		return fmt.Sprintf("%s/%s/pulls/%d", base, repo, number)
	}
	return fmt.Sprintf("%s/%s/issues/%d", base, repo, number)
}

// attachEventWorkers fills the handling worker ID for accepted deliveries.
// Priority: processed marker with worker attribution (new workers) > active
// pending/recent-error summary or reply record fallback (legacy/history).
func (s *Server) attachEventWorkers(events []state.HookEvent) []state.HookEvent {
	byDelivery := map[string]string{}
	if workers, _, err := s.listWorkersWithAgents(); err == nil {
		for _, w := range workers {
			if w.Summary == nil {
				continue
			}
			managed := map[string]bool{}
			for _, project := range w.Projects {
				if p := strings.ToLower(strings.TrimSpace(project)); p != "" {
					managed[p] = true
				}
			}
			// Pending outbox summaries come from the shared KV state and can
			// contain events for projects this worker does not manage; filter by
			// the worker's configured project list before using them as fallback.
			pendingAllowed := func(key string) bool {
				if len(managed) == 0 {
					return true
				}
				parts := strings.Split(strings.TrimSpace(key), "/")
				if len(parts) < 3 {
					return true
				}
				return managed[strings.ToLower(strings.TrimSpace(parts[1]))]
			}
			for _, p := range w.Summary.Pending {
				if !pendingAllowed(p.Key) {
					continue
				}
				for _, delivery := range p.Deliveries {
					if delivery != "" && byDelivery[delivery] == "" {
						byDelivery[delivery] = w.WorkerID
					}
				}
			}
			for _, re := range w.Summary.RecentErrors {
				if !pendingAllowed(re.Key) {
					continue
				}
				if re.Delivery != "" && byDelivery[re.Delivery] == "" {
					byDelivery[re.Delivery] = w.WorkerID
				}
			}
		}
	}
	if replies, err := s.backend.ListReplies(500); err == nil {
		for _, rep := range replies {
			if rep.Delivery != "" && rep.WorkerID != "" && byDelivery[rep.Delivery] == "" {
				byDelivery[rep.Delivery] = rep.WorkerID
			}
		}
	}
	lookup, hasLookup := s.backend.(ProcessedWorkerBackend)
	out := make([]state.HookEvent, len(events))
	for i, ev := range events {
		ev.WorkerID = ""
		if ev.Status == "accepted" && ev.Delivery != "" {
			workerID := ""
			if hasLookup {
				if rec, found, err := lookup.GetProcessedDelivery(ev.Project + ":" + ev.Delivery); err == nil && found {
					workerID = strings.TrimSpace(rec.WorkerID)
				}
			}
			if workerID == "" {
				workerID = byDelivery[ev.Delivery]
			}
			ev.WorkerID = workerID
		}
		out[i] = ev
	}
	return out
}

// attachEventURLs fills the resource URL for audit events recorded before the
// URL was persisted. Existing URLs are kept unchanged.
func (s *Server) attachEventURLs(events []state.HookEvent) []state.HookEvent {
	projects := map[string]settings.Project{}
	if doc, ok, err := s.loadDoc(); err == nil && ok {
		for _, p := range doc.Projects {
			projects[p.ID] = p
		}
	}
	out := make([]state.HookEvent, len(events))
	for i, ev := range events {
		if strings.TrimSpace(ev.URL) == "" && ev.Number > 0 {
			if p, ok := projects[ev.Project]; ok {
				ev.URL = resourceURL(p, ev.Domain, ev.Number)
			}
		}
		out[i] = ev
	}
	return out
}

func (s *Server) handleDeleteWorker(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "worker id is required")
		return
	}
	if err := s.backend.DeleteWorker(id); err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to delete worker")
		return
	}
	s.audit(r.Context(), "worker.delete", "worker:"+id, "")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

type resourceView struct {
	Key                     string                    `json:"key"`
	Project                 string                    `json:"project"`
	Domain                  string                    `json:"domain"`
	Number                  int                       `json:"number"`
	SessionID               string                    `json:"session_id"`
	SessionWorkerID         string                    `json:"session_worker_id,omitempty"`
	SessionInstanceID       string                    `json:"session_instance_id,omitempty"`
	Title                   string                    `json:"title,omitempty"`
	Deliveries              int                       `json:"deliveries"`
	LastCommentID           int64                     `json:"last_comment_id"`
	CreatedAt               string                    `json:"created_at,omitempty"`
	UpdatedAt               string                    `json:"updated_at,omitempty"`
	ContextStartedAt        string                    `json:"context_started_at,omitempty"`
	ContextTurns            int                       `json:"context_turns,omitempty"`
	ContextStage            string                    `json:"context_stage,omitempty"`
	ContextRotatedAt        string                    `json:"context_rotated_at,omitempty"`
	LastRotationReason      string                    `json:"last_rotation_reason,omitempty"`
	Checkpoint              *state.ResourceCheckpoint `json:"checkpoint,omitempty"`
	ApprovedBy              string                    `json:"approved_by,omitempty"`
	ApprovedAt              string                    `json:"approved_at,omitempty"`
	ApprovedRound           int                       `json:"approved_round,omitempty"`
	ApprovedCommentID       int64                     `json:"approved_comment_id,omitempty"`
	ApprovedDesignCommentID int64                     `json:"approved_design_comment_id,omitempty"`
}

type pendingView struct {
	Key        string `json:"key"`
	Project    string `json:"project"`
	Domain     string `json:"domain"`
	Number     int    `json:"number"`
	Delivery   string `json:"delivery"`
	Kind       string `json:"kind,omitempty"`
	Action     string `json:"action,omitempty"`
	Actor      string `json:"actor,omitempty"`
	ReceivedAt string `json:"received_at,omitempty"`
	Seq        uint64 `json:"seq,omitempty"`
}

func splitResourceKey(key string) (project, domain string, number int, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] != event.ProviderGitea {
		return "", "", 0, false
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil {
		return "", "", 0, false
	}
	return parts[1], parts[2], n, true
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	resources, err := s.backend.Resources()
	if err != nil {
		s.logf("control: list resources failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to list resources")
		return
	}
	views := make([]resourceView, 0, len(resources))
	for key, rec := range resources {
		rv := resourceView{
			Key: key, SessionID: rec.SessionID, Title: rec.Title,
			SessionWorkerID: rec.SessionWorkerID, SessionInstanceID: rec.SessionInstanceID,
			Deliveries: rec.Deliveries, LastCommentID: rec.LastCommentID,
			CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
			ContextStartedAt: rec.ContextStartedAt, ContextTurns: rec.ContextTurns,
			ContextStage: rec.ContextStage, ContextRotatedAt: rec.ContextRotatedAt,
			LastRotationReason: rec.LastRotationReason, Checkpoint: rec.Checkpoint,
			ApprovedBy: rec.ApprovedBy, ApprovedAt: rec.ApprovedAt, ApprovedRound: rec.ApprovedRound,
			ApprovedCommentID: rec.ApprovedCommentID, ApprovedDesignCommentID: rec.ApprovedDesignCommentID,
		}
		rv.Project, rv.Domain, rv.Number, _ = splitResourceKey(key)
		views = append(views, rv)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Key < views[j].Key })

	pendingByKey, err := s.backend.PendingByKey()
	if err != nil {
		s.logf("control: list pending failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to list pending events")
		return
	}
	pending := make([]pendingView, 0)
	for key, list := range pendingByKey {
		for _, item := range list {
			pv := pendingView{
				Key: key, Delivery: item.Event.Delivery, Kind: item.Event.Kind,
				Action: item.Event.Action, Actor: item.Event.Actor,
				ReceivedAt: item.ReceivedAt, Seq: item.Seq,
			}
			pv.Project, pv.Domain, pv.Number, _ = splitResourceKey(key)
			pending = append(pending, pv)
		}
	}
	sort.SliceStable(pending, func(i, j int) bool {
		if pending[i].Seq != pending[j].Seq {
			return pending[i].Seq < pending[j].Seq
		}
		return pending[i].Key < pending[j].Key
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"resources": views,
		"pending":   pending,
	})
}

func queryLimit(r *http.Request, def, max int) int {
	v := strings.TrimSpace(r.URL.Query().Get("limit"))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	events, err := s.backend.ListEvents(queryLimit(r, 100, 500))
	if err != nil {
		s.logf("control: list events failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to list events")
		return
	}
	events = s.attachWorkerStates(events)
	events = s.attachEventErrors(events)
	events = s.attachProcessingStates(events)
	events = s.attachEventWorkers(events)
	events = s.attachEventURLs(events)
	if events == nil {
		events = []state.HookEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleReplies(w http.ResponseWriter, r *http.Request) {
	replies, err := s.backend.ListReplies(queryLimit(r, 50, 500))
	if err != nil {
		s.logf("control: list replies failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to list replies")
		return
	}
	if replies == nil {
		replies = []state.ReplyRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"replies": replies})
}

// ---- replay & session reset ----

type replayRequest struct {
	Project  string `json:"project"`
	Domain   string `json:"domain"`
	Number   int    `json:"number"`
	Kind     string `json:"kind"`
	Action   string `json:"action"`
	Actor    string `json:"actor"`
	URL      string `json:"url"`
	Delivery string `json:"delivery"` // optional: look up the original event
}

func (s *Server) handleReplay(w http.ResponseWriter, r *http.Request) {
	var req replayRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Delivery != "" && (req.Project == "" || req.Number == 0) {
		events, err := s.backend.ListEvents(500)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "failed to look up event")
			return
		}
		for _, ev := range events {
			if ev.Delivery == req.Delivery && ev.Project != "" && ev.Number > 0 {
				req.Project, req.Domain, req.Number = ev.Project, ev.Domain, ev.Number
				req.Kind, req.Action, req.Actor = ev.Kind, ev.Action, ev.Actor
				break
			}
		}
		if req.Project == "" || req.Number == 0 {
			writeError(w, http.StatusNotFound, "event delivery not found or has no resource")
			return
		}
	}
	req.Project = strings.TrimSpace(req.Project)
	req.Domain = strings.TrimSpace(req.Domain)
	if req.Domain == "" {
		req.Domain = event.DomainIssue
	}
	req.Kind = strings.TrimSpace(req.Kind)
	if req.Kind == "" {
		req.Kind = "comment"
	}
	req.Action = strings.TrimSpace(req.Action)
	if req.Action == "" {
		req.Action = "created"
	}
	if req.Number <= 0 {
		writeError(w, http.StatusBadRequest, "number is required")
		return
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	idx := findProject(&doc, req.Project)
	if idx < 0 {
		writeError(w, http.StatusBadRequest, "project is not configured")
		return
	}
	p := doc.Projects[idx]
	if strings.TrimSpace(req.URL) == "" {
		req.URL = resourceURL(p, req.Domain, req.Number)
	}
	now := s.now()
	delivery := fmt.Sprintf("replay-%d-%d", now.UnixNano(), s.replay.Add(1))
	replayOf, replyCommentID := s.replayReplyTarget(req.Delivery)
	b := event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: p.ID, Repo: p.Repo, Domain: req.Domain, Number: req.Number,
		Kind: req.Kind, Action: req.Action, Actor: strings.TrimSpace(req.Actor),
		URL: req.URL, TS: now.Format(time.RFC3339), Replay: true,
		ReplayOf: replayOf, ReplyCommentID: replyCommentID,
		TriggerCommentID: triggerCommentIDFromURL(req.URL),
	}
	if err := b.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid replay event: "+err.Error())
		return
	}
	raw, err := json.Marshal(b)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode replay event")
		return
	}
	s.publishReplayEvent(w, r, b, raw, "replay", "manual replay")
}

// replayReplyTarget returns the original delivery being replayed and, when a
// previously recorded bot reply exists for it, the Gitea comment ID that the
// worker should edit in place. Lookup failures are best effort: the worker can
// still find the bot reply via the replay_of marker.
func (s *Server) replayReplyTarget(delivery string) (replayOf string, replyCommentID int64) {
	delivery = strings.TrimSpace(delivery)
	if delivery == "" {
		return "", 0
	}
	if lookup, ok := s.backend.(ReplyLookupBackend); ok {
		rec, found, err := lookup.FindReplyByDelivery(delivery)
		if err != nil {
			s.logf("control: lookup replay reply delivery=%s failed: %v", delivery, err)
		} else if found && rec.CommentID > 0 {
			return delivery, rec.CommentID
		}
	} else {
		replies, err := s.backend.ListReplies(500)
		if err != nil {
			s.logf("control: lookup replay reply delivery=%s failed: %v", delivery, err)
		} else {
			for _, rec := range replies {
				if rec.Delivery == delivery && rec.CommentID > 0 {
					return delivery, rec.CommentID
				}
			}
			for _, rec := range replies {
				if rec.ReplayOf == delivery && rec.CommentID > 0 {
					return delivery, rec.CommentID
				}
			}
		}
	}
	// KV replies are TTL-bounded; fall back to the long-term history ledger so
	// an older delivery can still be replayed and edit its bot comment.
	if history, ok := s.deliveryHistory(); ok {
		if commentID, found, err := history.FindDeliveryReplyComment(delivery); err != nil {
			s.logf("control: lookup history replay reply delivery=%s failed: %v", delivery, err)
		} else if found && commentID > 0 {
			return delivery, commentID
		}
	}
	return delivery, 0
}

// publishReplay publishes a replay event to the prefixed JetStream event
// stream and records an audit event. It returns the subject used.
func (s *Server) publishReplay(ctx context.Context, b event.Event, raw []byte, auditEvent, auditReason string) (string, error) {
	now := s.now()
	subject := b.SubjectForPrefix(s.cfg.KVPrefix)
	ctx, cancel := context.WithTimeout(ctx, s.cfg.PublishDeadline())
	defer cancel()
	if err := s.pub.Publish(ctx, subject, raw); err != nil {
		s.logf("control: replay publish failed project=%s subject=%s delivery=%s: %v", b.Project, subject, b.Delivery, err)
		_ = s.backend.AddEvent(state.HookEvent{
			Time: now.Format(time.RFC3339Nano), Project: b.Project, Delivery: b.Delivery,
			Event: auditEvent, Status: "error", Reason: "failed to publish replay",
			Subject: subject, Kind: b.Kind, Action: b.Action, Domain: b.Domain, Number: b.Number, URL: b.URL,
			ReplayOf: b.ReplayOf,
		})
		return subject, err
	}
	_ = s.backend.AddEvent(state.HookEvent{
		Time: now.Format(time.RFC3339Nano), Project: b.Project, Delivery: b.Delivery,
		Event: auditEvent, Status: "accepted", Reason: auditReason,
		Subject: subject, Actor: b.Actor, Kind: b.Kind, Action: b.Action, Domain: b.Domain, Number: b.Number, URL: b.URL,
		ReplayOf: b.ReplayOf,
	})
	s.audit(ctx, "replay."+auditEvent, "project:"+b.Project, fmt.Sprintf("domain=%s number=%d delivery=%s", b.Domain, b.Number, b.Delivery))
	s.recordReplayQueued(ctx, b, auditEvent, requestedByFromContext(ctx))
	s.logf("control: replay published project=%s subject=%s delivery=%s", b.Project, subject, b.Delivery)
	return subject, nil
}

// publishReplayEvent writes the REST replay response on top of publishReplay.
func (s *Server) publishReplayEvent(w http.ResponseWriter, r *http.Request, b event.Event, raw []byte, auditEvent, auditReason string) {
	subject, err := s.publishReplay(r.Context(), b, raw, auditEvent, auditReason)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeError(w, status, "failed to publish replay event")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "published",
		"delivery": b.Delivery,
		"subject":  subject,
		"event":    b,
	})
}

// ---- dead-letter queue ----

func (s *Server) dlqBackend() (DLQBackend, bool) {
	b, ok := s.backend.(DLQBackend)
	return b, ok
}

func (s *Server) handleListDLQ(w http.ResponseWriter, r *http.Request) {
	b, ok := s.dlqBackend()
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"records": []state.DLQRecord{}, "supported": false})
		return
	}
	records, err := b.ListDLQ(queryLimit(r, 100, 500))
	if err != nil {
		s.logf("control: list dlq failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "failed to list dead letters")
		return
	}
	if records == nil {
		records = []state.DLQRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records, "supported": true})
}

func (s *Server) handleGetDLQ(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "dead-letter id is required")
		return
	}
	b, ok := s.dlqBackend()
	if !ok {
		writeError(w, http.StatusNotImplemented, "dead-letter queue is not supported by this backend")
		return
	}
	rec, found, err := b.GetDLQ(id)
	if err != nil {
		s.logf("control: get dlq %s failed: %v", id, err)
		writeError(w, http.StatusServiceUnavailable, "failed to load dead letter")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "dead letter not found")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleDeleteDLQ(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "dead-letter id is required")
		return
	}
	b, ok := s.dlqBackend()
	if !ok {
		writeError(w, http.StatusNotImplemented, "dead-letter queue is not supported by this backend")
		return
	}
	if err := b.DeleteDLQ(id); err != nil {
		s.logf("control: delete dlq %s failed: %v", id, err)
		writeError(w, http.StatusServiceUnavailable, "failed to delete dead letter")
		return
	}
	s.audit(r.Context(), "dlq.delete", "dlq:"+id, "")
	s.logf("control: dead letter deleted id=%s", id)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleReplayDLQ(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "dead-letter id is required")
		return
	}
	b, ok := s.dlqBackend()
	if !ok {
		writeError(w, http.StatusNotImplemented, "dead-letter queue is not supported by this backend")
		return
	}
	rec, found, err := b.GetDLQ(id)
	if err != nil {
		s.logf("control: get dlq %s failed: %v", id, err)
		writeError(w, http.StatusServiceUnavailable, "failed to load dead letter")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "dead letter not found")
		return
	}
	stored := rec.Event
	projectID := strings.TrimSpace(stored.Project)
	if projectID == "" {
		projectID = strings.TrimSpace(rec.Project)
	}
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	idx := findProject(&doc, projectID)
	if idx < 0 {
		writeError(w, http.StatusBadRequest, "project is not configured")
		return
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
		writeError(w, http.StatusBadRequest, "invalid dead-letter event: "+err.Error())
		return
	}
	raw, err := json.Marshal(nb)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode replay event")
		return
	}
	reason := "dlq replay"
	if rec.Reason != "" {
		reason += " (" + rec.Reason + ")"
	}
	s.publishReplayEvent(w, r, nb, raw, "dlq_replay", reason)
}

func (s *Server) handleResetSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key     string `json:"key"`
		Project string `json:"project"`
		Domain  string `json:"domain"`
		Number  int    `json:"number"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		if strings.TrimSpace(req.Project) == "" || strings.TrimSpace(req.Domain) == "" || req.Number <= 0 {
			writeError(w, http.StatusBadRequest, "key or project/domain/number is required")
			return
		}
		key = fmt.Sprintf("%s/%s/%s/%d", event.ProviderGitea, strings.TrimSpace(req.Project), strings.TrimSpace(req.Domain), req.Number)
	}
	if _, domain, number, ok := splitResourceKey(key); !ok || (domain != event.DomainIssue && domain != event.DomainPR) || number <= 0 {
		writeError(w, http.StatusBadRequest, "invalid resource key")
		return
	}
	if err := s.backend.ResetSession(key); err != nil {
		s.logf("control: reset session %s failed: %v", key, err)
		writeError(w, http.StatusServiceUnavailable, "failed to reset session mapping")
		return
	}
	s.audit(r.Context(), "session.reset", "resource:"+key, "")
	s.logf("control: session mapping reset key=%s", key)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "key": key})
}

func (s *Server) handleOverview(w http.ResponseWriter, _ *http.Request) {
	doc, _, err := s.loadDoc()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to load platform config")
		return
	}
	workers, _, err := s.listWorkersWithAgents()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to list workers")
		return
	}
	resources, err := s.backend.Resources()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to list resources")
		return
	}
	pendingByKey, err := s.backend.PendingByKey()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "failed to list pending events")
		return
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
	writeJSON(w, http.StatusOK, map[string]any{
		"version":                  version.Version,
		"projects":                 len(doc.Projects),
		"config_revision":          doc.Revision,
		"config_updated_at":        doc.UpdatedAt,
		"workers_total":            len(workers),
		"workers_online":           online,
		"workers_available":        available,
		"resources":                len(resources),
		"pending":                  pendingTotal,
		"dlq":                      dlqTotal,
		"last_reconcile_at":        lastReconcileAt,
		"last_reconcile_checked":   lastChecked,
		"last_reconcile_submitted": lastSubmitted,
		"min_worker_version":       s.cfg.MinWorkerVersionValue(),
		"workers_outdated":         outdated,
		"workers_incompatible":     incompatible,
	})
}
