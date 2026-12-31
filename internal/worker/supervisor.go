package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/scheduler"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

const (
	maxReplyRunes  = 30000
	maxTitleRunes  = 80
	maxSessionName = 140
)

// Supervisor consumes events, evaluates triggers, drives OpenCode sessions
// and posts replies back to Gitea. One Supervisor owns one state store.
type Supervisor struct {
	cfg      *Config
	store    state.Store
	oc       *opencode.Client
	logf     func(string, ...any)
	now      func() time.Time
	started  time.Time
	nc       *nats.Conn
	ownsConn bool

	mu             sync.RWMutex
	projects       map[string]*ProjectConfig
	gitea          map[string]*gitea.Client
	workerSettings settings.WorkerSettings

	subMu        sync.Mutex
	js           nats.JetStreamContext
	schedJS      natsjs.JetStream
	runCtx       context.Context
	subStarted   bool
	subs         map[string]*jsSubscription
	scheduleSubs map[string]context.CancelFunc
	subWg        sync.WaitGroup

	// mergeScheduleHook/mergeDeleteScheduleHook are test seams overriding NATS
	// scheduled merge-due publishing/deletion. In production schedJS is used.
	mergeScheduleHook       func(ctx context.Context, due eventstream.MergeDue, deadline time.Time) (eventstream.ScheduleRef, error)
	mergeDeleteScheduleHook func(ctx context.Context, ref eventstream.ScheduleRef) error

	sched      *scheduler.Scheduler
	hb         *http.Client
	workspace  *workspaceManager
	guard      *guardrails
	guardStore state.ProjectGuardStore

	// inflightDeliveries deduplicates JetStream redeliveries of a delivery that
	// is still running (for example a long model turn exceeding AckWait). A
	// duplicate only extends AckWait; it must never enter the scheduler or be
	// mistaken for a displaced coalesced event.
	deliveryMu         sync.Mutex
	inflightDeliveries map[string]struct{}

	// Project-level active-worker ownership (sticky Phase 0). When
	// leaseStore is nil (file fallback or minimal tests) the supervisor keeps
	// the legacy behavior and treats every configured project as active.
	leaseStore            state.ProjectLeaseStore
	leaseInstanceID       string
	leaseHostname         string
	leaseSyncMu           sync.Mutex
	leaseMu               sync.Mutex
	ownedProjects         map[string]state.ProjectLeaseRecord
	projectLeaseDeadlines map[string]time.Time
	leaseNotes            map[string]string
	leaseFreeSince        map[string]time.Time
	projectLeaseTTL       time.Duration
	projectLeaseInterval  time.Duration
	primaryFailoverGrace  time.Duration
	// sessionOwnerInstance is a stable identity for this worker's local
	// OpenCode server (worker + host + URL hash). It survives worker process
	// restarts so sessions on the same machine remain reusable, while a
	// different machine/OpenCode instance never reuses an old session id.
	sessionOwnerInstance string

	reconcileMu sync.Mutex
	statsMu     sync.Mutex
	reconcile   reconcileState

	errMu        sync.Mutex
	recentErrors map[string]state.WorkerError
	errorOrder   []string

	mcpMu      sync.Mutex
	mcpApplied map[string]string

	// Version-incompatible degraded mode: stop task work/leases but keep the
	// heartbeat goroutine alive so the control plane can observe the worker.
	workCancelMu        sync.Mutex
	workCancel          context.CancelFunc
	observeOnly         atomic.Bool
	heartbeatAuthFailed atomic.Bool
}

const maxRecentWorkerErrors = 5

// jsSubscription is one durable JetStream pull subscription for a
// project/domain pair.
type jsSubscription struct {
	sub    *nats.Subscription
	cancel context.CancelFunc
}

type reconcileState struct {
	lastAt    string
	checked   int
	submitted int
}

// NewSupervisor builds a supervisor. gitea clients are created per configured
// project. logf may be nil.
func NewSupervisor(cfg *Config, store state.Store, oc *opencode.Client, logf func(string, ...any)) (*Supervisor, error) {
	if cfg == nil {
		return nil, errors.New("worker config is nil")
	}
	if store == nil {
		return nil, errors.New("worker state store is nil")
	}
	if oc == nil {
		return nil, errors.New("opencode client is nil")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	host, _ := os.Hostname()
	s := &Supervisor{
		cfg:                   cfg,
		store:                 store,
		oc:                    oc,
		logf:                  logf,
		now:                   func() time.Time { return time.Now().UTC() },
		started:               time.Now().UTC(),
		gitea:                 make(map[string]*gitea.Client, len(cfg.Projects)),
		projects:              make(map[string]*ProjectConfig, len(cfg.Projects)),
		hb:                    &http.Client{Timeout: 5 * time.Second},
		workspace:             newWorkspaceManager(cfg.WorkspaceRootPath(), logf),
		guard:                 newGuardrails(cfg.guardrails, nil),
		leaseHostname:         host,
		ownedProjects:         make(map[string]state.ProjectLeaseRecord),
		projectLeaseDeadlines: make(map[string]time.Time),
		leaseNotes:            make(map[string]string),
		leaseFreeSince:        make(map[string]time.Time),
		projectLeaseTTL:       60 * time.Second,
		projectLeaseInterval:  5 * time.Second,
		primaryFailoverGrace:  10 * time.Second,
		sessionOwnerInstance:  computeSessionOwnerInstance(cfg.WorkerID, cfg.OpenCode.URL),
		mcpApplied:            make(map[string]string),
		inflightDeliveries:    make(map[string]struct{}),
	}
	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		if p.Workflow != nil {
			workflow, err := settings.NormalizeWorkflowConfig(p.Workflow)
			if err != nil {
				return nil, fmt.Errorf("project %q: %w", p.ID, err)
			}
			p.Workflow = workflow
		}
		gc, err := gitea.NewClient(p.GiteaURL, workerGiteaToken(p), p.Repo)
		if err != nil {
			return nil, fmt.Errorf("project %q: %w", p.ID, err)
		}
		cp := *p
		s.projects[p.ID] = &cp
		s.gitea[p.ID] = gc
	}
	return s, nil
}

// SetNATSConn tells Run to reuse an existing NATS connection (normally the one
// backing the JetStream KV store). The supervisor does not close it.
func (s *Supervisor) SetNATSConn(nc *nats.Conn) { s.nc = nc }

// HeartbeatAuthFailed reports whether the most recent Run stopped because the
// relay rejected the worker's credentials (401/403). The caller should exit
// the process in that case instead of waiting to reacquire the lease.
func (s *Supervisor) HeartbeatAuthFailed() bool { return s.heartbeatAuthFailed.Load() }

// SetProjectLeaseStore enables project-level active-worker ownership using
// the per-process lease instance id acquired by main.
func (s *Supervisor) SetProjectLeaseStore(store state.ProjectLeaseStore, instanceID string) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	s.leaseStore = store
	s.leaseInstanceID = strings.TrimSpace(instanceID)
	s.ownedProjects = make(map[string]state.ProjectLeaseRecord)
	s.projectLeaseDeadlines = make(map[string]time.Time)
	s.leaseNotes = make(map[string]string)
	s.leaseFreeSince = make(map[string]time.Time)
}

func projectLeaseRole(p *ProjectConfig, workerID string) (eligible bool, primary bool) {
	if p == nil || strings.TrimSpace(p.PrimaryWorker) == "" {
		return true, true
	}
	if strings.TrimSpace(workerID) == strings.TrimSpace(p.PrimaryWorker) {
		return true, true
	}
	if len(p.StandbyWorkers) > 0 {
		for _, id := range p.StandbyWorkers {
			if strings.TrimSpace(id) == strings.TrimSpace(workerID) {
				return true, false
			}
		}
		return false, false
	}
	return true, false
}

func (s *Supervisor) leaseFreeSinceFor(projectID string, now time.Time) time.Time {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.leaseFreeSince == nil {
		s.leaseFreeSince = make(map[string]time.Time)
	}
	if since, ok := s.leaseFreeSince[projectID]; ok {
		return since
	}
	s.leaseFreeSince[projectID] = now
	return now
}

func (s *Supervisor) clearLeaseFreeSince(projectID string) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	delete(s.leaseFreeSince, projectID)
}

func computeSessionOwnerInstance(workerID, opencodeURL string) string {
	host, _ := os.Hostname()
	payload := strings.TrimSpace(workerID) + "\n" +
		strings.TrimRight(strings.TrimSpace(opencodeURL), "/") + "\n" + host
	sum := sha256.Sum256([]byte(payload))
	return "oc-" + hex.EncodeToString(sum[:8])
}

func (s *Supervisor) projectLeaseEnabled() bool {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	return s.leaseStore != nil
}

func (s *Supervisor) projectOwned(projectID string) bool {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.leaseStore == nil {
		return true
	}
	_, ok := s.ownedProjects[projectID]
	return ok
}

func (s *Supervisor) setOwnedProject(rec state.ProjectLeaseRecord) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.ownedProjects == nil {
		s.ownedProjects = make(map[string]state.ProjectLeaseRecord)
	}
	if s.projectLeaseDeadlines == nil {
		s.projectLeaseDeadlines = make(map[string]time.Time)
	}
	s.ownedProjects[rec.ProjectID] = rec
	s.projectLeaseDeadlines[rec.ProjectID] = s.now().Add(s.projectLeaseTTL)
	delete(s.leaseNotes, rec.ProjectID)
}

func (s *Supervisor) projectLeaseDeadline(projectID string) (time.Time, bool) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	deadline, ok := s.projectLeaseDeadlines[projectID]
	return deadline, ok
}

func (s *Supervisor) dropOwnedProject(projectID string) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	delete(s.ownedProjects, projectID)
	delete(s.projectLeaseDeadlines, projectID)
	delete(s.leaseNotes, projectID)
	delete(s.leaseFreeSince, projectID)
}

func (s *Supervisor) logLeaseNote(projectID, note, format string) {
	s.leaseMu.Lock()
	if s.leaseNotes == nil {
		s.leaseNotes = make(map[string]string)
	}
	if s.leaseNotes[projectID] == note {
		s.leaseMu.Unlock()
		return
	}
	s.leaseNotes[projectID] = note
	s.leaseMu.Unlock()
	s.logf(format, projectID, note)
}

func (s *Supervisor) activeProjectIDs() []string {
	s.mu.RLock()
	ids := make([]string, 0, len(s.projects))
	for id := range s.projects {
		ids = append(ids, id)
	}
	s.mu.RUnlock()
	sort.Strings(ids)
	if !s.projectLeaseEnabled() {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if s.projectOwned(id) {
			out = append(out, id)
		}
	}
	return out
}

// projectLeaseLoop periodically renews held project leases and lets standby
// workers retry acquisition after an owner expires or goes offline.
func (s *Supervisor) projectLeaseLoop(ctx context.Context) {
	interval := s.projectLeaseInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.syncProjectLeases(ctx)
		}
	}
}

// syncProjectLeases reconciles project-level active-worker ownership with the
// current project set. Only held projects subscribe/pull/reconcile; newly
// acquired projects recover their durable pending outbox entries.
func (s *Supervisor) syncProjectLeases(ctx context.Context) {
	if !s.projectLeaseEnabled() {
		return
	}
	s.leaseSyncMu.Lock()
	defer s.leaseSyncMu.Unlock()
	projects := s.snapshotProjects()
	ids := make([]string, 0, len(projects))
	for id := range projects {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	desired := make(map[string]bool, len(ids))
	changed := false
	newlyAcquired := make([]string, 0, len(ids))
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		project := projects[id]
		eligible, primary := projectLeaseRole(project, s.cfg.WorkerID)
		if !eligible {
			note := fmt.Sprintf("not_eligible primary_worker=%s standby_workers=%s",
				strings.TrimSpace(project.PrimaryWorker), strings.Join(project.StandbyWorkers, ","))
			s.logLeaseNote(id, note, "worker: project routing excludes this worker project=%s %s")
			continue
		}
		desired[id] = true
		if s.projectOwned(id) {
			rec, err := s.leaseStore.RenewProjectLease(id, s.cfg.WorkerID, s.leaseInstanceID, s.projectLeaseTTL)
			if err == nil {
				s.setOwnedProject(rec)
				continue
			}
			if errors.Is(err, state.ErrProjectLeaseLost) {
				s.dropOwnedProject(id)
				changed = true
				s.logf("worker: project lease lost project=%s worker_id=%s instance_id=%s: %v; leaving active role",
					id, s.cfg.WorkerID, s.leaseInstanceID, err)
				continue
			}
			// Transient NATS/KV errors (timeouts, disconnects) do not mean
			// another worker owns the project. Keep the active role while the
			// local lease deadline still has safety margin, and retry on the
			// next lease loop tick.
			now := s.now()
			deadline, ok := s.projectLeaseDeadline(id)
			if ok && now.Add(leaseExpiryMargin(s.projectLeaseTTL)).Before(deadline) {
				s.logLeaseNote(id, fmt.Sprintf("error=%v", err),
					"worker: project lease renew failed project=%s %s; retrying")
				continue
			}
			s.dropOwnedProject(id)
			changed = true
			s.logf("worker: project lease renew failed project=%s worker_id=%s instance_id=%s: %v; lease expired, leaving active role",
				id, s.cfg.WorkerID, s.leaseInstanceID, err)
			continue
		}
		// A configured standby lets the primary worker start/acquire first:
		// while another live lease exists it stays standby, and when the lease
		// is absent/expired it waits primaryFailoverGrace before taking over.
		if !primary {
			now := s.now()
			current, found, err := s.leaseStore.GetProjectLease(id)
			if err != nil {
				s.logLeaseNote(id, fmt.Sprintf("error=%v", err), "worker: project lease acquire failed project=%s %s")
				continue
			}
			if found && current.ExpiresAt > now.UnixMilli() &&
				(current.WorkerID != s.cfg.WorkerID || current.InstanceID != s.leaseInstanceID) {
				s.clearLeaseFreeSince(id)
				note := fmt.Sprintf("owner_worker=%s owner_instance=%s epoch=%d expires_at=%s",
					current.WorkerID, current.InstanceID, current.Epoch, time.UnixMilli(current.ExpiresAt).UTC().Format(time.RFC3339))
				s.logLeaseNote(id, note, "worker: project lease standby project=%s %s")
				continue
			}
			since := s.leaseFreeSinceFor(id, now)
			if grace := s.primaryFailoverGrace; grace > 0 && now.Sub(since) < grace {
				remaining := (grace - now.Sub(since)).Round(time.Second)
				if remaining <= 0 {
					remaining = time.Millisecond
				}
				note := fmt.Sprintf("waiting_for_primary_worker=%s grace_remaining=%s",
					strings.TrimSpace(project.PrimaryWorker), remaining)
				s.logLeaseNote(id, note, "worker: project lease standby project=%s %s")
				continue
			}
		}
		rec, err := s.leaseStore.AcquireProjectLease(id, s.cfg.WorkerID, s.leaseInstanceID, s.leaseHostname, s.projectLeaseTTL)
		if err != nil {
			if errors.Is(err, state.ErrProjectLeaseHeld) {
				s.clearLeaseFreeSince(id)
				note := err.Error()
				var held *state.ProjectLeaseHeldError
				if errors.As(err, &held) {
					note = fmt.Sprintf("owner_worker=%s owner_instance=%s epoch=%d expires_at=%s",
						held.WorkerID, held.InstanceID, held.Epoch, held.ExpiresAt.UTC().Format(time.RFC3339))
				}
				s.logLeaseNote(id, note, "worker: project lease standby project=%s %s")
			} else {
				s.logLeaseNote(id, fmt.Sprintf("error=%v", err), "worker: project lease acquire failed project=%s %s")
			}
			continue
		}
		s.setOwnedProject(rec)
		s.clearLeaseFreeSince(id)
		newlyAcquired = append(newlyAcquired, id)
		changed = true
		s.logf("worker: project lease acquired project=%s worker_id=%s instance_id=%s epoch=%d expires_at=%s",
			id, rec.WorkerID, rec.InstanceID, rec.Epoch, time.UnixMilli(rec.ExpiresAt).UTC().Format(time.RFC3339))
	}
	// Release projects removed from this worker's configuration.
	s.leaseMu.Lock()
	removed := make([]string, 0)
	for id := range s.ownedProjects {
		if !desired[id] {
			removed = append(removed, id)
		}
	}
	s.leaseMu.Unlock()
	sort.Strings(removed)
	for _, id := range removed {
		s.dropOwnedProject(id)
		if err := s.leaseStore.ReleaseProjectLease(id, s.cfg.WorkerID, s.leaseInstanceID); err != nil && !errors.Is(err, state.ErrProjectLeaseLost) {
			s.logf("worker: project lease release failed project=%s: %v", id, err)
		}
		changed = true
		s.logf("worker: project lease released project=%s worker_id=%s", id, s.cfg.WorkerID)
	}
	if changed {
		if err := s.syncSubscriptions(); err != nil {
			s.logf("worker: reconcile subscriptions after project lease change failed: %v", err)
		}
	}
	for _, id := range newlyAcquired {
		s.recoverPendingForProject(id)
	}
}

// enterObserveOnly degrades a running worker when the server rejects its
// version: cancel task work/scheduler, stop subscriptions and release project
// leases immediately, while the heartbeat goroutine stays alive and switches to
// observe_only=true. Idempotent.
func (s *Supervisor) enterObserveOnly() {
	if !s.observeOnly.CompareAndSwap(false, true) {
		return
	}
	s.logf("worker: version incompatible; entering observe-only mode: stopping task processing/subscriptions and releasing project leases while keeping heartbeat")
	s.workCancelMu.Lock()
	cancel := s.workCancel
	s.workCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.unsubscribeAll()
	s.releaseProjectLeases()
}

func (s *Supervisor) releaseProjectLeases() {
	if !s.projectLeaseEnabled() {
		return
	}
	s.leaseSyncMu.Lock()
	defer s.leaseSyncMu.Unlock()
	s.leaseMu.Lock()
	ids := make([]string, 0, len(s.ownedProjects))
	for id := range s.ownedProjects {
		ids = append(ids, id)
	}
	s.leaseMu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		if err := s.leaseStore.ReleaseProjectLease(id, s.cfg.WorkerID, s.leaseInstanceID); err != nil && !errors.Is(err, state.ErrProjectLeaseLost) {
			s.logf("worker: project lease release failed project=%s: %v", id, err)
		}
		s.dropOwnedProject(id)
	}
}

func (s *Supervisor) recoverPendingForProject(projectID string) {
	if s.sched == nil {
		return
	}
	pending, err := s.store.PendingAll()
	if err != nil {
		s.logf("worker: load pending events project=%s failed: %v", projectID, err)
		return
	}
	count := 0
	for _, pb := range pending {
		if pb.Event.Project != projectID {
			continue
		}
		if s.deliveryInflight(pb.Event) {
			continue
		}
		s.sched.Submit(pb.Event)
		count++
	}
	if count > 0 {
		s.logf("worker: recovering %d pending event(s) project=%s", count, projectID)
	}
}

func (s *Supervisor) recoverPendingOwned() {
	if s.sched == nil {
		return
	}
	pending, err := s.store.PendingAll()
	if err != nil {
		s.logf("worker: load pending events failed: %v", err)
		return
	}
	count := 0
	for _, pb := range pending {
		if s.projectLeaseEnabled() && !s.projectOwned(pb.Event.Project) {
			continue
		}
		if s.deliveryInflight(pb.Event) {
			continue
		}
		s.sched.Submit(pb.Event)
		count++
	}
	if count > 0 {
		s.logf("worker: recovering %d pending event(s) from state", count)
	}
}

// SetProjectGuardStore overrides where shared project-level guardrails are
// enforced. Registered workers use the control-plane database-backed RPC store
// when Bootstrap reported the database backend; otherwise the supervisor falls
// back to the state store (JetStream KV) when it implements ProjectGuardStore.
func (s *Supervisor) SetProjectGuardStore(pg state.ProjectGuardStore) { s.guardStore = pg }

func (s *Supervisor) projectGuardStore() state.ProjectGuardStore {
	if s.guardStore != nil {
		return s.guardStore
	}
	if pg, ok := s.store.(state.ProjectGuardStore); ok {
		return pg
	}
	return nil
}

// ApplyPlatform atomically applies the shared KV platform document: this
// worker's online settings (managed projects and default model) plus the
// project list. Either everything validates and applies, or nothing changes.
func (s *Supervisor) ApplyPlatform(doc settings.Document) error {
	ws, err := settings.NormalizeWorkerSettings(doc.WorkerConfig(s.cfg.WorkerID))
	if err != nil {
		return fmt.Errorf("worker %s settings: %w", s.cfg.WorkerID, err)
	}
	return s.applyProjects(doc.Projects, &ws)
}

func workerManagesProject(projectID string, ws settings.WorkerSettings) bool {
	if len(ws.Projects) == 0 {
		return true
	}
	for _, id := range ws.Projects {
		if id == projectID {
			return true
		}
	}
	return false
}

// ApplyProjects validates and atomically applies a new project list using the
// current worker settings and reconciles NATS queue subscriptions.
func (s *Supervisor) ApplyProjects(projects []settings.Project) error {
	return s.applyProjects(projects, nil)
}

func (s *Supervisor) applyProjects(projects []settings.Project, wsUpdate *settings.WorkerSettings) error {
	s.mu.RLock()
	ws := s.workerSettings
	s.mu.RUnlock()
	effectiveGuardrails := s.cfg.guardrails
	if wsUpdate != nil {
		ws = *wsUpdate
		if ws.Guardrails != nil {
			agentGuardrails, err := parseGuardrailsSettings(ws.Guardrails)
			if err != nil {
				return fmt.Errorf("worker %s guardrails: %w", s.cfg.WorkerID, err)
			}
			effectiveGuardrails = mergeGuardrails(s.cfg.guardrails, agentGuardrails)
		}
	}
	nextProjects := make(map[string]*ProjectConfig, len(projects))
	nextGitea := make(map[string]*gitea.Client, len(projects))
	for i := range projects {
		p := projects[i]
		if !workerManagesProject(p.ID, ws) {
			continue
		}
		if wsUpdate != nil || ws.Role != "" {
			var err error
			p, err = settings.ApplyAgentRole(p, ws.Role)
			if err != nil {
				return fmt.Errorf("project %q: %w", p.ID, err)
			}
		}
		if err := validateWorkerProject(&p, s.cfg.WorkspaceRootPath(), s.cfg.OpenCode); err != nil {
			return err
		}
		if _, dup := nextProjects[p.ID]; dup {
			return fmt.Errorf("duplicate project id %q", p.ID)
		}
		gc, err := gitea.NewClient(p.GiteaURL, workerGiteaToken(&p), p.Repo)
		if err != nil {
			return fmt.Errorf("project %q: %w", p.ID, err)
		}
		cp := p
		nextProjects[p.ID] = &cp
		nextGitea[p.ID] = gc
	}
	s.mu.Lock()
	s.projects = nextProjects
	s.gitea = nextGitea
	if wsUpdate != nil {
		s.workerSettings = *wsUpdate
	}
	s.mu.Unlock()
	if wsUpdate != nil {
		s.guard.update(effectiveGuardrails)
	}
	s.logf("worker: applied projects=%d worker_id=%s", len(nextProjects), s.cfg.WorkerID)
	if err := s.syncSubscriptions(); err != nil {
		s.logf("worker: reconcile subscriptions after config change failed: %v", err)
		return err
	}
	// Refresh workspaces asynchronously after hot-reload; one project failing
	// must not block others or the config watcher.
	s.subMu.Lock()
	started, runCtx := s.subStarted, s.runCtx
	s.subMu.Unlock()
	if started && runCtx != nil {
		projectsCopy := make(map[string]*ProjectConfig, len(nextProjects))
		for id, p := range nextProjects {
			projectsCopy[id] = p
		}
		go s.prepareWorkspaces(runCtx, projectsCopy)
	}
	return nil
}

func projectGuardPolicy(raw *settings.GuardrailsConfig) (state.ProjectGuardPolicy, bool, error) {
	if raw == nil || raw.Disable {
		return state.ProjectGuardPolicy{}, false, nil
	}
	g, err := parseGuardrailsSettings(raw)
	if err != nil {
		return state.ProjectGuardPolicy{}, false, err
	}
	return state.ProjectGuardPolicy{
		MaxConcurrent:      g.maxConcurrent,
		MinTriggerInterval: g.minTriggerInterval,
		MaxPerMinute:       g.maxPerMinute,
		MaxPerDay:          g.maxPerDay,
		MaxFailures:        g.maxFailures,
		Cooldown:           g.cooldown,
	}, true, nil
}

func validateWorkerProject(p *ProjectConfig, workspaceRoot string, opencode OpenCodeConfig) error {
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	provider, err := settings.NormalizeProvider(p.Provider)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Provider = provider
	guardrails, err := settings.NormalizeGuardrails(p.Guardrails)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Guardrails = guardrails
	p.GiteaURL = strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
	p.Repo = strings.TrimSpace(p.Repo)
	p.BotUsername = strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
	p.Agent = strings.TrimSpace(p.Agent)
	workflow, err := settings.NormalizeWorkflowConfig(p.Workflow)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Workflow = workflow
	primaryWorker, standbyWorkers, err := settings.NormalizeProjectRouting(p.PrimaryWorker, p.StandbyWorkers)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.PrimaryWorker, p.StandbyWorkers = primaryWorker, standbyWorkers
	if !event.ValidProject(p.ID) {
		return fmt.Errorf("invalid project id %q", p.ID)
	}
	if _, _, err := event.OwnerRepo(p.Repo); err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	if p.GiteaURL == "" {
		return fmt.Errorf("project %q: gitea_url is required", p.ID)
	}
	if u, err := url.ParseRequestURI(p.GiteaURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("project %q has invalid gitea_url", p.ID)
	}
	if err := resolveWorkerTokens(p); err != nil {
		return err
	}
	if err := normalizeProjectWorkspace(p, workspaceRoot, opencode); err != nil {
		return err
	}
	settings.NormalizeTriggers(&p.Triggers)
	return nil
}

// prepareWorkspaces refreshes every configured project's checkout. Failures are
// logged per project and never abort the remaining projects; the first event
// for a failed project retries preparation on demand.
func (s *Supervisor) prepareWorkspaces(ctx context.Context, projects map[string]*ProjectConfig) {
	ids := make([]string, 0, len(projects))
	for id := range projects {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		p := projects[id]
		dir, err := s.workspace.Refresh(ctx, p)
		if err != nil {
			s.logf("worker: workspace project=%s failed: %v", id, err)
			continue
		}
		if dir != "" {
			s.logf("worker: workspace project=%s ready dir=%s", id, dir)
		}
	}
}

// syncSubscriptions aligns durable JetStream pull subscriptions with the
// current active project set. It is a no-op before Run has initialized the
// event stream. With project leases enabled, only projects owned by this
// worker bind/pull the deterministic durable consumer; standby workers keep
// an empty subscription set so events and reconcile stay on the active owner.
func (s *Supervisor) syncSubscriptions() error {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if !s.subStarted || s.nc == nil || s.js == nil || s.subs == nil {
		return nil
	}
	desired := make(map[string]*ProjectConfig)
	s.mu.RLock()
	for id, p := range s.projects {
		if s.projectLeaseEnabled() && !s.projectOwned(id) {
			continue
		}
		desired[id] = p
	}
	s.mu.RUnlock()

	// Remove subscriptions for projects that are gone or no longer owned.
	for key, jsSub := range s.subs {
		projectID, _, _ := strings.Cut(key, "/")
		if _, ok := desired[projectID]; !ok {
			jsSub.cancel()
			_ = jsSub.sub.Unsubscribe()
			delete(s.subs, key)
			s.logf("worker: unsubscribed project=%s", projectID)
		}
	}
	for projectID, cancel := range s.scheduleSubs {
		if _, ok := desired[projectID]; !ok {
			cancel()
			delete(s.scheduleSubs, projectID)
			s.logf("worker: unsubscribed schedule consumer project=%s", projectID)
		}
	}
	stream := eventstream.StreamName(s.cfg.KVPrefix)
	cfg := s.cfg.EventStreamConfig()
	// Bind schedule consumers before event consumers so a worker is ready to
	// receive merge-due wake-ups before it starts pulling issues/PRs.
	if s.schedJS != nil {
		schedStream := eventstream.ScheduleStreamName(s.cfg.KVPrefix)
		ctx := s.runCtx
		if ctx == nil {
			ctx = context.Background()
		}
		for id := range desired {
			if _, ok := s.scheduleSubs[id]; ok {
				continue
			}
			consumer, filter, err := eventstream.EnsureScheduleConsumer(ctx, s.schedJS, cfg, id)
			if err != nil {
				return fmt.Errorf("ensure schedule consumer project=%s: %w", id, err)
			}
			cons, err := s.schedJS.Consumer(ctx, schedStream, consumer)
			if err != nil {
				return fmt.Errorf("bind schedule consumer stream=%s consumer=%s: %w", schedStream, consumer, err)
			}
			schedCtx, schedCancel := context.WithCancel(ctx)
			s.scheduleSubs[id] = schedCancel
			s.subWg.Add(1)
			go s.pullScheduleLoop(schedCtx, cons, consumer, id)
			s.logf("worker: subscribed stream=%s consumer=%s filter=%s", schedStream, consumer, filter)
		}
	}
	for id := range desired {
		for _, domain := range []string{event.DomainIssue, event.DomainPR} {
			key := id + "/" + domain
			if _, ok := s.subs[key]; ok {
				continue
			}
			consumer, filter, err := eventstream.EnsureConsumer(s.js, cfg, desired[id].Provider, id, domain)
			if err != nil {
				return fmt.Errorf("ensure event consumer project=%s domain=%s: %w", id, domain, err)
			}
			sub, err := s.js.PullSubscribe(filter, consumer, nats.Bind(stream, consumer))
			if err != nil {
				return fmt.Errorf("bind event consumer stream=%s consumer=%s: %w", stream, consumer, err)
			}
			ctx, cancel := context.WithCancel(s.runCtx)
			s.subs[key] = &jsSubscription{sub: sub, cancel: cancel}
			s.subWg.Add(1)
			go s.pullLoop(ctx, sub, consumer, id, domain)
			s.logf("worker: subscribed stream=%s consumer=%s filter=%s", stream, consumer, filter)
		}
	}
	return nil
}

func (s *Supervisor) unsubscribeAll() {
	s.subMu.Lock()
	s.subStarted = false
	for key, jsSub := range s.subs {
		jsSub.cancel()
		_ = jsSub.sub.Unsubscribe()
		delete(s.subs, key)
	}
	for key, cancel := range s.scheduleSubs {
		cancel()
		delete(s.scheduleSubs, key)
	}
	s.subMu.Unlock()
	// Wait for pull loops to exit so no new work is submitted after shutdown.
	s.subWg.Wait()
}

// workerDefaultModel returns the worker's default model: online worker
// settings first, then the worker.json opencode.model fallback.
func (s *Supervisor) workerDefaultModel() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m := strings.TrimSpace(s.workerSettings.Model); m != "" {
		return m
	}
	return strings.TrimSpace(s.cfg.OpenCode.Model)
}

func (s *Supervisor) project(id string) (*ProjectConfig, *gitea.Client) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.projects[id], s.gitea[id]
}

func (s *Supervisor) snapshotProjects() map[string]*ProjectConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]*ProjectConfig, len(s.projects))
	for id, p := range s.projects {
		out[id] = p
	}
	return out
}

func (s *Supervisor) projectIDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.projects))
	for id := range s.projects {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Run connects to Core NATS, subscribes queue groups for every configured
// project/domain, recovers pending events from state and blocks until ctx is
// canceled. In-flight work is abandoned on shutdown and remains in the
// pending outbox for the next start.
func (s *Supervisor) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	workCtx, stopWork := context.WithCancel(runCtx)
	defer stopWork()
	s.workCancelMu.Lock()
	s.workCancel = stopWork
	s.workCancelMu.Unlock()
	defer func() {
		s.workCancelMu.Lock()
		s.workCancel = nil
		s.workCancelMu.Unlock()
	}()
	defer s.releaseProjectLeases()
	s.heartbeatAuthFailed.Store(false)

	if s.observeOnly.Load() {
		var wg sync.WaitGroup
		if s.cfg.RelayURL != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.heartbeatLoop(runCtx, cancel)
			}()
		}
		<-runCtx.Done()
		wg.Wait()
		return nil
	}

	s.sched = scheduler.NewScheduler(workCtx, s.handleTracked, s.logf, s.cfg.Retry.MaxAttempts, s.cfg.retryBackoff)

	nc := s.nc
	if nc == nil {
		var err error
		natsOpts := []nats.Option{
			nats.Name("forgeagent-worker-" + s.cfg.WorkerID),
			nats.MaxReconnects(-1),
			nats.ReconnectWait(time.Second),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
				if err != nil {
					s.logf("worker: nats disconnected: %v", err)
				}
			}),
			nats.ReconnectHandler(func(c *nats.Conn) {
				s.logf("worker: nats reconnected: %s", settings.RedactNATSURL(c.ConnectedUrl()))
			}),
		}
		if s.cfg.NATSUsernameValue() != "" {
			natsOpts = append(natsOpts, nats.UserInfo(s.cfg.NATSUsernameValue(), s.cfg.NATSPasswordValue()))
		}
		nc, err = nats.Connect(s.cfg.NATSURL, natsOpts...)
		if err != nil {
			return fmt.Errorf("connect NATS %s: %w", s.cfg.NATSURLDisplay(), err)
		}
		s.nc = nc
		s.ownsConn = true
	}
	if s.ownsConn {
		defer nc.Close()
	}

	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("jetstream context: %w", err)
	}
	if err := eventstream.EnsureStream(js, s.cfg.EventStreamConfig()); err != nil {
		return fmt.Errorf("ensure event stream: %w", err)
	}
	schedJS, err := natsjs.New(nc)
	if err != nil {
		return fmt.Errorf("jetstream schedule context: %w", err)
	}
	if err := eventstream.EnsureScheduleStream(workCtx, schedJS, s.cfg.EventStreamConfig()); err != nil {
		return fmt.Errorf("ensure schedule stream: %w", err)
	}
	s.subMu.Lock()
	s.js = js
	s.schedJS = schedJS
	s.runCtx = workCtx
	s.subs = make(map[string]*jsSubscription)
	s.scheduleSubs = make(map[string]context.CancelFunc)
	s.subStarted = true
	s.subMu.Unlock()
	if s.projectLeaseEnabled() {
		s.syncProjectLeases(workCtx)
	}
	if err := s.syncSubscriptions(); err != nil {
		return err
	}

	var wg sync.WaitGroup
	if s.projectLeaseEnabled() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.projectLeaseLoop(workCtx)
		}()
	}
	if s.cfg.RelayURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.heartbeatLoop(runCtx, cancel)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.reconcileLoop(workCtx)
	}()
	if s.workspace != nil && s.workspace.root != "" {
		projects := s.snapshotProjects()
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.prepareWorkspaces(workCtx, projects)
		}()
	}

	if !s.projectLeaseEnabled() {
		s.recoverPendingOwned()
	}
	stateDesc := "jetstream(kv)"
	if s.cfg.StateStoreKind() == "file" {
		stateDesc = s.cfg.StateFile
	}
	s.logf("worker: READY worker_id=%s state=%s event_stream=%s opencode=%s projects=%d active_projects=%d relay=%s",
		s.cfg.WorkerID, stateDesc, eventstream.StreamName(s.cfg.KVPrefix), s.cfg.OpenCode.URL,
		len(s.projectIDs()), len(s.activeProjectIDs()), s.cfg.RelayURL)

	<-runCtx.Done()
	s.logf("worker: stopping consumption; unprocessed work stays pending for recovery")
	s.unsubscribeAll()
	_ = nc.FlushTimeout(2 * time.Second)
	cancel()
	s.sched.Wait()
	wg.Wait()
	return nil
}

// pullLoop fetches batches from one durable pull consumer and hands valid
// events to the scheduler. Any message whose callback does not finish before
// shutdown is left unacknowledged so JetStream redelivers it.
func (s *Supervisor) pullLoop(ctx context.Context, sub *nats.Subscription, consumer, projectID, domain string) {
	defer s.subWg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		msgs, err := sub.Fetch(16, nats.Context(ctx))
		if len(msgs) > 0 {
			for _, msg := range msgs {
				if ctx.Err() != nil {
					return
				}
				s.onMessage(msg)
			}
		}
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) {
				continue
			}
			s.logf("worker: pull fetch project=%s domain=%s consumer=%s failed: %v",
				projectID, domain, consumer, err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

func (s *Supervisor) beginInflightDelivery(b event.Event) bool {
	key := s.processedID(b)
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if _, exists := s.inflightDeliveries[key]; exists {
		return false
	}
	s.inflightDeliveries[key] = struct{}{}
	return true
}

func (s *Supervisor) endInflightDelivery(b event.Event) {
	key := s.processedID(b)
	s.deliveryMu.Lock()
	delete(s.inflightDeliveries, key)
	s.deliveryMu.Unlock()
}

func (s *Supervisor) deliveryInflight(b event.Event) bool {
	key := s.processedID(b)
	s.deliveryMu.Lock()
	_, exists := s.inflightDeliveries[key]
	s.deliveryMu.Unlock()
	return exists
}

func (s *Supervisor) onMessage(msg *nats.Msg) {
	b, err := event.ParseEvent(msg.Data)
	if err != nil {
		s.logf("worker: rejecting invalid event subject=%s: %v; terminating", msg.Subject, err)
		_ = msg.Term()
		return
	}
	want := b.SubjectForPrefix(s.cfg.KVPrefix)
	if msg.Subject != want {
		s.logf("worker: rejecting event with mismatched subject msg=%s payload=%s delivery=%s; terminating",
			msg.Subject, want, b.Delivery)
		_ = msg.Term()
		return
	}
	if project, _ := s.project(b.Project); project == nil {
		s.logf("worker: rejecting event for unconfigured project=%s delivery=%s; terminating", b.Project, b.Delivery)
		_ = msg.Term()
		return
	}
	if !s.beginInflightDelivery(b) {
		// JetStream redelivered a delivery that is still being handled. Extend
		// AckWait on this message and do not schedule a duplicate wake-up.
		s.logf("worker: duplicate in-flight delivery=%s key=%s ignored; extending ack wait", b.Delivery, b.Key())
		if err := msg.InProgress(); err != nil {
			s.logf("worker: extend ack wait failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
		return
	}
	s.logf("worker: event received subject=%s key=%s delivery=%s kind=%s action=%s actor=%s",
		msg.Subject, b.Key(), b.Delivery, b.Kind, b.Action, b.Actor)
	s.sched.SubmitWithResult(b, func(done event.Event, resultErr error) {
		s.endInflightDelivery(b)
		s.completeMessage(msg, b, resultErr)
	})
}

// completeMessage settles one JetStream delivery once the scheduler reports a
// terminal outcome: AckSync on success, NakWithDelay on failure, or Term plus
// a DLQ record once max_deliver is reached. During shutdown the message is
// left pending so the next worker start receives it again.
func (s *Supervisor) completeMessage(msg *nats.Msg, b event.Event, resultErr error) {
	if s.runCtx != nil && s.runCtx.Err() != nil {
		s.logf("worker: shutdown; leaving delivery=%s unacknowledged for redelivery", b.Delivery)
		return
	}
	if resultErr == nil {
		// A displaced/coalesced event resolves its scheduler callback with nil
		// without going through handle/finish. Normal handled events already
		// wrote their full processed marker; only fill a coalesced marker when
		// none exists so a successful finish is never mislabeled as coalesced.
		processed, err := s.store.IsProcessed(s.processedID(b))
		if err != nil {
			s.logf("worker: check processed failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
			_ = msg.Nak()
			return
		}
		if !processed {
			if err := s.markProcessed(s.processedID(b), "coalesced"); err != nil {
				s.logf("worker: mark coalesced processed failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
				_ = msg.Nak()
				return
			}
		}
		if err := msg.AckSync(); err != nil {
			s.logf("worker: ack failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
		s.clearInflight(b)
		return
	}
	md, metaErr := msg.Metadata()
	if metaErr != nil {
		s.logf("worker: read message metadata key=%s delivery=%s failed: %v", b.Key(), b.Delivery, metaErr)
	}
	var delivered uint64
	if md != nil {
		delivered = md.NumDelivered
	}
	maxDeliver := uint64(s.cfg.EventStreamConfig().MaxDeliver)
	if delivered >= maxDeliver && delivered > 0 {
		s.deadLetter(b, msg, md, resultErr)
		if err := msg.Term(); err != nil {
			s.logf("worker: term failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
		return
	}
	delay := s.cfg.RetryBackoff()
	if delay <= 0 {
		delay = time.Second
	}
	if err := msg.NakWithDelay(delay); err != nil {
		s.logf("worker: nak failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
	}
	s.logf("worker: delivery failed key=%s delivery=%s delivered=%d/%d; scheduled redelivery in %s: %v",
		b.Key(), b.Delivery, delivered, maxDeliver, delay, resultErr)
}

// deadLetter stores a terminal failure in the KV DLQ bucket and clears the
// pending outbox entry so a restart does not retry ahead of operator replay.
func (s *Supervisor) deadLetter(b event.Event, msg *nats.Msg, md *nats.MsgMetadata, cause error) {
	journal, ok := s.store.(state.EventJournal)
	if !ok {
		s.logf("worker: dead-letter unavailable (state store is not JetStream KV) key=%s delivery=%s: %v",
			b.Key(), b.Delivery, cause)
		return
	}
	rec := state.DLQRecord{
		Project: b.Project, Delivery: b.Delivery, Key: b.Key(), Domain: b.Domain,
		Number: b.Number, Kind: b.Kind, Action: b.Action,
		WorkerID: strings.TrimSpace(s.cfg.WorkerID),
		Reason:   "max_deliver_exceeded", Error: cause.Error(),
		Event: b, Subject: msg.Subject,
	}
	if md != nil {
		rec.Attempts = int(md.NumDelivered)
		rec.NumDelivered = md.NumDelivered
		rec.Stream = md.Stream
		rec.Consumer = md.Consumer
		rec.StreamSeq = md.Sequence.Stream
	}
	if _, err := journal.AddDLQ(rec); err != nil {
		s.logf("worker: dead-letter key=%s delivery=%s failed: %v", b.Key(), b.Delivery, err)
	} else {
		s.logf("worker: dead-lettered key=%s delivery=%s reason=max_deliver_exceeded delivered=%d: %v",
			b.Key(), b.Delivery, rec.NumDelivered, cause)
	}
	if err := s.store.ClearPendingUpTo(b.Key(), b.Delivery); err != nil {
		s.logf("worker: clear pending after dead-letter key=%s delivery=%s failed: %v", b.Key(), b.Delivery, err)
	}
	s.clearInflight(b)
}

// clearInflight removes the KV inflight journal entry once a delivery reaches
// a terminal outcome (processed, dropped or dead-lettered).
func (s *Supervisor) clearInflight(b event.Event) {
	journal, ok := s.store.(state.EventJournal)
	if !ok {
		return
	}
	if err := journal.DeleteInflight(b.Project, b.Delivery); err != nil {
		s.logf("worker: clear inflight journal key=%s delivery=%s failed: %v", b.Key(), b.Delivery, err)
	}
}

func (s *Supervisor) processedID(b event.Event) string {
	return b.Project + ":" + b.Delivery
}

// finish marks a delivery as fully handled (or intentionally dropped) and
// clears its pending outbox entry (plus any older coalesced ones).
func (s *Supervisor) finish(b event.Event, recID string) error {
	return s.finishWithReason(b, recID, "")
}

func (s *Supervisor) markProcessed(recID, reason string) error {
	if attributed, ok := s.store.(interface {
		MarkProcessedByReason(delivery, workerID, reason string) error
	}); ok {
		return attributed.MarkProcessedByReason(recID, s.cfg.WorkerID, reason)
	}
	if attributed, ok := s.store.(interface {
		MarkProcessedBy(delivery, workerID string) error
	}); ok {
		return attributed.MarkProcessedBy(recID, s.cfg.WorkerID)
	}
	return s.store.MarkProcessed(recID)
}

func (s *Supervisor) finishWithReason(b event.Event, recID, reason string) error {
	if markErr := s.markProcessed(recID, reason); markErr != nil {
		return fmt.Errorf("mark processed: %w", markErr)
	}
	return s.finishAfterMark(b)
}

// finishWithState records the full processed marker including implementation
// and PR linkage snapshot when available, then clears pending/inflight/DLQ.
func (s *Supervisor) finishWithState(b event.Event, recID, reason string, rec *state.ResourceState, res *resourceData) error {
	recorder, ok := s.store.(interface {
		MarkProcessedResult(rec state.ProcessedDelivery) error
	})
	if !ok || rec == nil {
		return s.finishWithReason(b, recID, reason)
	}
	marker := state.ProcessedDelivery{
		Delivery: recID, WorkerID: strings.TrimSpace(s.cfg.WorkerID), Reason: reason,
		ImplementationStatus: strings.TrimSpace(rec.ImplementationState),
		ClaimCommentID:       rec.ImplementationClaimID,
		ImplementationBranch: strings.TrimSpace(rec.ImplementationBranch),
		ImplementationOwner:  strings.TrimSpace(rec.ImplementationOwner),
		PRNumber:             rec.ImplementationPRNumber,
		PRURL:                strings.TrimSpace(rec.ImplementationPRURL),
	}
	if b.Domain == event.DomainIssue {
		marker.DesignRound = rec.ApprovedRound
		if marker.DesignRound <= 0 {
			marker.DesignRound = rec.DesignRound
		}
		marker.DesignCommentID = rec.ApprovedDesignCommentID
		if marker.DesignCommentID <= 0 {
			marker.DesignCommentID = rec.DesignCommentID
		}
	}
	if res != nil && res.pr != nil {
		marker.LinkedIssues = linkedIssueNumbers(res.pr.Body)
	}
	if len(marker.LinkedIssues) == 0 && b.Domain == event.DomainIssue && marker.PRNumber > 0 && b.Number > 0 {
		marker.LinkedIssues = []int{b.Number}
	}
	if err := recorder.MarkProcessedResult(marker); err != nil {
		return fmt.Errorf("mark processed result: %w", err)
	}
	return s.finishAfterMark(b)
}

func (s *Supervisor) finishAfterMark(b event.Event) error {
	if err := s.store.ClearPendingUpTo(b.Key(), b.Delivery); err != nil {
		return fmt.Errorf("clear pending event: %w", err)
	}
	s.clearInflight(b)
	s.clearStaleDLQ(b)
	return nil
}

// clearStaleDLQ removes a dead-letter record left behind by a TTL sweep that
// raced with this delivery completing successfully.
func (s *Supervisor) clearStaleDLQ(b event.Event) {
	journal, ok := s.store.(state.EventJournal)
	if !ok {
		return
	}
	id := state.DLQKey(b.Project, b.Delivery)
	if id == "" {
		return
	}
	rec, found, err := journal.GetDLQ(id)
	if err != nil {
		s.logf("worker: inspect stale dlq key=%s delivery=%s failed: %v", b.Key(), b.Delivery, err)
		return
	}
	if !found {
		return
	}
	if rec.Reason != "ttl_expired" && rec.Reason != "max_deliver_exceeded" {
		return
	}
	if err := journal.DeleteDLQ(id); err != nil {
		s.logf("worker: clear stale dlq key=%s delivery=%s failed: %v", b.Key(), b.Delivery, err)
		return
	}
	s.logf("worker: cleared stale dlq key=%s delivery=%s reason=%s after completion", b.Key(), b.Delivery, rec.Reason)
}

type resourceData struct {
	issue    *gitea.Issue
	pr       *gitea.PullRequest
	comments []gitea.Comment
	diff     string
}

func (s *Supervisor) fetchResource(ctx context.Context, gc *gitea.Client, b event.Event) (*resourceData, error) {
	issue, err := gc.GetIssue(ctx, b.Number)
	if err != nil {
		return nil, err
	}
	comments, err := gc.ListComments(ctx, b.Number)
	if err != nil {
		return nil, err
	}
	res := &resourceData{issue: issue, comments: comments}
	if b.Domain == event.DomainPR {
		pr, err := gc.GetPullRequest(ctx, b.Number)
		if err != nil {
			return nil, err
		}
		res.pr = pr
		diff, err := gc.GetPullDiff(ctx, b.Number)
		if err != nil {
			s.logf("worker: pull diff unavailable key=%s: %v", b.Key(), err)
		} else {
			res.diff = diff
		}
	}
	return res, nil
}

// handleTracked wraps handle to keep a small in-memory view of current/last
// worker processing failures for heartbeat reporting and console diagnostics.
func (s *Supervisor) handleTracked(ctx context.Context, b event.Event) error {
	err := s.handle(ctx, b)
	if err != nil {
		s.recordRecentError(b, err)
	} else {
		s.clearRecentError(b)
	}
	return err
}

func recentErrorID(b event.Event) string {
	if strings.TrimSpace(b.Delivery) != "" {
		return b.Delivery
	}
	return b.Key()
}

func (s *Supervisor) recordRecentError(b event.Event, err error) {
	if err == nil {
		return
	}
	msg := strings.TrimSpace(err.Error())
	if runes := []rune(msg); len(runes) > 500 {
		msg = string(runes[:500])
	}
	entry := state.WorkerError{
		Key: b.Key(), Delivery: b.Delivery, Kind: b.Kind, Action: b.Action,
		Error: msg, At: s.now().UTC().Format(time.RFC3339),
	}
	id := recentErrorID(b)
	s.errMu.Lock()
	defer s.errMu.Unlock()
	if s.recentErrors == nil {
		s.recentErrors = make(map[string]state.WorkerError)
	}
	if _, exists := s.recentErrors[id]; !exists {
		s.errorOrder = append(s.errorOrder, id)
	}
	s.recentErrors[id] = entry
	for len(s.errorOrder) > maxRecentWorkerErrors {
		oldest := s.errorOrder[0]
		s.errorOrder = s.errorOrder[1:]
		delete(s.recentErrors, oldest)
	}
}

func (s *Supervisor) clearRecentError(b event.Event) {
	id := recentErrorID(b)
	s.errMu.Lock()
	defer s.errMu.Unlock()
	if _, ok := s.recentErrors[id]; !ok {
		// Even a different delivery for the same resource can clear a stale
		// recent error after a newer successful retry/replay.
		matched := false
		for _, existing := range s.errorOrder {
			if entry, ok := s.recentErrors[existing]; ok && entry.Key == b.Key() {
				matched = true
				break
			}
		}
		if !matched {
			return
		}
	}
	kept := s.errorOrder[:0]
	for _, existing := range s.errorOrder {
		entry, ok := s.recentErrors[existing]
		if existing == id || (ok && entry.Key == b.Key()) {
			delete(s.recentErrors, existing)
			continue
		}
		kept = append(kept, existing)
	}
	s.errorOrder = kept
}

func (s *Supervisor) snapshotRecentErrors() []state.WorkerError {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	if len(s.errorOrder) == 0 {
		return nil
	}
	out := make([]state.WorkerError, 0, len(s.errorOrder))
	// Newest first for console display.
	for i := len(s.errorOrder) - 1; i >= 0; i-- {
		if entry, ok := s.recentErrors[s.errorOrder[i]]; ok {
			out = append(out, entry)
		}
	}
	return out
}

func (s *Supervisor) handle(ctx context.Context, b event.Event) (retErr error) {
	if err := b.Validate(); err != nil {
		s.logf("worker: dropping invalid event delivery=%s: %v", b.Delivery, err)
		return nil
	}
	recID := s.processedID(b)
	processed, err := s.store.IsProcessed(recID)
	if err != nil {
		return fmt.Errorf("check processed: %w", err)
	}
	if processed {
		s.logf("worker: skip already processed key=%s delivery=%s", b.Key(), b.Delivery)
		if err := s.store.ClearPendingUpTo(b.Key(), b.Delivery); err != nil {
			return fmt.Errorf("clear stale pending event: %w", err)
		}
		s.clearInflight(b)
		return nil
	}
	project, gc := s.project(b.Project)
	if project == nil || gc == nil {
		s.logf("worker: dropping event for unconfigured project=%q delivery=%s", b.Project, b.Delivery)
		return s.finishWithReason(b, recID, "unconfigured_project")
	}
	if !s.projectOwned(project.ID) {
		return fmt.Errorf("project %q is not owned by worker %s", project.ID, s.cfg.WorkerID)
	}
	if b.Repo != "" && !strings.EqualFold(b.Repo, project.Repo) {
		s.logf("worker: dropping event repository=%q (project %q is bound to %q) delivery=%s",
			b.Repo, project.ID, project.Repo, b.Delivery)
		return s.finishWithReason(b, recID, "repo_mismatch")
	}
	if project.Paused {
		s.logf("worker: project paused key=%s delivery=%s; dropping without model call", b.Key(), b.Delivery)
		s.replyPausedMention(ctx, gc, project, b)
		return s.finishWithReason(b, recID, "project_paused")
	}

	// Persist the event before doing any work so a crash or failed attempt is
	// recovered at the next start. AddPending is idempotent per delivery.
	if _, err := s.store.AddPending(b); err != nil {
		return fmt.Errorf("persist pending event: %w", err)
	}

	res, err := s.fetchResource(ctx, gc, b)
	if err != nil {
		if gitea.IsNotFound(err) {
			s.logf("worker: dropping event, resource not found key=%s delivery=%s", b.Key(), b.Delivery)
			return s.finishWithReason(b, recID, "resource_not_found")
		}
		return fmt.Errorf("fetch gitea resource: %w", err)
	}
	if res.issue != nil && strings.Contains(res.issue.Body, settings.WorkflowGuideMarkerPrefix) {
		s.logf("worker: dropping event for read-only workflow guide issue key=%s delivery=%s", b.Key(), b.Delivery)
		return s.finishWithReason(b, recID, "workflow_guide_issue")
	}
	if b.TriggerCommentID > 0 {
		located := false
		for _, c := range res.comments {
			if c.ID == b.TriggerCommentID {
				located = true
				break
			}
		}
		if located {
			s.logf("worker: trigger comment located in current Gitea state key=%s delivery=%s comment=%d",
				b.Key(), b.Delivery, b.TriggerCommentID)
		} else {
			s.logf("worker: WARNING trigger comment=%d missing from current Gitea state key=%s delivery=%s; continuing with current state",
				b.TriggerCommentID, b.Key(), b.Delivery)
		}
	}

	mentionReply := explicitMentionTriggerComment(project, b, res.comments)
	rec, hasRec, err := s.store.Resource(b.Key())
	if err != nil {
		return fmt.Errorf("read resource state: %w", err)
	}
	if !hasRec {
		rec = state.ResourceState{}
	}
	replayTarget, hasReplayTarget := findReplayTargetComment(res.comments, b, project.BotUsername)
	if b.Replay && replayTargetInvalid(res.comments, b, project.BotUsername) {
		s.logf("worker: replay target comment=%d is not a bot reply; refusing to edit and falling back to a new reply", b.ReplyCommentID)
	} else if b.Replay && b.ReplyCommentID > 0 && !hasReplayTarget {
		s.logf("worker: replay target comment=%d not found; falling back to a new reply", b.ReplyCommentID)
	}
	hasSession := strings.TrimSpace(rec.SessionID) != ""
	var wf *workflowDecision
	var decision Decision
	onboardingTurn := b.Kind == "onboarding" && b.Action == "start"
	if onboardingTurn {
		wf = &workflowDecision{
			Handled: true, Triggered: true, Action: "issue_onboarding",
			MaxCommentID: maxCommentID(res.comments),
			Instructions: onboardingInstructions(project, b, res.issue),
		}
		decision = Decision{Triggered: true, Reasons: []string{"onboarding"}, MaxCommentID: maxCommentID(res.comments), Instructions: wf.Instructions}
	} else if workflowEnabled(project) {
		var werr error
		wf, werr = s.evaluateWorkflow(ctx, gc, project, b, res, &rec)
		if werr != nil {
			return fmt.Errorf("evaluate workflow: %w", werr)
		}
		if wf == nil {
			wf = &workflowDecision{}
		}
		if wf.Handled && !wf.Triggered {
			if wf.Action == "design_approve" {
				if err := s.handleDesignApproval(ctx, gc, project, b, res, &rec, wf); err != nil {
					return err
				}
				freshIssue, err := gc.GetIssue(ctx, b.Number)
				if err != nil {
					return fmt.Errorf("refresh issue after design approval: %w", err)
				}
				res.issue = freshIssue
				if impl := s.issueImplementationDecision(project, b, res, &rec); impl != nil {
					wf = impl
				} else {
					s.logf("worker: design approved; no automatic implementation start key=%s delivery=%s approved_label=%s", b.Key(), b.Delivery, project.Workflow.Design.ApprovedLabel)
					return s.finishWithState(b, recID, "", &rec, res)
				}
			} else {
				if strings.TrimSpace(wf.Reply) != "" {
					if err := s.postWorkflowNoticeReply(ctx, gc, project, b, res, wf.Reply); err != nil {
						return err
					}
				}
				reason := "workflow_handled"
				if detail := strings.TrimSpace(wf.Reason); detail != "" {
					reason += ": " + detail
				}
				if strings.TrimSpace(wf.Reply) != "" {
					// A deterministic notice comment was posted, so this is a
					// replied delivery rather than a no-reply skip (decision 45/52).
					reason = ""
				} else if mentionReply && !wf.ActionTaken {
					// Explicit @bot events that end up ignored must also get a
					// deterministic Gitea reply explaining the reason and next steps.
					if err := s.postIgnoredMentionReply(ctx, gc, project, b, res, reason); err != nil {
						return err
					}
				}
				nowStr := s.now().UTC().Format(time.RFC3339)
				rec.UpdatedAt = nowStr
				updateCheckpoint(&rec, resourceDisplayTitle(res), currentContextStage(project, b, wf, &rec), 0, "", b.Delivery, "workflow", nowStr)
				if err := s.store.PutResource(b.Key(), rec); err != nil {
					return fmt.Errorf("persist workflow resource state: %w", err)
				}
				s.logf("worker: workflow handled without model turn key=%s delivery=%s kind=%s action=%s actor=%s reason=%s",
					b.Key(), b.Delivery, b.Kind, b.Action, b.Actor, skipReasonDetail(wf.Reason))
				return s.finishWithReason(b, recID, reason)
			}
		}
		if wf.Handled && wf.Triggered {
			decision = Decision{
				Triggered: true, Reasons: []string{wf.Action}, NewComments: wf.NewComments,
				MaxCommentID: wf.MaxCommentID, Instructions: wf.Instructions,
			}
		}
	}
	if !onboardingTurn && (wf == nil || !wf.Triggered) {
		decision = evaluateTriggers(project, b, res.issue, res.pr, res.comments, rec.LastCommentID, hasSession)
	}
	if !decision.Triggered {
		s.logf("worker: not triggered key=%s delivery=%s kind=%s action=%s actor=%s",
			b.Key(), b.Delivery, b.Kind, b.Action, b.Actor)
		if mentionReply {
			if err := s.postIgnoredMentionReply(ctx, gc, project, b, res, "not_triggered"); err != nil {
				return err
			}
		}
		return s.finishWithReason(b, recID, "not_triggered")
	}
	s.logf("worker: triggered key=%s delivery=%s reasons=%v new_human_comments=%d",
		b.Key(), b.Delivery, decision.Reasons, len(decision.NewComments))

	if allowed, reason := s.guard.admit(b.Project, b.Key(), b.Delivery, s.now()); !allowed {
		s.logf("worker: guardrails blocked key=%s delivery=%s project=%s reason=%s", b.Key(), b.Delivery, b.Project, reason)
		return fmt.Errorf("project guardrails blocked: %s", reason)
	}
	if pg := s.projectGuardStore(); pg != nil {
		if policy, enabled, err := projectGuardPolicy(project.Guardrails); err != nil {
			return fmt.Errorf("project %s guardrails: %w", project.ID, err)
		} else if enabled {
			slotTTL := 2*s.cfg.WaitTimeout() + 5*time.Minute
			slot, allowed, reason, err := pg.AdmitProjectGuard(b.Project, b.Key(), b.Delivery, policy, s.now(), slotTTL)
			if err != nil {
				return fmt.Errorf("project guardrails: %w", err)
			}
			if !allowed {
				s.logf("worker: project guardrails blocked key=%s delivery=%s project=%s reason=%s", b.Key(), b.Delivery, b.Project, reason)
				return fmt.Errorf("project guardrails blocked: %s", reason)
			}
			defer func() {
				if err := pg.ReleaseProjectGuard(b.Project, slot); err != nil {
					s.logf("worker: release project guard slot failed project=%s: %v", b.Project, err)
				}
				if ctx.Err() != nil {
					return
				}
				if retErr != nil {
					tripped, err := pg.RecordProjectGuardFailure(b.Project, s.now(), policy.MaxFailures, policy.Cooldown)
					if err != nil {
						s.logf("worker: record project guard failure failed project=%s: %v", b.Project, err)
					} else if tripped {
						s.logf("worker: project guardrails circuit opened project=%s cooldown=%s: %v", b.Project, policy.Cooldown, retErr)
					}
					return
				}
				if err := pg.RecordProjectGuardSuccess(b.Project); err != nil {
					s.logf("worker: record project guard success failed project=%s: %v", b.Project, err)
				}
			}()
		}
	}
	if err := s.guard.acquire(ctx); err != nil {
		return err
	}
	defer s.guard.release()
	defer func() {
		if ctx.Err() != nil {
			return
		}
		if retErr != nil {
			if tripped, cooldown := s.guard.recordFailure(b.Project, s.now()); tripped {
				s.logf("worker: guardrails circuit opened project=%s cooldown=%s after failure: %v", b.Project, cooldown, retErr)
			}
			return
		}
		s.guard.recordSuccess(b.Project)
	}()

	workflowTurn := wf != nil && wf.Handled && wf.Triggered
	designAgentTurn := workflowTurn && wf.Action == "design_agent"
	workflowDesign := workflowTurn && wf.EditPlaceholder
	if workflowTurn && wf.Action == "issue_implement" {
		nowStr := s.now().UTC().Format(time.RFC3339)
		if strings.TrimSpace(rec.ImplementationState) == "" {
			rec.ImplementationState = "claiming"
			rec.ImplementationStartedAt = nowStr
		}
		rec.ImplementationOwner = wf.ImplementationOwner
		rec.ImplementationWorkerID = strings.TrimSpace(s.cfg.WorkerID)
		rec.ImplementationDelivery = b.Delivery
		rec.ImplementationBranch = implementationBranchName(project, b)
		rec.UpdatedAt = nowStr
		if err := s.store.PutResource(b.Key(), rec); err != nil {
			return fmt.Errorf("persist implementation claim state: %w", err)
		}
		wf.PreLabelsAdd = []string{wf.ClaimLabel}
	}
	if workflowTurn {
		if err := s.applyWorkflowLabels(ctx, gc, b, wf.PreLabelsAdd, wf.PreLabelsRemove); err != nil {
			_ = s.applyWorkflowLabels(ctx, gc, b, wf.PreLabelsRemove, wf.PreLabelsAdd)
			return fmt.Errorf("apply workflow pre labels: %w", err)
		}
		if wf.Action == "issue_implement" {
			claimID, err := s.ensureImplementationClaimComment(ctx, gc, project, b, res, wf, &rec)
			if err != nil {
				return fmt.Errorf("ensure implementation claim comment: %w", err)
			}
			rec.ImplementationClaimID = claimID
			rec.ImplementationState = "implementing"
			rec.UpdatedAt = s.now().UTC().Format(time.RFC3339)
			if err := s.store.PutResource(b.Key(), rec); err != nil {
				return fmt.Errorf("persist implementation claim: %w", err)
			}
		}
		if wf.Placeholder && rec.DesignPlaceholderID == 0 {
			phMsgID := "placeholder-" + b.Delivery
			body := workflowPlaceholderBody(designPlaceholderText(project, wf), s.cfg.WorkerID, s.agentRole(), b.Delivery, phMsgID, replayOfForEvent(b))
			created, err := gc.CreateComment(ctx, b.Number, body)
			if err != nil {
				_ = s.applyWorkflowLabels(ctx, gc, b, wf.PreLabelsRemove, wf.PreLabelsAdd)
				return fmt.Errorf("post workflow placeholder comment: %w", err)
			}
			rec.DesignPlaceholderID = created.ID
			rec.UpdatedAt = s.now().UTC().Format(time.RFC3339)
			if err := s.store.PutResource(b.Key(), rec); err != nil {
				return fmt.Errorf("persist workflow placeholder id: %w", err)
			}
			s.logf("worker: workflow placeholder posted key=%s delivery=%s comment=%d round=%d", b.Key(), b.Delivery, created.ID, wf.Round)
		}
	}
	designPlaceholderActive := workflowTurn && wf.Placeholder && rec.DesignPlaceholderID > 0
	processingPlaceholderActive := false
	if !b.Replay && !onboardingTurn && !designPlaceholderActive {
		if err := s.ensureProcessingPlaceholder(ctx, gc, project, b, res, &rec); err != nil {
			return err
		}
		processingPlaceholderActive = rec.ReplyPlaceholderID > 0
		rec.UpdatedAt = s.now().UTC().Format(time.RFC3339)
		if err := s.store.PutResource(b.Key(), rec); err != nil {
			return fmt.Errorf("persist processing placeholder id: %w", err)
		}
	}
	if processingPlaceholderActive {
		defer func() {
			if retErr == nil || rec.ReplyPlaceholderID == 0 {
				return
			}
			s.cleanupFailedProcessingPlaceholder(ctx, gc, b, &rec)
		}()
	}
	workflowSucceeded := false
	if workflowDesign {
		defer func() {
			if retErr == nil || workflowSucceeded {
				return
			}
			s.cleanupFailedDesignTurn(ctx, gc, project, b, &rec, wf, recID)
		}()
	}

	wsDir, pubCtx, err := s.prepareSessionWorkspace(ctx, gc, project, b, res, wf)
	if err != nil {
		return fmt.Errorf("prepare session workspace: %w", err)
	}
	mcpCfg := s.currentMCPConfig()
	mcpEnabled := mcpCfg != nil && mcpCfg.Enabled
	if mcpEnabled {
		if err := s.ensureMCP(ctx, wsDir, mcpCfg); err != nil {
			return fmt.Errorf("mcp_unavailable: %w", err)
		}
	} else if wsDir != "" {
		s.clearAppliedMCP(ctx, wsDir, mcpCfg)
	}
	title := sessionTitle(project, b, res)
	agent := project.Agent
	if agent == "" {
		agent = s.cfg.OpenCode.Agent
	}
	modelRaw := strings.TrimSpace(project.Model)
	if modelRaw == "" {
		modelRaw = s.workerDefaultModel()
	}
	modelRef, err := opencode.ParseModelRef(modelRaw)
	if err != nil {
		return fmt.Errorf("resolve model: %w", err)
	}
	perms := s.sessionPermissions(project, wsDir)
	policy := sessionPolicyFingerprint(agent, modelRaw, wsDir, perms, mcpPolicyKey(mcpCfg))
	contextStage := currentContextStage(project, b, wf, &rec)
	sessionID := rec.SessionID
	fresh := !hasSession
	if sessionID != "" {
		rotationReason := ""
		if !s.sessionOwnerMatches(rec) {
			rotationReason = "session_owner_changed"
			s.logf("worker: session owner changed key=%s session=%s old_worker=%s old_instance=%s new_worker=%s new_instance=%s; recreating session",
				b.Key(), sessionID, rec.SessionWorkerID, rec.SessionInstanceID, s.cfg.WorkerID, s.sessionOwnerInstance)
		} else if rec.SessionPolicy != policy {
			rotationReason = "session_policy_changed"
			s.logf("worker: session policy changed key=%s session=%s; recreating session", b.Key(), sessionID)
		} else if reason := s.contextRotationReason(rec, contextStage, s.now().UTC()); reason != "" {
			rotationReason = reason
			s.logf("worker: context rotation key=%s session=%s reason=%s; recreating session", b.Key(), sessionID, reason)
		}
		if rotationReason != "" {
			sessionID = ""
			rec.SessionID = ""
			rec.SessionPolicy = ""
			rec.ContextStartedAt = ""
			rec.ContextTurns = 0
			rec.ContextStage = ""
			rec.ContextRotatedAt = s.now().UTC().Format(time.RFC3339)
			rec.LastRotationReason = rotationReason
			fresh = true
		}
	}
	var msgID string
	var reply string
	var replyCommentID int64
	var turnUsage opencode.TurnUsage
	turnStart := s.now()
	for attempt := 0; ; attempt++ {
		if sessionID == "" {
			meta := map[string]any{
				"forgeagent": true, "provider": b.Provider, "project": b.Project,
				"repo": project.Repo, "domain": b.Domain, "number": b.Number,
				"key": b.Key(), "url": b.URL,
			}
			sid, err := s.oc.CreateSessionWithOptions(ctx, opencode.SessionOptions{
				Title:       title,
				Agent:       agent,
				Model:       modelRef,
				Directory:   wsDir,
				Metadata:    meta,
				Permissions: perms,
			})
			if err != nil {
				return fmt.Errorf("create opencode session: %w", err)
			}
			sessionID = sid
			fresh = true
			now := s.now().UTC().Format(time.RFC3339)
			rec.SessionID = sessionID
			rec.SessionPolicy = policy
			rec.SessionWorkerID = strings.TrimSpace(s.cfg.WorkerID)
			rec.SessionInstanceID = s.sessionOwnerInstance
			rec.Title = title
			rec.CreatedAt = now
			rec.UpdatedAt = now
			rec.ContextStartedAt = now
			rec.ContextTurns = 0
			rec.ContextStage = contextStage
			if err := s.store.PutResource(b.Key(), rec); err != nil {
				return fmt.Errorf("persist session mapping: %w", err)
			}
			s.logf("worker: opencode session created key=%s session=%s workspace=%s fresh=%t", b.Key(), sessionID, wsDir, fresh)
		}

		msgID = opencode.MessageIDForSession(b.Key(), b.Delivery, sessionID)
		var mcpTools []string
		mcpServer := ""
		if mcpEnabled {
			mcpServer = mcpCfg.ServerName
			mcpTools = append([]string(nil), mcpCfg.AllowedTools...)
		}
		prompt := buildPrompt(promptInput{
			Project: project, Event: b, Issue: res.issue, PR: res.pr, Comments: res.comments,
			Decision: decision, Diff: res.diff, Fresh: fresh, BotUsername: project.BotUsername,
			WorkspaceDir: wsDir, Publish: pubCtx != nil,
			Rec: rec, ContextStage: contextStage,
			MCPEnabled: mcpEnabled, MCPServerName: mcpServer, MCPAllowedTools: mcpTools,
			Onboarding: onboardingTurn,
		})
		text, usage, err := s.promptOpenCode(ctx, sessionID, msgID, prompt)
		if err == nil {
			reply = text
			turnUsage = usage
			break
		}
		if attempt == 0 && opencode.IsNotFound(err) {
			s.logf("worker: opencode session %s not found; recreating for key=%s delivery=%s", sessionID, b.Key(), b.Delivery)
			sessionID = ""
			rec.SessionID = ""
			rec.ContextStartedAt = ""
			rec.ContextTurns = 0
			rec.ContextStage = ""
			rec.ContextRotatedAt = s.now().UTC().Format(time.RFC3339)
			rec.LastRotationReason = "session_not_found"
			continue
		}
		return fmt.Errorf("opencode turn (key=%s session=%s msg=%s): %w", b.Key(), sessionID, msgID, err)
	}

	reply = strings.TrimSpace(reply)
	if reply == "" {
		return errors.New("opencode returned an empty reply")
	}
	if designAgentTurn {
		action, content, correctionUsage, err := s.resolveDesignAgentOutput(ctx, sessionID, msgID, reply)
		if err != nil {
			return err
		}
		turnUsage.InputTokens += correctionUsage.InputTokens
		turnUsage.OutputTokens += correctionUsage.OutputTokens
		reply = strings.TrimSpace(content)
		if reply == "" {
			return errors.New("design agent action content is empty")
		}
		if action == designAgentActionModify {
			wf.Action = "design_modify"
			wf.Round = rec.DesignRound + 1
			if wf.Round <= 0 {
				wf.Round = 1
			}
			wf.Placeholder = false
			wf.EditPlaceholder = true
			wf.PreLabelsAdd = nil
			wf.PreLabelsRemove = nil
			wf.PostLabelsAdd = nil
			wf.PostLabelsRemove = nil
			if rec.ReplyPlaceholderID > 0 {
				// Reuse the generic processing placeholder as this round's design
				// comment so it is edited in place instead of left pending.
				rec.DesignPlaceholderID = rec.ReplyPlaceholderID
				rec.ReplyPlaceholderID = 0
			}
			workflowDesign = true
		} else {
			wf.Action = "design_reply_only"
			wf.EditPlaceholder = false
			workflowDesign = false
		}
	}
	if r := []rune(reply); len(r) > maxReplyRunes {
		reply = string(r[:maxReplyRunes]) + "\n… (truncated)"
	}
	durationMS := s.now().Sub(turnStart).Milliseconds()
	if durationMS < 0 {
		durationMS = 0
	}
	s.reportUsage(b, sessionID, modelRaw, durationMS, turnUsage)
	if pubCtx != nil && (!workflowTurn || wf.Action == "pr_repair" || wf.Action == "pr_post_merge_cleanup" || wf.Action == "issue_implement" || wf.Action == "issue_onboarding") {
		pub, err := s.publishChanges(ctx, gc, project, b, res, pubCtx, reply)
		if err != nil {
			return fmt.Errorf("publish workspace changes: %w", err)
		}
		if workflowTurn && wf.Action == "issue_implement" {
			if pub.PullRequestURL != "" {
				rec.ImplementationState = "pr_created"
				rec.ImplementationPRNumber = pub.PullRequestNumber
				rec.ImplementationPRURL = pub.PullRequestURL
			} else {
				rec.ImplementationState = "done"
			}
		}
		if pub.PullRequestURL != "" && (pub.Committed || pub.Pushed || pub.PullRequestCreated) {
			s.logf("worker: published key=%s branch=%s pr=%s committed=%t pushed=%t created=%t",
				b.Key(), pub.Branch, pub.PullRequestURL, pub.Committed, pub.Pushed, pub.PullRequestCreated)
			reply += publishReplySuffix(pub)
			rec.Branch = pub.Branch
			rec.PullRequestURL = pub.PullRequestURL
			if workflowEnabled(project) && project.Workflow.PR != nil && pub.PullRequestNumber > 0 {
				s.registerPublishedPR(b.Project, pub, wf != nil && wf.Action == "pr_post_merge_cleanup")
			}
		}
	}
	replayOf := replayOfForEvent(b)
	if workflowDesign {
		commentID := rec.DesignPlaceholderID
		if commentID == 0 && b.Replay && hasReplayTarget {
			commentID = replayTarget.ID
		}
		existingID, existingBody := commentWithDelivery(res.comments, b.Delivery)
		if existingID > 0 {
			// A retry after the comment was already updated but before state was
			// persisted must reuse the existing comment instead of posting a new
			// duplicate design round.
			commentID = existingID
			if strings.TrimSpace(reply) == "" {
				reply = stripHiddenMarkers(existingBody)
			}
		}
		issueURL := giteaResourceURL(project, b)
		sectionURL := ""
		if commentID > 0 {
			sectionURL = summaryCommentURL(issueURL, fmt.Sprintf("%d", commentID))
		}
		reply = linkifySummarySection(reply, "## 本版修订摘要", issueURL, sectionURL, false)
		body := buildReplyBodyWithReplay(reply, s.cfg.WorkerID, s.agentRole(), b.Delivery, msgID, replayOf)
		if existingID > 0 {
			s.logf("worker: workflow design comment already updated key=%s delivery=%s comment=%d; skipping duplicate",
				b.Key(), b.Delivery, commentID)
		} else if commentID > 0 {
			if _, err := gc.EditComment(ctx, commentID, body); err == nil {
				s.logf("worker: workflow design comment updated key=%s delivery=%s comment=%d round=%d bytes=%d replay_of=%s",
					b.Key(), b.Delivery, commentID, wf.Round, len(body), replayOf)
			} else if gitea.IsNotFound(err) {
				s.logf("worker: workflow design comment=%d missing; creating new comment", commentID)
				created, cerr := gc.CreateComment(ctx, b.Number, body)
				if cerr != nil {
					return fmt.Errorf("recreate workflow design comment: %w", cerr)
				}
				commentID = created.ID
			} else {
				return fmt.Errorf("edit workflow design comment: %w", err)
			}
		} else {
			created, err := gc.CreateComment(ctx, b.Number, body)
			if err != nil {
				return fmt.Errorf("post workflow design comment: %w", err)
			}
			commentID = created.ID
			s.logf("worker: workflow design comment posted key=%s delivery=%s comment=%d round=%d bytes=%d",
				b.Key(), b.Delivery, commentID, wf.Round, len(body))
		}
		if err := s.applyWorkflowLabels(ctx, gc, b, wf.PostLabelsAdd, wf.PostLabelsRemove); err != nil {
			return fmt.Errorf("apply workflow post labels: %w", err)
		}
		if rec.DesignRound > 0 && rec.DesignCommentID > 0 {
			rec.DesignHistory = appendDesignHistory(rec.DesignHistory, rec.DesignRound, rec.DesignCommentID)
		}
		rec.DesignRound = wf.Round
		rec.DesignCommentID = commentID
		rec.DesignHistory = appendDesignHistory(rec.DesignHistory, rec.DesignRound, rec.DesignCommentID)
		rec.DesignPlaceholderID = 0
		rec.DesignPhase = "review"
		replyCommentID = commentID
		workflowSucceeded = true
		if err := s.store.AddReply(state.ReplyRecord{
			Time:      s.now().UTC().Format(time.RFC3339),
			WorkerID:  s.cfg.WorkerID,
			Project:   b.Project,
			Key:       b.Key(),
			Domain:    b.Domain,
			Number:    b.Number,
			Delivery:  b.Delivery,
			SessionID: sessionID,
			CommentID: commentID,
			ReplayOf:  replayOf,
			Bytes:     len(body),
			Excerpt:   excerpt(reply, 240),
		}); err != nil {
			s.logf("worker: record reply audit failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
		s.syncIssueDesignSummary(ctx, gc, project, b, &rec)
	} else if hasCommentWithDelivery(res.comments, b.Delivery) {
		s.logf("worker: reply already posted key=%s delivery=%s; skipping duplicate", b.Key(), b.Delivery)
		rec.ReplyPlaceholderID = 0
		if id, body := commentWithDelivery(res.comments, b.Delivery); id > 0 {
			replyCommentID = id
			if strings.TrimSpace(reply) == "" {
				reply = stripHiddenMarkers(body)
			}
		}
	} else {
		replyTargetID := rec.ReplyPlaceholderID
		if replyTargetID == 0 && b.Replay && hasReplayTarget {
			replyTargetID = replayTarget.ID
		}
		prURL := giteaResourceURL(project, b)
		sectionURL := ""
		if replyTargetID > 0 {
			sectionURL = summaryCommentURL(prURL, fmt.Sprintf("%d", replyTargetID))
		}
		if workflowTurn && wf != nil && wf.Action == "pr_repair" {
			reply = linkifySummarySection(reply, "## 本轮评审处理摘要", prURL, sectionURL, true)
		}
		body := buildReplyBodyWithReplay(reply, s.cfg.WorkerID, s.agentRole(), b.Delivery, msgID, replayOf)
		commentID := int64(0)
		if rec.ReplyPlaceholderID > 0 {
			if _, err := gc.EditComment(ctx, rec.ReplyPlaceholderID, body); err == nil {
				commentID = rec.ReplyPlaceholderID
				s.logf("worker: processing placeholder updated with reply key=%s delivery=%s comment=%d session=%s bytes=%d",
					b.Key(), b.Delivery, commentID, sessionID, len(body))
			} else if gitea.IsNotFound(err) {
				s.logf("worker: processing placeholder comment=%d missing; creating a new reply", b.Key(), rec.ReplyPlaceholderID)
			} else {
				return fmt.Errorf("edit processing placeholder comment %d: %w", rec.ReplyPlaceholderID, err)
			}
		}
		if commentID == 0 && b.Replay && hasReplayTarget {
			if _, err := gc.EditComment(ctx, replayTarget.ID, body); err == nil {
				commentID = replayTarget.ID
				s.logf("worker: reply updated in place key=%s delivery=%s comment=%d session=%s bytes=%d replay_of=%s",
					b.Key(), b.Delivery, commentID, sessionID, len(body), replayOf)
			} else if gitea.IsNotFound(err) {
				s.logf("worker: replay target comment=%d missing; creating a new reply", b.Key(), replayTarget.ID)
			} else {
				return fmt.Errorf("edit gitea comment %d: %w", replayTarget.ID, err)
			}
		}
		if commentID == 0 {
			created, err := gc.CreateComment(ctx, b.Number, body)
			if err != nil {
				return fmt.Errorf("post gitea comment: %w", err)
			}
			commentID = created.ID
			s.logf("worker: reply posted key=%s delivery=%s session=%s bytes=%d", b.Key(), b.Delivery, sessionID, len(body))
		}
		rec.ReplyPlaceholderID = 0
		replyCommentID = commentID
		if err := s.store.AddReply(state.ReplyRecord{
			Time:      s.now().UTC().Format(time.RFC3339),
			WorkerID:  s.cfg.WorkerID,
			Project:   b.Project,
			Key:       b.Key(),
			Domain:    b.Domain,
			Number:    b.Number,
			Delivery:  b.Delivery,
			SessionID: sessionID,
			CommentID: commentID,
			ReplayOf:  replayOf,
			Bytes:     len(body),
			Excerpt:   excerpt(reply, 240),
		}); err != nil {
			s.logf("worker: record reply audit failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
	}
	if workflowTurn && wf != nil && wf.Action == "pr_repair" && b.Domain == event.DomainPR && replyCommentID > 0 {
		s.syncPRReviewSummary(ctx, gc, project, b, &rec, replyCommentID)
	}

	now := s.now().UTC().Format(time.RFC3339)
	rec.SessionID = sessionID
	rec.SessionPolicy = policy
	rec.SessionWorkerID = strings.TrimSpace(s.cfg.WorkerID)
	rec.SessionInstanceID = s.sessionOwnerInstance
	if rec.Title == "" {
		rec.Title = title
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	if rec.ContextStartedAt == "" {
		rec.ContextStartedAt = now
	}
	rec.ContextTurns++
	contextStageAfter := currentContextStage(project, b, wf, &rec)
	rec.ContextStage = contextStageAfter
	rec.Deliveries++
	if decision.MaxCommentID > rec.LastCommentID {
		rec.LastCommentID = decision.MaxCommentID
	}
	if workflowTurn {
		if wf.LastReviewID > rec.LastReviewID {
			rec.LastReviewID = wf.LastReviewID
		}
		if wf.LastReviewCommentID > rec.LastReviewCommentID {
			rec.LastReviewCommentID = wf.LastReviewCommentID
		}
		if wf.ClearDeferredFeedback {
			rec.DeferredFeedback = nil
		}
		if wf.Action == "pr_post_merge_cleanup" {
			rec.PostMergePending = false
			rec.PostMergeDone = true
		}
	}
	updateCheckpoint(&rec, resourceDisplayTitle(res), contextStageAfter, replyCommentID, reply, b.Delivery, "turn", now)
	if err := s.store.PutResource(b.Key(), rec); err != nil {
		return fmt.Errorf("persist resource state: %w", err)
	}
	if err := s.finishWithState(b, recID, "", &rec, res); err != nil {
		return err
	}
	s.logf("worker: processed key=%s session=%s delivery=%s deliveries=%d last_comment_id=%d",
		b.Key(), sessionID, b.Delivery, rec.Deliveries, rec.LastCommentID)
	return nil
}

func excerpt(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if limit > 0 && len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}

// sessionPermissions returns the effective OpenCode tool rules for a session.
func (s *Supervisor) sessionPermissions(project *ProjectConfig, wsDir string) []opencode.PermissionRule {
	profile, explicit := effectiveToolPolicy(project.ToolProfile, project.Permissions, s.cfg.OpenCode.ToolProfile, s.cfg.OpenCode.Permissions)
	return buildSessionPermissionsWithMCP(profile, explicit, wsDir, s.currentMCPConfig())
}

// currentContextStage maps the current workflow phase into a coarse stage
// label. Workflow stage changes are deterministic session-rotation triggers.
func currentContextStage(project *ProjectConfig, b event.Event, wf *workflowDecision, rec *state.ResourceState) string {
	if project == nil || !workflowEnabled(project) {
		return ""
	}
	if b.Domain == event.DomainPR {
		if wf != nil && wf.Action == "pr_post_merge_cleanup" {
			return "pr:cleanup"
		}
		return "pr:review"
	}
	if wf != nil && wf.Action == "issue_implement" {
		return "issue:implement"
	}
	if rec != nil {
		switch strings.TrimSpace(rec.DesignPhase) {
		case "approved":
			return "design:approved"
		case "review":
			return "design:review"
		}
	}
	if wf != nil && wf.Action == "design_start" {
		return "design:start"
	}
	return "design"
}

// contextRotationReason evaluates deterministic context-v1 rotation triggers
// (turn count, session age, workflow stage transition) using only persisted
// state and the current stage; no model call is involved.
func (s *Supervisor) contextRotationReason(rec state.ResourceState, currentStage string, now time.Time) string {
	if maxTurns := s.cfg.ContextTurnLimit(); maxTurns > 0 && rec.ContextTurns >= maxTurns {
		return "context_max_turns"
	}
	if maxAge := s.cfg.ContextAgeLimit(); maxAge > 0 && strings.TrimSpace(rec.ContextStartedAt) != "" {
		if started, err := time.Parse(time.RFC3339, rec.ContextStartedAt); err == nil && !started.IsZero() && now.Sub(started) >= maxAge {
			return "context_max_age"
		}
	}
	if currentStage != "" && strings.TrimSpace(rec.ContextStage) != "" && currentStage != rec.ContextStage {
		return "workflow_stage_changed"
	}
	return ""
}

// sessionOwnerMatches reports whether the recorded session belongs to this
// worker's local OpenCode server identity. Legacy records without owner
// metadata are allowed to reuse and backfill ownership after success; records
// with an owner from another worker/instance are recreated instead of silently
// pointing at a session that does not exist on this machine.
func (s *Supervisor) sessionOwnerMatches(rec state.ResourceState) bool {
	if strings.TrimSpace(rec.SessionWorkerID) == "" && strings.TrimSpace(rec.SessionInstanceID) == "" {
		return true
	}
	currentWorker := strings.TrimSpace(s.cfg.WorkerID)
	if strings.TrimSpace(rec.SessionWorkerID) != "" && strings.TrimSpace(rec.SessionWorkerID) != currentWorker {
		return false
	}
	if strings.TrimSpace(rec.SessionInstanceID) != "" && strings.TrimSpace(rec.SessionInstanceID) != s.sessionOwnerInstance {
		return false
	}
	return true
}

// sessionPolicyFingerprint hashes the session-affecting policy so a change to
// the workspace directory, agent or tool permissions recreates existing
// sessions instead of silently keeping the old location/rules.
func sessionPolicyFingerprint(agent, model, wsDir string, perms []opencode.PermissionRule, mcpKey string) string {
	payload, _ := json.Marshal(struct {
		Agent       string                    `json:"agent"`
		Model       string                    `json:"model"`
		Directory   string                    `json:"directory"`
		Permissions []opencode.PermissionRule `json:"permissions"`
		MCP         string                    `json:"mcp,omitempty"`
	}{Agent: agent, Model: model, Directory: wsDir, Permissions: perms, MCP: mcpKey})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:16])
}

const maxReplyCorrectionAttempts = 2

func (s *Supervisor) promptOpenCode(ctx context.Context, sessionID, msgID, prompt string) (string, opencode.TurnUsage, error) {
	waitCtx, cancel := context.WithTimeout(ctx, s.cfg.WaitTimeout())
	defer cancel()
	var total opencode.TurnUsage
	addUsage := func(u opencode.TurnUsage) {
		total.InputTokens += u.InputTokens
		total.OutputTokens += u.OutputTokens
	}
	if err := s.oc.SendPrompt(waitCtx, sessionID, msgID, prompt); err != nil {
		if !opencode.IsConflict(err) {
			return "", total, fmt.Errorf("send prompt: %w", err)
		}
		// The same stable message id already has a durable record in this
		// session (e.g. retry after a wait timeout); wait for that turn instead
		// of failing the delivery.
		s.logf("worker: opencode prompt already durable session=%s msg=%s; waiting for existing turn", sessionID, msgID)
	}
	if err := s.oc.Wait(waitCtx, sessionID); err != nil {
		return "", total, fmt.Errorf("wait for assistant: %w", err)
	}
	reply, usage, err := s.oc.LatestAssistantTurn(waitCtx, sessionID)
	if err != nil {
		return "", total, fmt.Errorf("read assistant reply: %w", err)
	}
	addUsage(usage)
	for attempt := 1; attempt <= maxReplyCorrectionAttempts && opencode.LooksLikeToolCallLeak(reply); attempt++ {
		s.logf("worker: opencode reply contained raw tool-call markup session=%s msg=%s attempt=%d; requesting plain-text reply",
			sessionID, msgID, attempt)
		fixID := fmt.Sprintf("%s-fix%d", msgID, attempt)
		if err := s.oc.SendPrompt(waitCtx, sessionID, fixID, toolCallCorrectionPrompt); err != nil {
			return "", total, fmt.Errorf("send tool-call correction prompt: %w", err)
		}
		if err := s.oc.Wait(waitCtx, sessionID); err != nil {
			return "", total, fmt.Errorf("wait for corrected assistant reply: %w", err)
		}
		reply, usage, err = s.oc.LatestAssistantTurn(waitCtx, sessionID)
		if err != nil {
			return "", total, fmt.Errorf("read corrected assistant reply: %w", err)
		}
		addUsage(usage)
	}
	if opencode.LooksLikeToolCallLeak(reply) {
		return "", total, errors.New("opencode returned raw tool-call markup instead of a plain-text reply")
	}
	return reply, total, nil
}

const toolCallCorrectionPrompt = "Your previous response contained raw tool-call markup (such as DSML tokens or <invoke>/<function_calls> blocks) that cannot be executed or posted as a Gitea comment. " +
	"Do not call tools, run shell commands, access the filesystem, or emit tool-call markup. " +
	"Reply now with ONLY the final Gitea comment body in plain natural language, based solely on the issue/PR description and comments already provided. " +
	"If you need repository files or details that were not provided, briefly say what you need in the comment instead of trying to access them."

func sessionTitle(project *ProjectConfig, b event.Event, res *resourceData) string {
	title := ""
	if res.issue != nil {
		title = strings.TrimSpace(res.issue.Title)
	}
	if r := []rune(title); len(r) > maxTitleRunes {
		title = string(r[:maxTitleRunes]) + "…"
	}
	name := fmt.Sprintf("event: %s %s #%d", project.Repo, domainWord(b.Domain), b.Number)
	if title != "" {
		name += ": " + title
	}
	if r := []rune(name); len(r) > maxSessionName {
		name = string(r[:maxSessionName]) + "…"
	}
	return name
}

// reconcileLoop periodically scans resources known to this worker and detects
// comments that arrived while no event was delivered (for example during a
// NATS outage). It is a low-frequency safety net; Gitea stays authoritative.
func (s *Supervisor) reconcileLoop(ctx context.Context) {
	interval := s.cfg.ReconcilePeriod()
	if s.cfg.ReconcileOnStart {
		s.reconcileOnce(ctx)
	}
	if interval <= 0 {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.reconcileOnce(ctx)
		}
	}
}

func (s *Supervisor) reconcileOnce(ctx context.Context) {
	if !s.reconcileMu.TryLock() {
		return
	}
	defer s.reconcileMu.Unlock()
	now := s.now().UTC()
	resources, err := s.store.Resources()
	if err != nil {
		s.logf("worker: reconcile: list resources failed: %v", err)
		return
	}
	checked, submitted := 0, 0
	lookback := s.cfg.ReconcileWindow()
	pendingByKey, _ := s.store.PendingByKey()
	for key, rec := range resources {
		if ctx.Err() != nil {
			return
		}
		parts := strings.Split(key, "/")
		if len(parts) != 4 || parts[0] != event.ProviderGitea {
			continue
		}
		project, gc := s.project(parts[1])
		if project == nil || gc == nil {
			continue
		}
		if !s.projectOwned(project.ID) {
			continue
		}
		if strings.TrimSpace(rec.SessionID) == "" && !workflowEnabled(project) {
			continue
		}
		if len(pendingByKey[key]) > 0 {
			s.logf("worker: reconcile: skip key=%s: %d pending event(s) already queued", key, len(pendingByKey[key]))
			continue
		}
		domain := parts[2]
		if domain != event.DomainIssue && domain != event.DomainPR {
			continue
		}
		number, err := strconv.Atoi(parts[3])
		if err != nil || number <= 0 {
			continue
		}
		issue, err := gc.GetIssue(ctx, number)
		if err != nil {
			if gitea.IsNotFound(err) {
				continue
			}
			s.logf("worker: reconcile: get issue key=%s failed: %v", key, err)
			continue
		}
		checked++
		if rec.MergePending == nil && lookback > 0 && !issue.UpdatedAt.IsZero() && now.Sub(issue.UpdatedAt) > lookback {
			continue
		}
		comments, err := gc.ListComments(ctx, number)
		if err != nil {
			s.logf("worker: reconcile: list comments key=%s failed: %v", key, err)
			continue
		}
		// Re-read shared resource state before deciding: another worker may
		// have completed a turn and advanced LastCommentID while Gitea was
		// being queried.
		if latest, has, err := s.store.Resource(key); err == nil && has {
			rec = latest
		}
		newHuman := false
		for _, c := range comments {
			if c.ID > rec.LastCommentID && !isBotComment(c, project.BotUsername) {
				newHuman = true
				break
			}
		}
		workflowPR := workflowEnabled(project) && domain == event.DomainPR && project.Workflow.PR != nil
		if workflowPR {
			if strings.EqualFold(strings.TrimSpace(issue.State), "closed") && !rec.PostMergePending {
				continue
			}
		} else if !newHuman {
			continue
		}
		// A normal event may have started processing while we fetched Gitea;
		// skip so two workers cannot run the same resource concurrently.
		if pending, err := s.store.PendingByKey(); err == nil && len(pending[key]) > 0 {
			s.logf("worker: reconcile: skip key=%s: pending event appeared while checking", key)
			continue
		}
		delivery := fmt.Sprintf("reconcile-%d-%s%d", now.UnixNano(), domain, number)
		b := event.Event{
			Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
			Project: project.ID, Repo: project.Repo, Domain: domain, Number: number,
			Kind: "reconcile", Action: "swept", Actor: "reconcile",
			URL: issue.HTMLURL, TS: now.Format(time.RFC3339),
		}
		if err := b.Validate(); err != nil {
			s.logf("worker: reconcile: invalid synthetic event key=%s: %v", key, err)
			continue
		}
		if workflowEnabled(project) {
			// Workflow resources are re-evaluated by the workflow state machine
			// (missed comments, approve/merge confirmations and CI completion).
			s.logf("worker: reconcile: submitting workflow check key=%s delivery=%s", key, delivery)
			s.sched.Submit(b)
			submitted++
			continue
		}
		decision := evaluateTriggers(project, b, issue, nil, comments, rec.LastCommentID, rec.SessionID != "")
		if !decision.Triggered {
			continue
		}
		s.logf("worker: reconcile: submitting missed trigger key=%s reasons=%v delivery=%s", key, decision.Reasons, delivery)
		s.sched.Submit(b)
		submitted++
	}
	s.statsMu.Lock()
	s.reconcile = reconcileState{lastAt: now.Format(time.RFC3339), checked: checked, submitted: submitted}
	s.statsMu.Unlock()
	if checked > 0 || submitted > 0 {
		s.logf("worker: reconcile done checked=%d submitted=%d", checked, submitted)
	}
}
