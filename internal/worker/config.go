// Package worker implements the event worker/supervisor: it consumes events
// from Core NATS queue groups, evaluates human-AI collaboration triggers
// against authoritative Gitea data, drives per-resource OpenCode sessions and
// posts replies back to Gitea.
package worker

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/settings"
)

// Config is the worker JSON configuration.
type Config struct {
	ControlURL        string           `json:"control_url,omitempty"`
	WorkerToken       string           `json:"worker_token,omitempty"`
	WorkerTokenEnv    string           `json:"worker_token_env,omitempty"`
	NATSURL           string           `json:"nats_url"`
	NATSUsername      string           `json:"nats_username,omitempty"`
	NATSPassword      string           `json:"nats_password,omitempty"`
	NATSPasswordEnv   string           `json:"nats_password_env,omitempty"`
	KVPrefix          string           `json:"kv_prefix,omitempty"`
	RelayURL          string           `json:"relay_url,omitempty"`
	WorkerID          string           `json:"worker_id,omitempty"`
	WorkerIDFile      string           `json:"-"`
	HeartbeatInterval string           `json:"heartbeat_interval,omitempty"`
	StateStore        string           `json:"state_store,omitempty"`
	StateFile         string           `json:"state_file,omitempty"`
	ReconcileInterval string           `json:"reconcile_interval,omitempty"`
	ReconcileLookback string           `json:"reconcile_lookback,omitempty"`
	ReconcileOnStart  bool             `json:"reconcile_on_start,omitempty"`
	EventTTL          string           `json:"event_ttl,omitempty"`
	AckWait           string           `json:"ack_wait,omitempty"`
	MaxDeliver        int              `json:"max_deliver,omitempty"`
	DLQTTL            string           `json:"dlq_ttl,omitempty"`
	SweepInterval     string           `json:"sweep_interval,omitempty"`
	WorkspaceRoot     string           `json:"workspace_root,omitempty"`
	OpenCode          OpenCodeConfig   `json:"opencode"`
	Retry             RetryConfig      `json:"retry"`
	Guardrails        GuardrailsConfig `json:"guardrails,omitempty"`
	// ContextMaxTurns and ContextMaxAge bound one OpenCode session generation
	// before the worker rotates to a fresh session from Gitea context.
	ContextMaxTurns int             `json:"context_max_turns,omitempty"`
	ContextMaxAge   string          `json:"context_max_age,omitempty"`
	Projects        []ProjectConfig `json:"projects"`

	heartbeatInterval time.Duration
	waitTimeout       time.Duration
	retryBackoff      time.Duration
	contextMaxTurns   int
	contextMaxAge     time.Duration
	reconcileInterval time.Duration
	reconcileLookback time.Duration
	eventTTL          time.Duration
	ackWait           time.Duration
	maxDeliver        int
	dlqTTL            time.Duration
	sweepInterval     time.Duration
	inflightTTL       time.Duration
	stateStoreKind    string
	workspaceRoot     string
	workerToken       string
	natsPassword      string
	guardrails        guardrailsSettings
}

// GuardrailsConfig is shared with the platform's per-agent settings.
type GuardrailsConfig = settings.GuardrailsConfig

type guardrailsSettings struct {
	disable            bool
	maxConcurrent      int
	minTriggerInterval time.Duration
	maxPerMinute       int
	maxPerDay          int
	maxFailures        int
	cooldown           time.Duration
}

// WorkerTokenValue returns the resolved agent token. Callers must never log it.
func (c *Config) WorkerTokenValue() string { return c.workerToken }

// NATSUsernameValue returns the configured NATS username.
func (c *Config) NATSUsernameValue() string { return strings.TrimSpace(c.NATSUsername) }

// NATSPasswordValue returns the resolved NATS password. Never log it.
func (c *Config) NATSPasswordValue() string { return c.natsPassword }

// NATSURLDisplay returns the server list without userinfo for logs.
func (c *Config) NATSURLDisplay() string { return settings.RedactNATSURL(c.NATSURL) }

// IsRegistrationMode reports whether the worker bootstraps shared connection
// settings from the control plane via control_url instead of a hand-written
// local worker.json.
func (c *Config) IsRegistrationMode() bool { return strings.TrimSpace(c.ControlURL) != "" }

// LegacyCompatWarning returns a non-empty migration warning for hand-written
// local configs that do not use the registered agent flow.
func (c *Config) LegacyCompatWarning() string {
	if c.IsRegistrationMode() {
		return ""
	}
	if c.workerToken == "" {
		return "legacy local worker.json mode (no control_url): heartbeats carry no worker token and will be rejected by relay; create an agent and use the exported registration config"
	}
	return "legacy local worker.json mode (no control_url): shared connection settings are local; create an agent and use the exported registration config"
}

// OpenCodeConfig configures the local/remote OpenCode v2 endpoint.
type OpenCodeConfig struct {
	URL         string                    `json:"url"`
	Password    string                    `json:"password,omitempty"`
	PasswordEnv string                    `json:"password_env,omitempty"`
	Agent       string                    `json:"agent,omitempty"`
	Model       string                    `json:"model,omitempty"`
	WaitTimeout string                    `json:"wait_timeout,omitempty"`
	ToolProfile string                    `json:"tool_profile,omitempty"`
	Permissions []settings.PermissionRule `json:"permissions,omitempty"`
}

// RetryConfig controls scheduler retries per wake-up.
type RetryConfig struct {
	MaxAttempts int    `json:"max_attempts"`
	Backoff     string `json:"backoff"`
}

// ProjectConfig binds one project to a Gitea repository and trigger rules.
type ProjectConfig = settings.Project

// Triggers defines generic human-AI collaboration wake-up rules.
type Triggers = settings.Triggers

// WaitTimeout returns the effective per-prompt timeout.
func (c *Config) WaitTimeout() time.Duration { return c.waitTimeout }

// RetryBackoff returns the effective retry delay.
func (c *Config) RetryBackoff() time.Duration { return c.retryBackoff }

// ContextTurnLimit returns the per-session turn rotation threshold.
func (c *Config) ContextTurnLimit() int { return c.contextMaxTurns }

// ContextAgeLimit returns the per-session age rotation threshold.
func (c *Config) ContextAgeLimit() time.Duration { return c.contextMaxAge }

// HeartbeatPeriod returns the effective heartbeat interval.
func (c *Config) HeartbeatPeriod() time.Duration { return c.heartbeatInterval }

// StateStoreKind returns "jetstream" (default) or "file".
func (c *Config) StateStoreKind() string { return c.stateStoreKind }

// WorkspaceRootPath returns the absolute workspace root, or "" when workspace
// management is disabled.
func (c *Config) WorkspaceRootPath() string { return c.workspaceRoot }

// ReconcilePeriod returns the periodic reconcile interval (0 disables it).
func (c *Config) ReconcilePeriod() time.Duration { return c.reconcileInterval }

// ReconcileWindow returns how far back reconcile scans updated resources.
func (c *Config) ReconcileWindow() time.Duration { return c.reconcileLookback }

// EventStreamConfig returns the shared JetStream event stream settings.
func (c *Config) EventStreamConfig() eventstream.Config {
	return eventstream.Config{
		Prefix: c.KVPrefix, EventTTL: c.eventTTL, AckWait: c.ackWait, MaxDeliver: c.maxDeliver,
	}
}

// InflightTTL bounds the KV inflight journal (stream TTL plus one day of sweep
// headroom so an expired event can still be moved into the DLQ). A bootstrap
// response from the control plane may override the computed default.
func (c *Config) InflightTTL() time.Duration {
	if c.inflightTTL > 0 {
		return c.inflightTTL
	}
	return c.eventTTL + 24*time.Hour
}

// DLQRetention returns the KV TTL for dead-letter records.
func (c *Config) DLQRetention() time.Duration { return c.dlqTTL }

// SweepPeriod returns how often expired inflight events are swept to the DLQ.
func (c *Config) SweepPeriod() time.Duration { return c.sweepInterval }

func parseGuardrailsSettings(raw *settings.GuardrailsConfig) (guardrailsSettings, error) {
	if raw == nil {
		raw = &settings.GuardrailsConfig{}
	}
	norm, err := settings.NormalizeGuardrails(raw)
	if err != nil {
		return guardrailsSettings{}, err
	}
	if norm == nil || norm.Disable {
		return guardrailsSettings{disable: true}, nil
	}
	s := guardrailsSettings{
		maxConcurrent: norm.MaxConcurrentTurns,
		maxPerMinute:  norm.MaxTriggersPerMinute,
		maxPerDay:     norm.MaxTriggersPerDay,
		maxFailures:   norm.MaxConsecutiveFailures,
	}
	if s.minTriggerInterval, err = time.ParseDuration(norm.MinTriggerInterval); err != nil {
		return guardrailsSettings{}, fmt.Errorf("invalid guardrails.min_trigger_interval %q", norm.MinTriggerInterval)
	}
	if s.cooldown, err = time.ParseDuration(norm.Cooldown); err != nil {
		return guardrailsSettings{}, fmt.Errorf("invalid guardrails.cooldown %q", norm.Cooldown)
	}
	return s, nil
}

func (c *Config) parseGuardrails() error {
	s, err := parseGuardrailsSettings(&c.Guardrails)
	if err != nil {
		return err
	}
	c.guardrails = s
	return nil
}

// mergeGuardrails treats the local worker.json profile as a hard safety ceiling
// and the online agent profile as an additional restriction: an agent can make
// limits stricter, but cannot loosen the local machine ceiling.
func mergeGuardrails(local, agent guardrailsSettings) guardrailsSettings {
	if local.disable || agent.disable {
		// Local disable disables guardrails for tests/special machines; an
		// online disable is honored as the operator's explicit choice.
		return guardrailsSettings{disable: true}
	}
	out := local
	out.maxConcurrent = minPositive(local.maxConcurrent, agent.maxConcurrent)
	out.minTriggerInterval = maxDuration(local.minTriggerInterval, agent.minTriggerInterval)
	out.maxPerMinute = minPositive(local.maxPerMinute, agent.maxPerMinute)
	out.maxPerDay = minPositive(local.maxPerDay, agent.maxPerDay)
	out.maxFailures = minPositive(local.maxFailures, agent.maxFailures)
	out.cooldown = maxDuration(local.cooldown, agent.cooldown)
	return out
}

func minPositive(a, b int) int {
	if a <= 0 {
		return b
	}
	if b <= 0 || a < b {
		return a
	}
	return b
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

func parsePositiveDuration(name, raw string, def time.Duration) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid %s %q", name, raw)
	}
	return d, nil
}

// WorkerIDFileName is the local identity file created in the worker's launch
// directory (its working directory) when worker.json does not set worker_id.
// Keeping the id in the launch directory makes online worker settings in the
// platform document survive process restarts.
const WorkerIDFileName = ".forgeagent-worker-id"

// LoadConfig reads and validates a worker config file. When worker_id is not
// set explicitly, a stable id is read from (or generated and persisted to)
// WorkerIDFileName in the current working directory, i.e. the directory the
// worker command was started from.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read worker config %s: %w", path, err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		return nil, err
	}
	if cfg.WorkerID == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve worker working directory: %w", err)
		}
		id, file, err := loadOrCreateWorkerID(wd)
		if err != nil {
			return nil, err
		}
		cfg.WorkerID = id
		cfg.WorkerIDFile = file
	}
	return cfg, nil
}

// loadOrCreateWorkerID reads the persisted worker id from dir, generating and
// atomically creating the file on first start.
func loadOrCreateWorkerID(dir string) (id, path string, err error) {
	path = filepath.Join(dir, WorkerIDFileName)
	data, err := os.ReadFile(path)
	if err == nil {
		id, nerr := settings.NormalizeWorkerID(string(data))
		if nerr != nil {
			return "", path, fmt.Errorf("invalid worker id in %s: %w", path, nerr)
		}
		return id, path, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", path, fmt.Errorf("read worker id file %s: %w", path, err)
	}
	id, err = generateWorkerID()
	if err != nil {
		return "", path, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// Another worker starting in the same directory won the race; use its id.
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return "", path, fmt.Errorf("read worker id file %s: %w", path, rerr)
		}
		id, nerr := settings.NormalizeWorkerID(string(data))
		if nerr != nil {
			return "", path, fmt.Errorf("invalid worker id in %s: %w", path, nerr)
		}
		return id, path, nil
	}
	if err != nil {
		return "", path, fmt.Errorf("create worker id file %s (set worker_id explicitly if the working directory is read-only): %w", path, err)
	}
	if _, err := f.WriteString(id + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", path, fmt.Errorf("write worker id file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", path, fmt.Errorf("close worker id file %s: %w", path, err)
	}
	return id, path, nil
}

// generateWorkerID returns a host-scoped id with random suffix, e.g.
// "desktop-9c1f4e2a7b3d".
func generateWorkerID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate worker id: %w", err)
	}
	host, _ := os.Hostname()
	host = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, strings.TrimSpace(host))
	host = strings.Trim(host, "-.")
	if host == "" {
		host = "worker"
	}
	if len(host) > 48 {
		host = host[:48]
	}
	return fmt.Sprintf("%s-%s", host, hex.EncodeToString(b[:])), nil
}

// ParseConfig parses and validates worker config JSON.
func ParseConfig(data []byte) (*Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse worker config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate applies defaults, resolves secrets from the environment and checks
// the configuration.
func (c *Config) Validate() error {
	var err error
	if strings.TrimSpace(c.NATSURL) == "" {
		c.NATSURL = "nats://127.0.0.1:4222"
	}
	c.NATSURL = strings.TrimSpace(c.NATSURL)
	c.NATSUsername = strings.TrimSpace(c.NATSUsername)
	c.NATSPasswordEnv = strings.TrimSpace(c.NATSPasswordEnv)
	c.natsPassword = strings.TrimSpace(c.NATSPassword)
	if c.NATSPasswordEnv != "" {
		pw := os.Getenv(c.NATSPasswordEnv)
		if pw == "" {
			return fmt.Errorf("worker: env %s is empty", c.NATSPasswordEnv)
		}
		c.natsPassword = pw
	} else if c.natsPassword == "" {
		// Convention for exported worker packages: NATS auth password comes from
		// FORGEAGENT_NATS_PASSWORD; absent on unauthenticated NATS clusters.
		c.natsPassword = strings.TrimSpace(os.Getenv("FORGEAGENT_NATS_PASSWORD"))
	}
	c.KVPrefix = strings.TrimSpace(c.KVPrefix)
	if c.KVPrefix == "" {
		c.KVPrefix = "forgeagent"
	}
	if !event.ValidPrefix(c.KVPrefix) {
		return fmt.Errorf("invalid kv_prefix %q (letters, digits, _ and - only, max 48)", c.KVPrefix)
	}
	c.stateStoreKind = strings.ToLower(strings.TrimSpace(c.StateStore))
	if c.stateStoreKind == "" {
		c.stateStoreKind = "jetstream"
	}
	if c.stateStoreKind != "jetstream" && c.stateStoreKind != "file" {
		return fmt.Errorf("invalid state_store %q (want jetstream or file)", c.StateStore)
	}
	c.ControlURL = strings.TrimRight(strings.TrimSpace(c.ControlURL), "/")
	if c.ControlURL != "" {
		u, err := url.ParseRequestURI(c.ControlURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("invalid control_url %q", c.ControlURL)
		}
		if c.stateStoreKind == "file" {
			return errors.New("state_store \"file\" is not supported with control_url (registration mode requires JetStream KV)")
		}
	}
	if err := c.resolveWorkerToken(); err != nil {
		return err
	}
	if c.IsRegistrationMode() && c.workerToken == "" {
		return errors.New("control_url requires worker_token or worker_token_env")
	}
	if c.stateStoreKind == "file" && strings.TrimSpace(c.StateFile) == "" {
		c.StateFile = "./var/worker-state.json"
	}
	c.reconcileInterval = 5 * time.Minute
	if s := strings.TrimSpace(c.ReconcileInterval); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			return fmt.Errorf("invalid reconcile_interval %q", c.ReconcileInterval)
		}
		c.reconcileInterval = d
	}
	c.reconcileLookback = 24 * time.Hour
	if s := strings.TrimSpace(c.ReconcileLookback); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid reconcile_lookback %q", c.ReconcileLookback)
		}
		c.reconcileLookback = d
	}
	c.RelayURL = strings.TrimRight(strings.TrimSpace(c.RelayURL), "/")
	if c.RelayURL != "" {
		u, err := url.ParseRequestURI(c.RelayURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("invalid relay_url %q", c.RelayURL)
		}
	}
	if strings.TrimSpace(c.WorkerID) != "" {
		id, err := settings.NormalizeWorkerID(c.WorkerID)
		if err != nil {
			return fmt.Errorf("worker_id: %w", err)
		}
		c.WorkerID = id
	}
	if c.heartbeatInterval, err = parsePositiveDuration("heartbeat_interval", c.HeartbeatInterval, 15*time.Second); err != nil {
		return err
	}
	if c.eventTTL, err = parsePositiveDuration("event_ttl", c.EventTTL, 24*time.Hour); err != nil {
		return err
	}
	if c.ackWait, err = parsePositiveDuration("ack_wait", c.AckWait, 30*time.Second); err != nil {
		return err
	}
	if c.MaxDeliver < 0 || c.MaxDeliver > 1000 {
		return fmt.Errorf("invalid max_deliver %d (want 1-1000)", c.MaxDeliver)
	}
	c.maxDeliver = c.MaxDeliver
	if c.maxDeliver == 0 {
		c.maxDeliver = 5
	}
	if c.dlqTTL, err = parsePositiveDuration("dlq_ttl", c.DLQTTL, 7*24*time.Hour); err != nil {
		return err
	}
	if c.sweepInterval, err = parsePositiveDuration("sweep_interval", c.SweepInterval, 30*time.Second); err != nil {
		return err
	}

	c.WorkspaceRoot = strings.TrimSpace(c.WorkspaceRoot)
	if c.WorkspaceRoot != "" {
		abs, err := filepath.Abs(c.WorkspaceRoot)
		if err != nil {
			return fmt.Errorf("invalid workspace_root %q: %w", c.WorkspaceRoot, err)
		}
		c.workspaceRoot = filepath.Clean(abs)
	}

	c.OpenCode.URL = strings.TrimRight(strings.TrimSpace(c.OpenCode.URL), "/")
	if c.OpenCode.URL == "" {
		c.OpenCode.URL = "http://127.0.0.1:28894"
	}
	u, err := url.ParseRequestURI(c.OpenCode.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid opencode.url %q", c.OpenCode.URL)
	}
	if strings.TrimSpace(c.OpenCode.Agent) == "" {
		c.OpenCode.Agent = "general"
	}
	if c.OpenCode.Model, err = settings.NormalizeModel(c.OpenCode.Model); err != nil {
		return fmt.Errorf("opencode.model: %w", err)
	}
	c.waitTimeout = 3 * time.Minute
	if s := strings.TrimSpace(c.OpenCode.WaitTimeout); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid opencode.wait_timeout %q", c.OpenCode.WaitTimeout)
		}
		c.waitTimeout = d
	}
	if c.OpenCode.ToolProfile, c.OpenCode.Permissions, err = settings.NormalizeToolPolicy(c.OpenCode.ToolProfile, c.OpenCode.Permissions); err != nil {
		return fmt.Errorf("opencode tool policy: %w", err)
	}
	if err := c.resolveOpenCodePassword(); err != nil {
		return err
	}

	if c.Retry.MaxAttempts < 1 {
		c.Retry.MaxAttempts = 3
	}
	c.retryBackoff = 2 * time.Second
	if s := strings.TrimSpace(c.Retry.Backoff); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			return fmt.Errorf("invalid retry.backoff %q", c.Retry.Backoff)
		}
		c.retryBackoff = d
	}
	c.contextMaxTurns = 20
	if c.ContextMaxTurns < 0 {
		return fmt.Errorf("invalid context_max_turns %d", c.ContextMaxTurns)
	} else if c.ContextMaxTurns > 0 {
		c.contextMaxTurns = c.ContextMaxTurns
	}
	c.contextMaxAge = 72 * time.Hour
	if s := strings.TrimSpace(c.ContextMaxAge); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid context_max_age %q", c.ContextMaxAge)
		}
		c.contextMaxAge = d
	}
	if err := c.parseGuardrails(); err != nil {
		return err
	}

	if len(c.Projects) == 0 && !c.IsRegistrationMode() {
		return errors.New("worker config needs at least one project")
	}
	seen := map[string]bool{}
	for i := range c.Projects {
		p := &c.Projects[i]
		p.ID = strings.TrimSpace(p.ID)
		p.Repo = strings.TrimSpace(p.Repo)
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
		p.BotUsername = strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
		p.Agent = strings.TrimSpace(p.Agent)
		if !event.ValidProject(p.ID) {
			return fmt.Errorf("project[%d] id %q is not a valid subject token", i, p.ID)
		}
		if seen[p.ID] {
			return fmt.Errorf("duplicate project id %q", p.ID)
		}
		seen[p.ID] = true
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
		if err := normalizeProjectWorkspace(p, c.workspaceRoot, c.OpenCode); err != nil {
			return err
		}
		normalizeTriggers(&p.Triggers)
	}
	return nil
}

// normalizeProjectWorkspace trims and validates project workdir, tool policy
// and publish settings against the worker's workspace root and defaults.
func normalizeProjectWorkspace(p *ProjectConfig, workspaceRoot string, opencode OpenCodeConfig) error {
	p.Workdir = strings.TrimSpace(p.Workdir)
	if err := settings.ValidateWorkdir(p.Workdir); err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	if p.Workdir != "" && !filepath.IsAbs(p.Workdir) && workspaceRoot == "" {
		return fmt.Errorf("project %q: relative workdir %q requires workspace_root", p.ID, p.Workdir)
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
	publish, err := settings.NormalizePublishConfig(p.Publish)
	if err != nil {
		return fmt.Errorf("project %q: %w", p.ID, err)
	}
	p.Publish = publish
	if !publish.Enabled {
		return nil
	}
	dir, err := resolveWorkspaceDirectory(p, workspaceRoot)
	if err != nil {
		return err
	}
	if dir == "" {
		return fmt.Errorf("project %q: publish.enabled requires workspace_root or an absolute workdir", p.ID)
	}
	effProfile, effRules := effectiveToolPolicy(p.ToolProfile, p.Permissions, opencode.ToolProfile, opencode.Permissions)
	if !permissionsAllow(buildSessionPermissions(effProfile, effRules, dir), "edit", "*") {
		return fmt.Errorf("project %q: publish.enabled requires tool permissions allowing edit (use tool_profile read_write, or custom with an edit allow rule)", p.ID)
	}
	return nil
}

// resolveWorkerToken resolves the worker agent token from worker_token_env
// (preferred) or the literal worker_token. The token is never logged.
func (c *Config) resolveWorkerToken() error {
	c.WorkerToken = strings.TrimSpace(c.WorkerToken)
	c.WorkerTokenEnv = strings.TrimSpace(c.WorkerTokenEnv)
	c.workerToken = ""
	if c.WorkerTokenEnv != "" {
		token := strings.TrimSpace(os.Getenv(c.WorkerTokenEnv))
		if token == "" {
			return fmt.Errorf("worker_token_env: env %s is empty", c.WorkerTokenEnv)
		}
		c.workerToken = token
		return nil
	}
	if c.WorkerToken != "" {
		c.workerToken = c.WorkerToken
	}
	return nil
}

// resolveWorkerTokens resolves the Gitea credentials used by a worker. The
// dedicated bot account credential (bot_token) is preferred for backend
// operations; legacy configs that only set token keep working by falling back
// to the operator token.
func resolveWorkerTokens(p *ProjectConfig) error {
	p.Token = strings.TrimSpace(p.Token)
	p.BotToken = strings.TrimSpace(p.BotToken)
	if p.BotToken == "" {
		p.BotToken = p.Token
	}
	if p.BotToken == "" {
		return fmt.Errorf("project %q: Gitea bot token is required (bot_token or token)", p.ID)
	}
	return nil
}

// workerGiteaToken returns the credential used for worker Gitea API calls.
func workerGiteaToken(p *ProjectConfig) string {
	if token := strings.TrimSpace(p.BotToken); token != "" {
		return token
	}
	return strings.TrimSpace(p.Token)
}

func (c *Config) resolveOpenCodePassword() error {
	if c.OpenCode.PasswordEnv != "" {
		pw := os.Getenv(c.OpenCode.PasswordEnv)
		if pw == "" {
			return fmt.Errorf("opencode: env %s is empty", c.OpenCode.PasswordEnv)
		}
		c.OpenCode.Password = pw
		return nil
	}
	if c.OpenCode.Password != "" {
		return nil
	}
	if opencode.IsLoopbackURL(c.OpenCode.URL) {
		pw, err := opencode.LoadLocalPassword()
		if err != nil {
			return fmt.Errorf("resolve local OpenCode password: %w", err)
		}
		c.OpenCode.Password = pw
		return nil
	}
	return errors.New("remote OpenCode requires opencode.password or opencode.password_env")
}

// NormalizeTriggers canonicalises trigger rules (lower-case mentions and
// slash commands, de-duplicated labels). It is exported for the control plane
// so config edits follow the same rules as worker startup.
func NormalizeTriggers(t *Triggers) { settings.NormalizeTriggers(t) }

func normalizeTriggers(t *Triggers) { settings.NormalizeTriggers(t) }
