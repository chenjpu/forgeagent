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

// AppDB is the ant database context holding all relational tables.
type AppDB struct {
	ant.Context
	Users             ant.Table[UserRecord]
	Agents            ant.Table[AgentRecord]
	Sessions          ant.Table[Session]
	PlatformRevisions ant.Table[PlatformRevision]
	ProjectConfigs    ant.Table[ProjectConfig]
	AgentConfigs      ant.Table[AgentConfig]
	AuditRecords      ant.Table[AuditRecord]
	UsageRecords      ant.Table[UsageRecord]
}

var (
	Users             = ant.Fields[UserRecord]()
	Agents            = ant.Fields[AgentRecord]()
	Sessions          = ant.Fields[Session]()
	PlatformRevisions = ant.Fields[PlatformRevision]()
	ProjectConfigs    = ant.Fields[ProjectConfig]()
	AgentConfigs      = ant.Fields[AgentConfig]()
	AuditRecords      = ant.Fields[AuditRecord]()
	UsageRecords      = ant.Fields[UsageRecord]()
)
