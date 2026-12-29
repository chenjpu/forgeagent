package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

// Backend is the JetStream KV surface used by the control plane. The
// production implementation is *state.KVStore; tests use an in-memory fake.
type Backend interface {
	LoadPlatformConfig() (settings.Document, bool, error)
	SavePlatformConfig(settings.Document) (settings.Document, error)
	AddEvent(state.HookEvent) error
	ListEvents(limit int) ([]state.HookEvent, error)
	ListWorkers(now time.Time) ([]state.WorkerStatus, error)
	DeleteWorker(workerID string) error
	ListReplies(limit int) ([]state.ReplyRecord, error)
	Resources() (map[string]state.ResourceState, error)
	PendingByKey() (map[string][]state.PendingEvent, error)
	ResetSession(key string) error
	DeleteProjectState(project string) (int, error)
	ListUsers() ([]state.UserAccount, error)
	GetUser(username string) (state.UserAccount, bool, error)
	PutUser(user state.UserAccount) error
	DeleteUser(username string) error
	PutSession(tokenHash string, rec state.SessionRecord) error
	GetSession(tokenHash string) (state.SessionRecord, bool, error)
	DeleteSession(tokenHash string) error
	DeleteUserSessions(username string) error
	ListAgents() ([]state.AgentRecord, error)
	GetAgent(workerID string) (state.AgentRecord, bool, error)
	PutAgent(rec state.AgentRecord) error
	DeleteAgent(workerID string) error
	GetAgentByTokenHash(tokenHash string) (state.AgentRecord, bool, error)
}

// Publisher publishes a event to the JetStream event stream (used for replay).
type Publisher interface {
	Publish(ctx context.Context, subject string, data []byte) error
}

// WorkerSnapshotBackend persists a bounded worker heartbeat snapshot. Bootstrap
// uses it to surface workers rejected for an unsupported version in the
// console even though they never connect.
type WorkerSnapshotBackend interface {
	UpsertWorker(hb state.WorkerHeartbeat, remote string, ttl time.Duration, now time.Time) error
}

// ProcessedWorkerBackend resolves the worker attribution stored with a
// processed delivery marker.
type ProcessedWorkerBackend interface {
	GetProcessedDelivery(delivery string) (state.ProcessedDelivery, bool, error)
}

// ReplyLookupBackend resolves the reply record produced by an original
// delivery so manual replay events can edit the same bot comment in place.
type ReplyLookupBackend interface {
	FindReplyByDelivery(delivery string) (state.ReplyRecord, bool, error)
}

// ProjectLeaseLister is the optional project-level active-worker ownership
// surface (sticky Phase 0) exposed by KV-backed control planes.
type ProjectLeaseLister interface {
	ListProjectLeases() ([]state.ProjectLeaseRecord, error)
}

// ProjectLeaseAdminBackend supports manual failback by force-releasing a
// project lease; the next eligible worker (normally the configured primary)
// reclaims it through the normal lease loop.
type ProjectLeaseAdminBackend interface {
	ForceReleaseProjectLease(projectID string) error
}

// DLQBackend is the optional dead-letter surface of a backend. Backends that
// do not implement it still serve the rest of the control API; DLQ list
// responses then report an empty, unsupported view.
type DLQBackend interface {
	ListDLQ(limit int) ([]state.DLQRecord, error)
	GetDLQ(id string) (state.DLQRecord, bool, error)
	DeleteDLQ(id string) error
}

// SessionLister exposes existing KV sessions for one-time migration into the
// relational backend. KVStore implements it; minimal fakes may omit it.
type SessionLister interface {
	ListSessions() (map[string]state.SessionRecord, error)
}

// UsageBackend is the optional per-turn usage sink. The relational backend
// persists rows; KV-only deployments accept worker reports as a no-op.
type UsageBackend interface {
	RecordUsage(entry UsageEntry) error
}

// UsageEntry is one completed model turn reported by a registered worker.
type UsageEntry struct {
	Project      string
	WorkerID     string
	Delivery     string
	SessionID    string
	Model        string
	InputTokens  int64
	OutputTokens int64
	DurationMS   int64
}

// UsageQueryBackend is the optional usage read surface. The relational backend
// answers from usage_records; NATS-only deployments omit it and the console
// reports available=false.
type UsageQueryBackend interface {
	QueryUsage(filter UsageQuery, limit int) ([]UsageRow, UsageSummary, error)
}

// UsageQuery narrows usage rows by project and/or worker.
type UsageQuery struct {
	Project  string
	WorkerID string
}

// UsageRow is one usage record returned to the console.
type UsageRow struct {
	Time         string
	Project      string
	WorkerID     string
	Delivery     string
	SessionID    string
	Model        string
	InputTokens  int64
	OutputTokens int64
	DurationMS   int64
}

// UsageSummary aggregates every usage row matching a filter.
type UsageSummary struct {
	Records      int64
	InputTokens  int64
	OutputTokens int64
	DurationMS   int64
}

// AuditBackend is the optional control-plane audit sink. The relational
// backend persists audit rows; KV-only deployments skip audit recording while
// keeping the rest of the control API unchanged.
type AuditBackend interface {
	AddAudit(actor, action, resource, detail string) error
}

// AuditQueryBackend is the optional audit read surface. The relational backend
// answers from audit_records; NATS-only deployments omit it and the console
// reports available=false.
type AuditQueryBackend interface {
	QueryAudit(filter AuditQuery, limit int) ([]AuditRow, error)
}

// AuditQuery narrows audit rows by actor and/or action.
type AuditQuery struct {
	Actor  string
	Action string
}

// AuditRow is one audit record returned to the console.
type AuditRow struct {
	Time     string
	Actor    string
	Action   string
	Resource string
	Detail   string
}

// ConfigRevisionBackend is the optional platform configuration history read
// surface. The relational backend answers from platform_revisions and strips
// secret values; NATS-only deployments omit it and the console reports
// available=false.
type ConfigRevisionBackend interface {
	QueryConfigRevisions(limit int) ([]ConfigRevisionRow, error)
}

// ConfigRevisionRow is one sanitized platform configuration snapshot summary.
type ConfigRevisionRow struct {
	Revision  int64
	UpdatedAt string
	Projects  []ConfigRevisionProject
	Workers   []ConfigRevisionWorker
}

// ConfigRevisionProject summarizes one project without credential values.
type ConfigRevisionProject struct {
	ID               string
	Name             string
	Repo             string
	BotUsername      string
	Agent            string
	Model            string
	Paused           bool
	TokenSet         bool
	BotTokenSet      bool
	WebhookSecretSet bool
}

// ConfigRevisionWorker summarizes one virtual employee inside a snapshot.
type ConfigRevisionWorker struct {
	WorkerID string
	Model    string
	Role     string
	Projects []string
}

// ProjectGuardBackend is the optional shared project guardrail surface served
// over WorkerService RPCs. DBBackend implements it on top of relational
// transactions; NATS-only deployments leave it nil so workers keep the
// JetStream KV guardrails bucket.
type ProjectGuardBackend interface {
	state.ProjectGuardStore
	// ProjectGuardsInDatabase reports that shared guardrails must be enforced
	// through this backend instead of the worker-local/KV fallback.
	ProjectGuardsInDatabase() bool
}

// PlatformProjectionBackend writes an exact DB-authored platform revision to
// the runtime projection (NATS KV) without allocating a new revision.
type PlatformProjectionBackend interface {
	ProjectPlatformConfig(settings.Document) error
}

// SeedIfEmpty loads a JSON platform document from path and writes it to KV
// when no platform document exists yet. It returns true when it seeded KV.
func SeedIfEmpty(backend Backend, path string) (bool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return false, nil
	}
	if _, found, err := backend.LoadPlatformConfig(); err != nil {
		return false, err
	} else if found {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read seed file %s: %w", path, err)
	}
	var doc settings.Document
	if err := json.Unmarshal(data, &doc); err != nil {
		return false, fmt.Errorf("parse seed file %s: %w", path, err)
	}
	if len(doc.Projects) == 0 {
		return false, nil
	}
	seen := map[string]bool{}
	for i := range doc.Projects {
		p := &doc.Projects[i]
		p.ID = strings.TrimSpace(p.ID)
		if seen[p.ID] {
			return false, fmt.Errorf("seed file has duplicate project id %q", p.ID)
		}
		seen[p.ID] = true
		if token := defaultGiteaTokenFromEnv(); token != "" {
			p.Token = token
		}
		if err := validateProject(p); err != nil {
			return false, err
		}
	}
	if _, err := backend.SavePlatformConfig(doc); err != nil {
		return false, err
	}
	return true, nil
}

func validateProject(p *settings.Project) error {
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	provider, err := settings.NormalizeProvider(p.Provider)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Provider = provider
	p.GiteaURL = strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
	p.Repo = strings.TrimSpace(p.Repo)
	p.BotUsername = strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
	p.Agent = strings.TrimSpace(p.Agent)
	p.Token = strings.TrimSpace(p.Token)
	p.BotToken = strings.TrimSpace(p.BotToken)
	p.WebhookSecret = strings.TrimSpace(p.WebhookSecret)
	p.Workdir = strings.TrimSpace(p.Workdir)
	if err := settings.ValidateWorkdir(p.Workdir); err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	model, err := settings.NormalizeModel(p.Model)
	if err != nil {
		return fmt.Errorf("project %q: model: %w", p.ID, err)
	}
	p.Model = model
	profile, rules, err := settings.NormalizeToolPolicy(p.ToolProfile, p.Permissions)
	if err != nil {
		return fmt.Errorf("project %q: tool policy: %w", p.ID, err)
	}
	p.ToolProfile, p.Permissions = profile, rules
	guardrails, err := settings.NormalizeGuardrails(p.Guardrails)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Guardrails = guardrails
	publish, err := settings.NormalizePublishConfig(p.Publish)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Publish = publish
	workflow, err := settings.NormalizeWorkflowConfig(p.Workflow)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Workflow = workflow
	if workflow != nil && workflow.Implementation != nil && workflow.Implementation.Enabled && !publish.Enabled {
		return fmt.Errorf("project %q: workflow.implementation.enabled requires publish.enabled", p.ID)
	}
	primaryWorker, standbyWorkers, err := settings.NormalizeProjectRouting(p.PrimaryWorker, p.StandbyWorkers)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.PrimaryWorker, p.StandbyWorkers = primaryWorker, standbyWorkers
	if publish.Enabled && (profile == settings.ToolProfileReadOnly || profile == settings.ToolProfileDenyAll) {
		return fmt.Errorf("project %q: publish.enabled requires tool_profile read_write or custom (or an inheritable worker policy with edit permission)", p.ID)
	}
	if !event.ValidProject(p.ID) {
		return fmt.Errorf("invalid project id %q (lowercase letters, digits, _ and -)", p.ID)
	}
	if _, _, err := event.OwnerRepo(p.Repo); err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	if p.GiteaURL == "" {
		return fmt.Errorf("project %q: gitea_url is required", p.ID)
	}
	if err := validateHTTPURL(p.GiteaURL); err != nil {
		return fmt.Errorf("project %q has invalid gitea_url", p.ID)
	}
	if p.Token == "" {
		return fmt.Errorf("project %q: token is required (or set %s in control .env)", p.ID, defaultGiteaTokenEnv)
	}
	if p.WebhookSecret == "" {
		return fmt.Errorf("project %q: webhook_secret is required", p.ID)
	}
	settings.NormalizeTriggers(&p.Triggers)
	return nil
}

func validateHTTPURL(raw string) error {
	u, err := url.ParseRequestURI(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("must be an http(s) URL")
	}
	return nil
}
