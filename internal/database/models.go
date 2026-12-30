// Package database provides the relational control-plane store used for cold
// and warm configuration data (users, agents, platform config history, audit
// and usage records). Hot event streams and coordination state stay in NATS
// JetStream KV.
package database

import (
	"time"

	"github.com/skudra-go/ant"
)

// UserRecord is the relational user account model. Username is unique.
type UserRecord struct {
	ant.Base
	Username     string `ant:"unique"`
	DisplayName  string
	PasswordHash string
	Role         string
	Disabled     bool
	CreatedBy    string
}

// AgentRecord is the relational registered virtual employee model.
type AgentRecord struct {
	ant.Base
	WorkerID  string `ant:"unique"`
	Name      string
	TokenHash string `ant:"unique"`
	Disabled  bool
	RotatedAt *time.Time
	CreatedBy string
}

// Session stores one console login session keyed by hashed token.
type Session struct {
	ant.Base
	TokenHash string `ant:"unique"`
	Username  string
	ExpiresAt time.Time
}

// PlatformRevision stores one immutable platform configuration snapshot.
type PlatformRevision struct {
	ant.Base
	Revision int64 `ant:"unique"`
	Document string
}

// ProjectConfig is the normalized, queryable projection of one project in the
// platform document. Secret values stay in PlatformRevision only; these flags
// report whether credentials are configured.
type ProjectConfig struct {
	ant.Base
	ProjectID        string `ant:"unique"`
	Revision         int64
	Name             string
	Provider         string
	GiteaURL         string
	Repo             string
	BotUsername      string
	Agent            string
	Workdir          string
	ToolProfile      string
	Model            string
	Paused           bool
	TokenSet         bool
	BotTokenSet      bool
	WebhookSecretSet bool
	TriggersJSON     string
	PermissionsJSON  string
	PublishJSON      string
	GuardrailsJSON   string
}

// AgentConfig is the normalized projection of one agent's platform settings
// (AgentSettings stored under Document.Workers).
type AgentConfig struct {
	ant.Base
	WorkerID       string `ant:"unique"`
	Revision       int64
	ProjectsJSON   string
	Model          string
	Role           string
	GuardrailsJSON string
}

// AuditRecord stores control-plane operation audit entries.
type AuditRecord struct {
	ant.Base
	Actor    string
	Action   string
	Resource string
	Detail   string
}

// AuditFilter narrows audit queries by actor and/or action.
type AuditFilter struct {
	Actor  string
	Action string
}

// UsageRecord stores per-turn model usage/cost metrics (phase 1 table).
type UsageRecord struct {
	ant.Base
	Project      string
	WorkerID     string
	Delivery     string
	SessionID    string
	Model        string
	InputTokens  int64
	OutputTokens int64
	DurationMS   int64
}

// UsageFilter narrows usage queries by project and/or worker.
type UsageFilter struct {
	Project  string
	WorkerID string
}

// UsageTotals aggregates metrics over every usage row matching a filter.
type UsageTotals struct {
	Records      int64
	InputTokens  int64
	OutputTokens int64
	DurationMS   int64
}

// ProjectGuardState holds the shared per-project rate-limit, failure and
// circuit-breaker counters for the relational guardrail backend. One row per
// project; admissions lock this row to serialize counter updates.
type ProjectGuardState struct {
	ant.Base
	ProjectID     string `ant:"unique"`
	MinuteWindow  int64
	MinuteCount   int
	Day           string
	DayCount      int
	Failures      int
	CooldownUntil int64
}

// ProjectGuardSlot is one active project-level concurrency slot.
type ProjectGuardSlot struct {
	ant.Base
	ProjectID string
	SlotID    string
	ExpiresAt int64
}

func (ProjectGuardSlot) Configure(b *ant.ModelBuilder[ProjectGuardSlot]) {
	b.Index(&ProjectGuardSlots.ProjectID).And(&ProjectGuardSlots.SlotID).Unique()
}

// ProjectGuardResource stores the last admission time per resource key for
// project-level trigger debounce.
type ProjectGuardResource struct {
	ant.Base
	ProjectID       string
	ResourceKey     string
	LastTriggeredAt int64
}

func (ProjectGuardResource) Configure(b *ant.ModelBuilder[ProjectGuardResource]) {
	b.Index(&ProjectGuardResources.ProjectID).And(&ProjectGuardResources.ResourceKey).Unique()
}

// ProjectGuardDelivery records deliveries already admitted so retries do not
// consume rate or daily budget twice.
type ProjectGuardDelivery struct {
	ant.Base
	ProjectID  string
	Delivery   string
	AdmittedAt int64
}

func (ProjectGuardDelivery) Configure(b *ant.ModelBuilder[ProjectGuardDelivery]) {
	b.Index(&ProjectGuardDeliveries.ProjectID).And(&ProjectGuardDeliveries.Delivery).Unique()
}

// DeliveryRecord is the immutable identity and current summary of one webhook
// delivery kept as long-term metadata history. Every manual replay appends a
// DeliveryAttempt snapshot instead of creating another root record.
type DeliveryRecord struct {
	ant.Base
	ProjectID              string
	Delivery               string
	Repo                   string
	Domain                 string
	Number                 int
	Kind                   string
	Action                 string
	Actor                  string
	URL                    string
	TriggerCommentID       int64
	ReceivedAt             time.Time
	ReplayCount            int
	LatestAttemptNo        int
	LatestStatus           string
	LatestReason           string
	LatestWorkerID         string
	LatestSessionID        string
	LatestImplementationStatus string
	LatestClaimCommentID   int64
	LatestImplementationBranch string
	LatestImplementationOwner  string
	LatestPRNumber         int
	LatestPRURL            string
	LatestLinkedIssues     string
	CurrentReplyCommentID  int64
	OriginalReplyCommentID int64
	ReplayInProgress       bool
	LastProcessedAt        *time.Time
	LastReplayedAt         *time.Time
}

func (DeliveryRecord) Configure(b *ant.ModelBuilder[DeliveryRecord]) {
	b.Index(&DeliveryRecords.ProjectID).And(&DeliveryRecords.Delivery).Unique()
}

// DeliveryAttempt is one append-only processing attempt snapshot for a root
// delivery (initial processing or a manual replay). It stores metadata and
// outcome only; comment bodies and raw webhook payloads never enter this table.
type DeliveryAttempt struct {
	ant.Base
	ProjectID       string
	RootDelivery    string
	AttemptNo       int
	AttemptDelivery string
	Trigger         string
	ReplayOf        string
	RequestedBy     string
	RequestedAt     *time.Time
	WorkerID        string
	SessionID       string
	Status          string
	StartedAt       *time.Time
	FinishedAt      *time.Time
	DurationMS      int64
	Reason          string
	ErrorCode       string
	ErrorSummary    string
	ReplyCommentID  int64
	ReplyAction     string
	UsageDelivery   string
	ImplementationStatus string
	ClaimCommentID       int64
	ImplementationBranch string
	ImplementationOwner  string
	PRNumber             int
	PRURL                string
	DesignRound          int
	DesignCommentID      int64
	LinkedIssues         string
}

// IssuePRLink indexes the relationship between an Issue and a Pull Request
// derived from implementation results or PR body Closes/Refs references.
type IssuePRLink struct {
	ant.Base
	ProjectID   string
	IssueNumber int
	PRNumber    int
	PRURL       string
	Relation    string
	PRState     string
	Source      string
	Delivery    string
}

func (IssuePRLink) Configure(b *ant.ModelBuilder[IssuePRLink]) {
	b.Index(&IssuePRLinks.ProjectID).And(&IssuePRLinks.IssueNumber).And(&IssuePRLinks.PRNumber).Unique()
	b.Index(&IssuePRLinks.ProjectID).And(&IssuePRLinks.PRNumber)
}

func (DeliveryAttempt) Configure(b *ant.ModelBuilder[DeliveryAttempt]) {
	b.Index(&DeliveryAttempts.ProjectID).And(&DeliveryAttempts.AttemptDelivery).Unique()
	b.Index(&DeliveryAttempts.ProjectID).And(&DeliveryAttempts.RootDelivery).And(&DeliveryAttempts.AttemptNo).Unique()
}

// IgnoredReceipt stores a replayable relay-ignored webhook (for example while
// a project is paused). Only normalized metadata is kept; raw payloads and
// comment bodies never enter the table. Rows are auto-pruned after a bounded
// retention window and marked redelivered when an operator re-publishes them.
type IgnoredReceipt struct {
	ant.Base
	ProjectID           string
	Delivery            string
	Event               string
	Domain              string
	Number              int
	Kind                string
	Action              string
	Actor               string
	URL                 string
	ReasonCode          string
	ReceivedAt          time.Time
	Status              string
	RedeliveredDelivery string
	RedeliveredBy       string
	RedeliveredAt       *time.Time
}

func (IgnoredReceipt) Configure(b *ant.ModelBuilder[IgnoredReceipt]) {
	b.Index(&IgnoredReceipts.ProjectID).And(&IgnoredReceipts.Delivery).Unique()
}

// PlatformProjectionState tracks the newest DB-authored platform config
// revision that must be projected into the NATS KV runtime cache. It is a
// single-row cursor updated in the same transaction as the platform snapshot.
type PlatformProjectionState struct {
	ant.Base
	Name            string `ant:"unique"`
	DesiredRevision int64
}

// AppDB is the ant database context holding all relational tables.
type AppDB struct {
	ant.Context
	Users                    ant.Table[UserRecord]
	Agents                   ant.Table[AgentRecord]
	Sessions                 ant.Table[Session]
	PlatformRevisions        ant.Table[PlatformRevision]
	PlatformProjectionStates ant.Table[PlatformProjectionState]
	ProjectConfigs           ant.Table[ProjectConfig]
	AgentConfigs             ant.Table[AgentConfig]
	AuditRecords             ant.Table[AuditRecord]
	UsageRecords             ant.Table[UsageRecord]
	ProjectGuardStates       ant.Table[ProjectGuardState]
	ProjectGuardSlots        ant.Table[ProjectGuardSlot]
	ProjectGuardResources    ant.Table[ProjectGuardResource]
	ProjectGuardDeliveries   ant.Table[ProjectGuardDelivery]
	DeliveryRecords          ant.Table[DeliveryRecord]
	DeliveryAttempts         ant.Table[DeliveryAttempt]
	IgnoredReceipts          ant.Table[IgnoredReceipt]
	IssuePRLinks             ant.Table[IssuePRLink]
}

var (
	Users                    = ant.Fields[UserRecord]()
	Agents                   = ant.Fields[AgentRecord]()
	Sessions                 = ant.Fields[Session]()
	PlatformRevisions        = ant.Fields[PlatformRevision]()
	PlatformProjectionStates = ant.Fields[PlatformProjectionState]()
	ProjectConfigs           = ant.Fields[ProjectConfig]()
	AgentConfigs             = ant.Fields[AgentConfig]()
	AuditRecords             = ant.Fields[AuditRecord]()
	UsageRecords             = ant.Fields[UsageRecord]()
	ProjectGuardStates       = ant.Fields[ProjectGuardState]()
	ProjectGuardSlots        = ant.Fields[ProjectGuardSlot]()
	ProjectGuardResources    = ant.Fields[ProjectGuardResource]()
	ProjectGuardDeliveries   = ant.Fields[ProjectGuardDelivery]()
	DeliveryRecords          = ant.Fields[DeliveryRecord]()
	DeliveryAttempts         = ant.Fields[DeliveryAttempt]()
	IgnoredReceipts          = ant.Fields[IgnoredReceipt]()
	IssuePRLinks             = ant.Fields[IssuePRLink]()
)
