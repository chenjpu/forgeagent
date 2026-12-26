// Package settings defines the shared platform document stored in JetStream
// KV and consumed by the relay, workers and the control plane.
package settings

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

// maxPermissionRules bounds the per-project / global tool permission list.
const maxPermissionRules = 64

// PermissionRule is one ordered tool permission rule for an agent runtime.
// OpenCode evaluates rules in order and the last match wins, so order is
// preserved. Effects are "allow" or "deny"; "ask" is rejected because the
// worker is an unattended client and cannot answer approval prompts.
type PermissionRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// Tool profile names. An empty profile means inherit/auto: with a workspace
// the worker defaults to read_only, without one to deny_all. Any explicit
// permissions are appended after the profile preset so they can narrow or
// extend it (last matching rule wins).
const (
	ToolProfileDenyAll   = "deny_all"
	ToolProfileReadOnly  = "read_only"
	ToolProfileReadWrite = "read_write"
	ToolProfileCustom    = "custom"
)

// readOnlyBlockedAllowActions are actions a read_only profile must never
// grant explicitly: they mutate files, execute commands, spawn subagents that
// could escape the policy, or run code.
var readOnlyBlockedAllowActions = map[string]bool{
	"shell": true, "edit": true, "write": true, "patch": true, "execute": true, "subagent": true,
}

// NormalizeToolProfile trims/lowercases a tool profile name and validates it.
func NormalizeToolProfile(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", ToolProfileDenyAll, ToolProfileReadOnly, ToolProfileReadWrite, ToolProfileCustom:
		return p, nil
	default:
		return "", fmt.Errorf("invalid tool_profile %q (want deny_all, read_only, read_write or custom)", raw)
	}
}

// NormalizeToolPolicy normalizes a profile/rules pair and validates that the
// explicit rules do not contradict the profile (for example allowing edit or
// shell under read_only, or any allow rule under deny_all).
func NormalizeToolPolicy(profile string, rules []PermissionRule) (string, []PermissionRule, error) {
	p, err := NormalizeToolProfile(profile)
	if err != nil {
		return "", nil, err
	}
	r, err := NormalizePermissions(rules)
	if err != nil {
		return "", nil, err
	}
	for i, rule := range r {
		if rule.Effect != "allow" {
			continue
		}
		switch p {
		case ToolProfileDenyAll:
			return "", nil, fmt.Errorf("permission rule %d: profile deny_all cannot allow %q", i+1, rule.Action)
		case ToolProfileReadOnly:
			if readOnlyBlockedAllowActions[strings.ToLower(rule.Action)] {
				return "", nil, fmt.Errorf("permission rule %d: profile read_only cannot allow %q (use read_write or custom)", i+1, rule.Action)
			}
		}
	}
	return p, r, nil
}

// Triggers defines generic human-AI collaboration wake-up rules.
type Triggers struct {
	MentionNames        []string          `json:"mention_names,omitempty"`
	SlashCommands       []string          `json:"slash_commands,omitempty"`
	Labels              []string          `json:"labels,omitempty"`
	LabelPrompts        map[string]string `json:"label_prompts,omitempty"`
	OnAssign            bool              `json:"on_assign,omitempty"`
	OnReviewRequest     bool              `json:"on_review_request,omitempty"`
	OnPROpen            bool              `json:"on_pr_open,omitempty"`
	OnPRSync            bool              `json:"on_pr_sync,omitempty"`
	ReplyWithoutMention bool              `json:"reply_without_mention,omitempty"`
}

// PublishConfig controls the optional code-change publishing workflow: commit
// workspace modifications on a per-resource branch, push it and open a pull
// request. Disabled by default; ForgeAgent never merges pull requests.
type PublishConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// BaseBranch overrides the PR base branch. Empty means: repository default
	// branch for issues, the PR head branch for pull-request follow-ups.
	BaseBranch string `json:"base_branch,omitempty"`
	// BranchPrefix is prepended to the deterministic per-resource branch name
	// (<prefix><domain>-<number>). Default "forgeagent/".
	BranchPrefix string `json:"branch_prefix,omitempty"`
}

// DefaultBranchPrefix is the default prefix for ForgeAgent-created branches.
const DefaultBranchPrefix = "forgeagent/"

// NormalizePublishConfig trims and validates publish settings and applies the
// default branch prefix.
func NormalizePublishConfig(c PublishConfig) (PublishConfig, error) {
	c.BaseBranch = strings.TrimSpace(c.BaseBranch)
	if c.BaseBranch != "" {
		if err := validateGitBranchName(c.BaseBranch); err != nil {
			return c, fmt.Errorf("publish.base_branch: %w", err)
		}
	}
	c.BranchPrefix = strings.TrimSpace(c.BranchPrefix)
	if c.BranchPrefix == "" {
		c.BranchPrefix = DefaultBranchPrefix
	}
	if err := validateGitBranchName(c.BranchPrefix + "issue-1"); err != nil {
		return c, fmt.Errorf("publish.branch_prefix: %w", err)
	}
	return c, nil
}

func validateGitBranchName(name string) error {
	if name == "" {
		return errors.New("branch name is empty")
	}
	if len(name) > 200 {
		return fmt.Errorf("branch name %q is too long", name)
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasPrefix(name, ".") ||
		strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") || strings.Contains(name, "..") ||
		strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return fmt.Errorf("invalid git branch name %q", name)
	}
	for _, r := range name {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return fmt.Errorf("invalid git branch name %q", name)
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("invalid git branch name %q", name)
		}
	}
	return nil
}

// Project binds one project to one repository, its credentials and its trigger
// rules. Secrets in this struct are stored in the internal KV bucket and must
// never be returned unmasked by the control API.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Provider identifies the upstream Git platform (empty defaults to gitea;
	// Forgejo is supported via the Gitea-compatible adapter).
	Provider string `json:"provider,omitempty"`
	// GiteaURL is the repository platform base URL (kept as gitea_url for
	// backward compatibility).
	GiteaURL      string `json:"gitea_url"`
	Repo          string `json:"repo"`
	BotUsername   string `json:"bot_username,omitempty"`
	Token         string `json:"token,omitempty"`
	BotToken      string `json:"bot_token,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
	Agent         string `json:"agent,omitempty"`
	// Workdir overrides the project workspace checkout directory. A relative
	// path is resolved against the worker's workspace_root (default: project
	// id); an absolute path is used as-is.
	Workdir string `json:"workdir,omitempty"`
	// ToolProfile selects the base tool permission preset for this project
	// (deny_all / read_only / read_write / custom). Empty inherits the worker
	// default (read_only when a workspace is enabled, deny_all otherwise).
	ToolProfile string `json:"tool_profile,omitempty"`
	// Permissions overrides the worker's default OpenCode tool rules for this
	// project; they are appended after the profile preset. Empty falls back to
	// the worker-level opencode.tool_profile / opencode.permissions.
	Permissions []PermissionRule `json:"permissions,omitempty"`
	// Model overrides the OpenCode model for this project as
	// "<providerID>/<modelID>" (for example "agnes/agnes-2.0-flash"). Empty
	// inherits the worker-level model (online workers map, then
	// opencode.model, then the agent default).
	Model string `json:"model,omitempty"`
	// Paused is the project-level kill switch: webhook ingress ignores events
	// and workers settle deliveries without calling the model.
	Paused bool `json:"paused,omitempty"`
	// Guardrails is the project-level AI risk policy shared across agents and
	// workers on this project. Nil means no project-level extra limits.
	Guardrails *GuardrailsConfig `json:"guardrails,omitempty"`
	// Publish enables the optional commit/push/PR workflow for workspace edits.
	Publish  PublishConfig `json:"publish,omitempty"`
	Triggers Triggers      `json:"triggers"`
}

// NormalizeProvider validates and normalizes the upstream Git platform type.
// Empty defaults to "gitea" so existing project documents need no migration;
// only the Gitea-compatible adapter (covering Gitea and Forgejo) is enabled.
func NormalizeProvider(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "gitea", "forgejo":
		return "gitea", nil
	default:
		return "", fmt.Errorf("unsupported git provider %q (supported: gitea/forgejo)", raw)
	}
}

// NormalizeModel trims and validates an OpenCode model reference in
// "<providerID>/<modelID>" form. Model IDs may contain additional slashes.
func NormalizeModel(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 200 {
		return "", fmt.Errorf("model %q is too long", raw)
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid model %q (expected providerID/modelID)", raw)
		}
	}
	provider, id, ok := strings.Cut(s, "/")
	if !ok || strings.TrimSpace(provider) == "" || strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("invalid model %q (expected providerID/modelID)", raw)
	}
	return s, nil
}

// Agent capability roles. viewer is read-only and never publishes; committer
// may edit files and publish a branch/PR (never auto-merged). editor is
// reserved for a future broader capability and is not selectable yet.
const (
	AgentRoleViewer    = "viewer"
	AgentRoleCommitter = "committer"
	AgentRoleEditor    = "editor"
)

// AgentSettings owns the platform-managed behavior of a digital employee:
// managed projects (empty = all configured projects), default OpenCode model
// and capability role.
type AgentSettings struct {
	Projects   []string          `json:"projects,omitempty"`
	Model      string            `json:"model,omitempty"`
	Role       string            `json:"role,omitempty"`
	Guardrails *GuardrailsConfig `json:"guardrails,omitempty"`
}

// GuardrailsConfig is the online per-agent AI risk profile (rate limits,
// concurrency, daily budget and circuit breaker). Nil on AgentSettings means
// inherit the worker's local defaults.
type GuardrailsConfig struct {
	Disable                bool   `json:"disable,omitempty"`
	MaxConcurrentTurns     int    `json:"max_concurrent_turns,omitempty"`
	MinTriggerInterval     string `json:"min_trigger_interval,omitempty"`
	MaxTriggersPerMinute   int    `json:"max_triggers_per_minute,omitempty"`
	MaxTriggersPerDay      int    `json:"max_triggers_per_day,omitempty"`
	MaxConsecutiveFailures int    `json:"max_consecutive_failures,omitempty"`
	Cooldown               string `json:"cooldown,omitempty"`
}

const (
	DefaultMaxConcurrentTurns     = 2
	DefaultMinTriggerInterval     = "30s"
	DefaultMaxTriggersPerMinute   = 30
	DefaultMaxTriggersPerDay      = 500
	DefaultMaxConsecutiveFailures = 5
	DefaultGuardrailCooldown      = "10m"
)

// NormalizeGuardrails validates and fills defaults for an agent guardrails
// profile. Nil means "inherit worker defaults"; non-nil is fully populated.
func NormalizeGuardrails(raw *GuardrailsConfig) (*GuardrailsConfig, error) {
	if raw == nil {
		return nil, nil
	}
	if raw.Disable {
		return &GuardrailsConfig{Disable: true}, nil
	}
	out := &GuardrailsConfig{
		MaxConcurrentTurns:     DefaultMaxConcurrentTurns,
		MinTriggerInterval:     DefaultMinTriggerInterval,
		MaxTriggersPerMinute:   DefaultMaxTriggersPerMinute,
		MaxTriggersPerDay:      DefaultMaxTriggersPerDay,
		MaxConsecutiveFailures: DefaultMaxConsecutiveFailures,
		Cooldown:               DefaultGuardrailCooldown,
	}
	if raw.MaxConcurrentTurns < 0 || raw.MaxConcurrentTurns > 64 {
		return nil, fmt.Errorf("invalid guardrails.max_concurrent_turns %d (want 1-64)", raw.MaxConcurrentTurns)
	} else if raw.MaxConcurrentTurns > 0 {
		out.MaxConcurrentTurns = raw.MaxConcurrentTurns
	}
	if s := strings.TrimSpace(raw.MinTriggerInterval); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("invalid guardrails.min_trigger_interval %q", raw.MinTriggerInterval)
		}
		out.MinTriggerInterval = d.String()
	}
	if raw.MaxTriggersPerMinute < 0 || raw.MaxTriggersPerMinute > 100000 {
		return nil, fmt.Errorf("invalid guardrails.max_triggers_per_minute %d", raw.MaxTriggersPerMinute)
	} else if raw.MaxTriggersPerMinute > 0 {
		out.MaxTriggersPerMinute = raw.MaxTriggersPerMinute
	}
	if raw.MaxTriggersPerDay < 0 || raw.MaxTriggersPerDay > 10000000 {
		return nil, fmt.Errorf("invalid guardrails.max_triggers_per_day %d", raw.MaxTriggersPerDay)
	} else if raw.MaxTriggersPerDay > 0 {
		out.MaxTriggersPerDay = raw.MaxTriggersPerDay
	}
	if raw.MaxConsecutiveFailures < 0 || raw.MaxConsecutiveFailures > 1000 {
		return nil, fmt.Errorf("invalid guardrails.max_consecutive_failures %d", raw.MaxConsecutiveFailures)
	} else if raw.MaxConsecutiveFailures > 0 {
		out.MaxConsecutiveFailures = raw.MaxConsecutiveFailures
	}
	if s := strings.TrimSpace(raw.Cooldown); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid guardrails.cooldown %q", raw.Cooldown)
		}
		out.Cooldown = d.String()
	}
	return out, nil
}

// WorkerSettings is kept as a compatibility alias for the platform document's
// "workers" runtime projection; new configuration is maintained on Agent.
type WorkerSettings = AgentSettings

// NormalizeAgentRole validates and normalizes a capability role. Empty defaults
// to viewer so legacy/missing settings remain least-privileged.
func NormalizeAgentRole(raw string) (string, error) {
	role := strings.ToLower(strings.TrimSpace(raw))
	switch role {
	case "", AgentRoleViewer:
		return AgentRoleViewer, nil
	case AgentRoleCommitter:
		return AgentRoleCommitter, nil
	case AgentRoleEditor:
		return "", errors.New("agent role \"editor\" is reserved and not enabled yet")
	default:
		return "", fmt.Errorf("invalid agent role %q (want viewer or committer)", raw)
	}
}

// NormalizeWorkerID trims and validates a worker id key.
func NormalizeWorkerID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" {
		return "", errors.New("worker id is required")
	}
	if len(id) > 128 {
		return "", fmt.Errorf("worker id %q is too long", id)
	}
	for _, r := range id {
		if r <= 0x20 || r == 0x7f || r == ',' {
			return "", fmt.Errorf("invalid worker id %q", id)
		}
	}
	return id, nil
}

// NormalizeAgentSettings trims, deduplicates and validates agent settings.
func NormalizeAgentSettings(ws AgentSettings) (AgentSettings, error) {
	model, err := NormalizeModel(ws.Model)
	if err != nil {
		return AgentSettings{}, err
	}
	role, err := NormalizeAgentRole(ws.Role)
	if err != nil {
		return AgentSettings{}, err
	}
	seen := map[string]bool{}
	var projects []string
	for _, raw := range ws.Projects {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if !event.ValidProject(id) {
			return AgentSettings{}, fmt.Errorf("invalid project id %q", id)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		projects = append(projects, id)
		if len(projects) > 64 {
			return AgentSettings{}, errors.New("too many worker projects (max 64)")
		}
	}
	guardrails, err := NormalizeGuardrails(ws.Guardrails)
	if err != nil {
		return AgentSettings{}, err
	}
	return AgentSettings{Projects: projects, Model: model, Role: role, Guardrails: guardrails}, nil
}

// NormalizeWorkerSettings is the compatibility entry point for the platform
// document's workers projection.
func NormalizeWorkerSettings(ws WorkerSettings) (WorkerSettings, error) {
	return NormalizeAgentSettings(ws)
}

// ApplyAgentRole maps an agent capability role onto the existing project tool
// profile / permissions / publish fields. viewer becomes read_only and never
// publishes; committer is read_write with publish enabled (branch/PR only,
// never auto-merge). Explicit deny rules from the project are preserved.
func ApplyAgentRole(project Project, rawRole string) (Project, error) {
	role, err := NormalizeAgentRole(rawRole)
	if err != nil {
		return project, err
	}
	switch role {
	case AgentRoleViewer:
		project.ToolProfile = ToolProfileReadOnly
		filtered := make([]PermissionRule, 0, len(project.Permissions))
		for _, rule := range project.Permissions {
			if rule.Effect == "allow" && readOnlyBlockedAllowActions[strings.ToLower(rule.Action)] {
				continue
			}
			filtered = append(filtered, rule)
		}
		project.Permissions = filtered
		project.Publish.Enabled = false
	case AgentRoleCommitter:
		project.ToolProfile = ToolProfileReadWrite
		publish, err := NormalizePublishConfig(project.Publish)
		if err != nil {
			return project, err
		}
		publish.Enabled = true
		project.Publish = publish
	}
	return project, nil
}

// WorkerConfig returns the online settings for workerID (zero value when the
// worker has no explicit record; empty Projects then means all projects).
func (d Document) WorkerConfig(workerID string) WorkerSettings {
	if len(d.Workers) == 0 {
		return WorkerSettings{}
	}
	return d.Workers[strings.TrimSpace(workerID)]
}

// NormalizePermissions trims and validates ordered permission rules. An empty
// list stays nil so callers can apply their own fallback.
func NormalizePermissions(rules []PermissionRule) ([]PermissionRule, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	if len(rules) > maxPermissionRules {
		return nil, fmt.Errorf("too many permission rules (%d, max %d)", len(rules), maxPermissionRules)
	}
	out := make([]PermissionRule, 0, len(rules))
	for i, r := range rules {
		action := strings.TrimSpace(r.Action)
		resource := strings.TrimSpace(r.Resource)
		effect := strings.ToLower(strings.TrimSpace(r.Effect))
		if action == "" || resource == "" {
			return nil, fmt.Errorf("permission rule %d needs action and resource", i+1)
		}
		switch effect {
		case "allow", "deny":
		case "ask":
			return nil, fmt.Errorf("permission rule %d: effect \"ask\" is not supported in unattended sessions (use allow or deny)", i+1)
		default:
			return nil, fmt.Errorf("permission rule %d: invalid effect %q (want allow or deny)", i+1, r.Effect)
		}
		out = append(out, PermissionRule{Action: action, Resource: resource, Effect: effect})
	}
	return out, nil
}

// ValidateWorkdir checks a project workdir override. Absolute paths are
// allowed; relative paths must stay inside workspace_root (no "." or ".."
// escapes).
func ValidateWorkdir(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if strings.ContainsRune(s, '\x00') {
		return errors.New("workdir contains a NUL byte")
	}
	if filepath.IsAbs(s) {
		return nil
	}
	clean := filepath.Clean(s)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("relative workdir %q must name a subdirectory", raw)
	}
	if filepath.IsAbs(clean) {
		return fmt.Errorf("invalid workdir %q", raw)
	}
	return nil
}

// RedactNATSURL strips credentials from comma-separated NATS server URLs so
// logs and non-secret responses never expose userinfo.
func RedactNATSURL(raw string) string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		u, err := url.Parse(trimmed)
		if err == nil && u.User != nil {
			u.User = nil
			trimmed = u.String()
		}
		out = append(out, trimmed)
	}
	return strings.Join(out, ",")
}

// Document is the single platform configuration object persisted in KV under
// the key "platform" of the <prefix>_config bucket.
type Document struct {
	Revision  int64                     `json:"revision"`
	UpdatedAt string                    `json:"updated_at,omitempty"`
	Projects  []Project                 `json:"projects"`
	Workers   map[string]WorkerSettings `json:"workers,omitempty"`
}

// NormalizeTriggers canonicalises trigger rules (lower-case mentions and
// slash commands, de-duplicated labels) and is shared by every component so
// config edits follow the same rules as worker startup.
func NormalizeTriggers(t *Triggers) {
	if t == nil {
		return
	}
	seen := map[string]bool{}
	var mentions []string
	for _, m := range t.MentionNames {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" {
			continue
		}
		if !strings.HasPrefix(m, "@") {
			m = "@" + m
		}
		if !seen[m] {
			seen[m] = true
			mentions = append(mentions, m)
		}
	}
	t.MentionNames = mentions

	seen = map[string]bool{}
	var cmds []string
	for _, c := range t.SlashCommands {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if !strings.HasPrefix(c, "/") {
			c = "/" + c
		}
		if !seen[c] {
			seen[c] = true
			cmds = append(cmds, c)
		}
	}
	t.SlashCommands = cmds

	seen = map[string]bool{}
	var labels []string
	for _, l := range t.Labels {
		l = strings.TrimSpace(l)
		if l == "" || seen[strings.ToLower(l)] {
			continue
		}
		seen[strings.ToLower(l)] = true
		labels = append(labels, l)
	}
	t.Labels = labels

	if len(t.LabelPrompts) > 0 {
		normalized := make(map[string]string, len(t.LabelPrompts))
		for k, v := range t.LabelPrompts {
			k = strings.ToLower(strings.TrimSpace(k))
			if k == "" {
				continue
			}
			if strings.TrimSpace(v) != "" {
				normalized[k] = strings.TrimSpace(v)
			}
		}
		t.LabelPrompts = normalized
	}
}
