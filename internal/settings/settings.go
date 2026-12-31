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

	"github.com/chenjpu/forgeagent/internal/designrules"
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

// WorkflowConfig enables the deterministic review workflow: label-driven Issue
// design rounds, PR review repair, guarded merge and post-merge cleanup. When
// nil the worker keeps the legacy mention/label trigger behavior unchanged.
type WorkflowConfig struct {
	Enabled          bool `json:"enabled,omitempty"`
	ParticipantsOnly bool `json:"participants_only,omitempty"`
	// SemanticIntentEnabled lets non-exact @bot comments be analyzed by the
	// OpenCode agent (intent/modify/reply-only) instead of only following the
	// legacy deterministic workflow path. Exact commands still execute
	// deterministically.
	SemanticIntentEnabled bool                          `json:"semantic_intent_enabled,omitempty"`
	Design                *DesignWorkflowConfig         `json:"design,omitempty"`
	Implementation        *ImplementationWorkflowConfig `json:"implementation,omitempty"`
	PR                    *PRWorkflowConfig             `json:"pr,omitempty"`
}

// ImplementationWorkflowConfig controls deterministic AI claim and Issue
// implementation after a design is approved. Human confirmation + an
// assignee are mandatory fixed guards; this section only enables the flow and
// configures its claim lock label and prompt.
type ImplementationWorkflowConfig struct {
	Enabled    bool   `json:"enabled,omitempty"`
	ClaimLabel string `json:"claim_label,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
}

// DesignWorkflowConfig controls the Issue design lifecycle. Empty labels fall
// back to RongLabel's status/design-* labels during normalization.
type DesignWorkflowConfig struct {
	InProgressLabel string `json:"in_progress_label,omitempty"`
	ReviewLabel     string `json:"review_label,omitempty"`
	ApprovedLabel   string `json:"approved_label,omitempty"`
	PlaceholderText string `json:"placeholder_text,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
	ReviewPrompt    string `json:"review_prompt,omitempty"`
	// StartCommands are exact (case-insensitive) comments that explicitly start
	// the design phase when addressed to the bot. Ordinary @bot mentions do not
	// start design. Empty uses built-in defaults.
	StartCommands []string `json:"start_commands,omitempty"`
	// ConfirmCommands are exact (case-insensitive) comments that confirm the
	// current design when addressed to the bot. Empty uses built-in defaults.
	ConfirmCommands []string `json:"confirm_commands,omitempty"`
}

// PRWorkflowConfig controls PR review repair, guarded merge and cleanup. A PR
// without ReviewLabel is eligible for auto-merge when AutoMerge is enabled and
// it does not touch high-risk paths.
type PRWorkflowConfig struct {
	ReviewLabel string `json:"review_label,omitempty"`
	AutoMerge   bool   `json:"auto_merge,omitempty"`
	// AutoMergeDelay is a Go duration string controlling the pre-merge countdown
	// for the no-review-label auto-merge path. Empty defaults to 5m; "0s"
	// preserves immediate merging.
	AutoMergeDelay   string   `json:"auto_merge_delay,omitempty"`
	MergeMethod      string   `json:"merge_method,omitempty"`
	SkipChecks       bool     `json:"skip_checks,omitempty"`
	Cleanup          bool     `json:"cleanup,omitempty"`
	LabelNewPR       bool     `json:"label_new_pr,omitempty"`
	DefaultAssignees []string `json:"default_assignees,omitempty"`
	DefaultReviewers []string `json:"default_reviewers,omitempty"`
	HighRiskPaths    []string `json:"high_risk_paths,omitempty"`
	MergeCommands    []string `json:"merge_commands,omitempty"`
	Prompt           string   `json:"prompt,omitempty"`
	// PostMergePrompt, when non-empty, runs a cleanup turn after a merge to
	// update repository docs (roadmap/decisions) and open a short cleanup PR.
	PostMergePrompt string `json:"post_merge_prompt,omitempty"`
}

const (
	DefaultDesignInProgressLabel    = "status/design-in-progress"
	DefaultDesignReviewLabel        = "status/needs-design-review"
	DefaultDesignApprovedLabel      = "status/design-approved"
	DefaultImplementationClaimLabel = "status/in-progress"
	DefaultPRReviewLabel            = "status/needs-human-review"
	DefaultPRMergeMethod            = "squash"
	DefaultPRAutoMergeDelay         = "5m"
	maxPRAutoMergeDelay             = 24 * time.Hour
)

var defaultHighRiskPRPaths = []string{
	"internal/auth/", "internal/scope/", "migrations/", "internal/storage/", "internal/export/", "proto/",
}

var defaultMergeCommands = []string{"lgtm", "可合并", "可以合并", "/merge", "approve"}

// DefaultPRMergeCommands returns the built-in merge confirmation commands.
func DefaultPRMergeCommands() []string {
	return append([]string(nil), defaultMergeCommands...)
}

// DefaultHighRiskPRPaths returns the built-in high-risk repository path list.
func DefaultHighRiskPRPaths() []string {
	return append([]string(nil), defaultHighRiskPRPaths...)
}

// WorkflowGuideMarkerPrefix identifies the ForgeAgent-managed pinned workflow
// guide Issue. Control creates/updates it; workers treat the Issue as read-only.
const WorkflowGuideMarkerPrefix = "<!-- forgeagent:workflow-guide "

// NormalizeWorkflowConfig trims and validates workflow settings and fills the
// documented defaults. A nil config stays nil.
func NormalizeWorkflowConfig(c *WorkflowConfig) (*WorkflowConfig, error) {
	if c == nil {
		return nil, nil
	}
	out := *c
	if out.Design != nil {
		d := *out.Design
		d.InProgressLabel = strings.TrimSpace(d.InProgressLabel)
		d.ReviewLabel = strings.TrimSpace(d.ReviewLabel)
		d.ApprovedLabel = strings.TrimSpace(d.ApprovedLabel)
		if d.InProgressLabel == "" {
			d.InProgressLabel = DefaultDesignInProgressLabel
		}
		if d.ReviewLabel == "" {
			d.ReviewLabel = DefaultDesignReviewLabel
		}
		if d.ApprovedLabel == "" {
			d.ApprovedLabel = DefaultDesignApprovedLabel
		}
		d.PlaceholderText = strings.TrimSpace(d.PlaceholderText)
		d.Prompt = strings.TrimSpace(d.Prompt)
		d.ReviewPrompt = strings.TrimSpace(d.ReviewPrompt)
		d.StartCommands = uniqueNonEmpty(d.StartCommands)
		if len(d.StartCommands) == 0 {
			d.StartCommands = designrules.DefaultStartCommands()
		}
		d.ConfirmCommands = uniqueNonEmpty(d.ConfirmCommands)
		if len(d.ConfirmCommands) == 0 {
			d.ConfirmCommands = designrules.DefaultCommands()
		}
		if sameLabel(d.InProgressLabel, d.ReviewLabel) || sameLabel(d.InProgressLabel, d.ApprovedLabel) || sameLabel(d.ReviewLabel, d.ApprovedLabel) {
			return nil, fmt.Errorf("workflow.design labels must be distinct")
		}
		out.Design = &d
	}
	if out.Implementation != nil {
		impl := *out.Implementation
		impl.ClaimLabel = strings.TrimSpace(impl.ClaimLabel)
		if impl.ClaimLabel == "" {
			impl.ClaimLabel = DefaultImplementationClaimLabel
		}
		impl.Prompt = strings.TrimSpace(impl.Prompt)
		if out.Design != nil && (sameLabel(impl.ClaimLabel, out.Design.InProgressLabel) ||
			sameLabel(impl.ClaimLabel, out.Design.ReviewLabel) ||
			sameLabel(impl.ClaimLabel, out.Design.ApprovedLabel)) {
			return nil, fmt.Errorf("workflow.implementation.claim_label must differ from workflow.design labels")
		}
		out.Implementation = &impl
	}
	if out.PR != nil {
		p := *out.PR
		p.ReviewLabel = strings.TrimSpace(p.ReviewLabel)
		if p.ReviewLabel == "" {
			p.ReviewLabel = DefaultPRReviewLabel
		}
		p.MergeMethod = strings.ToLower(strings.TrimSpace(p.MergeMethod))
		if p.MergeMethod == "" {
			p.MergeMethod = DefaultPRMergeMethod
		}
		switch p.MergeMethod {
		case "squash", "merge", "rebase":
		default:
			return nil, fmt.Errorf("workflow.pr.merge_method %q is invalid (want squash, merge or rebase)", p.MergeMethod)
		}
		p.DefaultAssignees = uniqueNonEmpty(p.DefaultAssignees)
		p.DefaultReviewers = uniqueNonEmpty(p.DefaultReviewers)
		p.HighRiskPaths = uniqueNonEmpty(p.HighRiskPaths)
		if len(p.HighRiskPaths) == 0 {
			p.HighRiskPaths = DefaultHighRiskPRPaths()
		}
		p.MergeCommands = uniqueNonEmpty(p.MergeCommands)
		if len(p.MergeCommands) == 0 {
			p.MergeCommands = DefaultPRMergeCommands()
		}
		p.Prompt = strings.TrimSpace(p.Prompt)
		p.PostMergePrompt = strings.TrimSpace(p.PostMergePrompt)
		p.AutoMergeDelay = strings.TrimSpace(p.AutoMergeDelay)
		if p.AutoMergeDelay == "" {
			p.AutoMergeDelay = DefaultPRAutoMergeDelay
		}
		if d, err := time.ParseDuration(p.AutoMergeDelay); err != nil || d < 0 || d > maxPRAutoMergeDelay {
			return nil, fmt.Errorf("workflow.pr.auto_merge_delay %q is invalid (want duration between 0s and 24h)", p.AutoMergeDelay)
		}
		out.PR = &p
	}
	return &out, nil
}

func uniqueNonEmpty(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return out
}

func sameLabel(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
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
	// Workflow enables deterministic Issue design/PR review lifecycle actions.
	Workflow *WorkflowConfig `json:"workflow,omitempty"`
	// PrimaryWorker is the preferred active worker for sticky Phase 0 project
	// ownership. Empty keeps the legacy automatic lease behavior among all
	// bound workers. StandbyWorkers restricts which other bound workers may
	// take over an expired/free lease; empty means any other bound worker may
	// act as standby.
	PrimaryWorker  string   `json:"primary_worker,omitempty"`
	StandbyWorkers []string `json:"standby_workers,omitempty"`
}

// NormalizeProjectRouting trims and validates primary/standby worker ids.
// StandbyWorkers must not contain the primary worker and is deduplicated.
func NormalizeProjectRouting(primary string, standbys []string) (string, []string, error) {
	primary = strings.TrimSpace(primary)
	if primary != "" {
		id, err := NormalizeWorkerID(primary)
		if err != nil {
			return "", nil, fmt.Errorf("primary_worker: %w", err)
		}
		primary = id
	}
	out := make([]string, 0, len(standbys))
	seen := map[string]bool{}
	for _, raw := range standbys {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		id, err := NormalizeWorkerID(id)
		if err != nil {
			return "", nil, fmt.Errorf("standby_workers: %w", err)
		}
		if primary != "" && id == primary {
			return "", nil, fmt.Errorf("standby_workers must not include primary_worker %q", primary)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) > 0 && primary == "" {
		return "", nil, errors.New("primary_worker is required when standby_workers is set")
	}
	return primary, out, nil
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
	MCP        *MCPConfig        `json:"mcp,omitempty"`
}

// DefaultMCPServerName is the OpenCode runtime MCP server name managed by
// ForgeAgent unless overridden in employee settings.
const DefaultMCPServerName = "forgeagent-gitea"

// DefaultMCPAllowedTools is the read-only gitea-mcp tool allowlist used when
// MCP is enabled without an explicit list.
var DefaultMCPAllowedTools = []string{
	"issue_read", "list_issues", "pull_request_read", "get_file_contents",
	"get_repository_tree", "search_issues", "search_code", "branch_read",
	"commit_read", "repo_read", "label_read", "release_read", "tag_read",
	"wiki_read", "get_me",
}

// MCPConfig configures the optional read-only Gitea MCP context mode for one
// virtual employee. Token is a secret: API views must only expose token_set.
type MCPConfig struct {
	Enabled      bool     `json:"enabled,omitempty"`
	ServerName   string   `json:"server_name,omitempty"`
	URL          string   `json:"url,omitempty"`
	Token        string   `json:"token,omitempty"`
	AllowedTools []string `json:"allowed_tools,omitempty"`
	// ClearToken is a transient write-only control action; it is never persisted.
	ClearToken bool `json:"-"`
}

// NormalizeMCPConfig validates and fills defaults for employee MCP settings.
// Nil means MCP is not configured/disabled. Token is required only when the
// caller expects authenticated access; validation stays permissive so existing
// secret values can be preserved by the control layer before save.
func NormalizeMCPConfig(raw *MCPConfig) (*MCPConfig, error) {
	if raw == nil {
		return nil, nil
	}
	out := &MCPConfig{
		Enabled:    raw.Enabled,
		ServerName: strings.TrimSpace(raw.ServerName),
		URL:        strings.TrimSpace(raw.URL),
		Token:      strings.TrimSpace(raw.Token),
		ClearToken: raw.ClearToken,
	}
	if out.ServerName == "" {
		out.ServerName = DefaultMCPServerName
	}
	if len(out.ServerName) > 64 {
		return nil, errors.New("mcp.server_name is too long (max 64)")
	}
	for _, r := range out.ServerName {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return nil, fmt.Errorf("invalid mcp.server_name %q (want letters, numbers, hyphens or underscores)", out.ServerName)
	}
	if out.Enabled {
		if out.URL == "" {
			return nil, errors.New("mcp.url is required when mcp.enabled is true")
		}
		u, err := url.Parse(out.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid mcp.url %q (want http or https URL)", out.URL)
		}
	}
	seen := map[string]bool{}
	var tools []string
	for _, rawTool := range raw.AllowedTools {
		tool := strings.TrimSpace(rawTool)
		if tool == "" || seen[tool] {
			continue
		}
		seen[tool] = true
		tools = append(tools, tool)
		if len(tools) > 128 {
			return nil, errors.New("too many mcp.allowed_tools (max 128)")
		}
	}
	if len(tools) == 0 {
		tools = append([]string(nil), DefaultMCPAllowedTools...)
	}
	out.AllowedTools = tools
	return out, nil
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
	mcp, err := NormalizeMCPConfig(ws.MCP)
	if err != nil {
		return AgentSettings{}, err
	}
	return AgentSettings{Projects: projects, Model: model, Role: role, Guardrails: guardrails, MCP: mcp}, nil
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

// MaxWorkflowKitTemplateBytes bounds each configurable workflow-kit template.
const MaxWorkflowKitTemplateBytes = 128 * 1024

// WorkflowKitTemplatesConfig stores optional platform-level overrides for the
// workflow-kit onboarding templates. Empty fields fall back to the embedded
// defaults.
type WorkflowKitTemplatesConfig struct {
	AGENTSMD        string `json:"agents_md,omitempty"`
	SkillMD         string `json:"skill_md,omitempty"`
	OnboardingMD    string `json:"onboarding_issue_md,omitempty"`
	WorkflowGuideMD string `json:"workflow_guide_md,omitempty"`
}

// IsZero reports whether no template override is configured.
func (c *WorkflowKitTemplatesConfig) IsZero() bool {
	if c == nil {
		return true
	}
	return strings.TrimSpace(c.AGENTSMD) == "" &&
		strings.TrimSpace(c.SkillMD) == "" &&
		strings.TrimSpace(c.OnboardingMD) == "" &&
		strings.TrimSpace(c.WorkflowGuideMD) == ""
}

// Document is the single platform configuration object persisted in KV under
// the key "platform" of the <prefix>_config bucket.
type Document struct {
	Revision             int64                       `json:"revision"`
	UpdatedAt            string                      `json:"updated_at,omitempty"`
	Projects             []Project                   `json:"projects"`
	Workers              map[string]WorkerSettings   `json:"workers,omitempty"`
	WorkflowKitTemplates *WorkflowKitTemplatesConfig `json:"workflow_kit_templates,omitempty"`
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
