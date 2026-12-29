// Package relay implements the webhook ingress: it verifies Gitea HMAC
// signatures, deduplicates deliveries, normalizes events into metadata-only
// events and publishes them to Core NATS. It also exposes the lightweight
// worker heartbeat endpoints used by the future control-plane UI.
package relay

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/version"
)

// Config is the relay JSON configuration.
type Config struct {
	Listen          string `json:"listen"`
	NATSURL         string `json:"nats_url"`
	NATSUsername    string `json:"nats_username,omitempty"`
	NATSPassword    string `json:"nats_password,omitempty"`
	NATSPasswordEnv string `json:"nats_password_env,omitempty"`
	KVPrefix        string `json:"kv_prefix,omitempty"`
	DedupeTTL       string `json:"dedupe_ttl,omitempty"`
	PublishTimeout  string `json:"publish_timeout,omitempty"`
	EventTTL        string `json:"event_ttl,omitempty"`
	AckWait         string `json:"ack_wait,omitempty"`
	MaxDeliver      int    `json:"max_deliver,omitempty"`
	DLQTTL          string `json:"dlq_ttl,omitempty"`
	SweepInterval   string `json:"sweep_interval,omitempty"`
	// MinWorkerVersion is the minimum worker version accepted by heartbeat
	// compatibility checks. Empty uses version.DefaultMinWorkerVersion.
	MinWorkerVersion string          `json:"min_worker_version,omitempty"`
	Projects         []ProjectConfig `json:"projects"`

	dedupeTTL      time.Duration
	natsPassword   string
	publishTimeout time.Duration
	eventTTL       time.Duration
	ackWait        time.Duration
	maxDeliver     int
	dlqTTL         time.Duration
	sweepInterval  time.Duration
	minWorkerVer   string
}

// ProjectConfig maps one project to one Gitea repository and webhook secret.
type ProjectConfig = settings.Project

// DedupeWindow returns the effective dedupe window.
func (c *Config) DedupeWindow() time.Duration { return c.dedupeTTL }

// NATSUsernameValue returns the configured NATS username.
func (c *Config) NATSUsernameValue() string { return strings.TrimSpace(c.NATSUsername) }

// NATSPasswordValue returns the resolved NATS password. Never log it.
func (c *Config) NATSPasswordValue() string { return c.natsPassword }

// NATSURLDisplay returns the server list without userinfo for logs.
func (c *Config) NATSURLDisplay() string { return settings.RedactNATSURL(c.NATSURL) }

// PublishDeadline returns the effective NATS publish timeout.
func (c *Config) PublishDeadline() time.Duration { return c.publishTimeout }

// EventStreamConfig returns the shared JetStream event stream settings.
func (c *Config) EventStreamConfig() eventstream.Config {
	return eventstream.Config{
		Prefix: c.KVPrefix, EventTTL: c.eventTTL, AckWait: c.ackWait, MaxDeliver: c.maxDeliver,
	}
}

// InflightTTL bounds the KV inflight journal (stream TTL plus one day of sweep
// headroom so an expired event can still be moved into the DLQ).
func (c *Config) InflightTTL() time.Duration { return c.eventTTL + 24*time.Hour }

// DLQRetention returns the KV TTL for dead-letter records.
func (c *Config) DLQRetention() time.Duration { return c.dlqTTL }

// SweepPeriod returns how often expired inflight events are swept to the DLQ.
func (c *Config) SweepPeriod() time.Duration { return c.sweepInterval }

// MinWorkerVersionValue returns the effective minimum supported worker version.
func (c *Config) MinWorkerVersionValue() string {
	if c != nil && strings.TrimSpace(c.minWorkerVer) != "" {
		return strings.TrimSpace(c.minWorkerVer)
	}
	return version.DefaultMinWorkerVersion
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

// LoadConfig reads, resolves secrets and validates a relay config file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read relay config %s: %w", path, err)
	}
	return ParseConfig(data)
}

// ParseConfig parses and validates relay config JSON.
func ParseConfig(data []byte) (*Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse relay config: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) validate() error {
	c.Listen = strings.TrimSpace(c.Listen)
	if c.Listen == "" {
		c.Listen = "127.0.0.1:18787"
	}
	c.NATSURL = strings.TrimSpace(c.NATSURL)
	if c.NATSURL == "" {
		c.NATSURL = "nats://127.0.0.1:4222"
	}
	c.NATSUsername = strings.TrimSpace(c.NATSUsername)
	c.NATSPasswordEnv = strings.TrimSpace(c.NATSPasswordEnv)
	c.natsPassword = strings.TrimSpace(c.NATSPassword)
	if c.NATSPasswordEnv != "" {
		pw := os.Getenv(c.NATSPasswordEnv)
		if pw == "" {
			return fmt.Errorf("relay: env %s is empty", c.NATSPasswordEnv)
		}
		c.natsPassword = pw
	}
	c.KVPrefix = strings.TrimSpace(c.KVPrefix)
	if c.KVPrefix == "" {
		c.KVPrefix = "forgeagent"
	}
	if !event.ValidPrefix(c.KVPrefix) {
		return fmt.Errorf("invalid kv_prefix %q (letters, digits, _ and - only, max 48)", c.KVPrefix)
	}
	c.dedupeTTL = 24 * time.Hour
	if s := strings.TrimSpace(c.DedupeTTL); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid dedupe_ttl %q", c.DedupeTTL)
		}
		c.dedupeTTL = d
	}
	var err error
	if c.publishTimeout, err = parsePositiveDuration("publish_timeout", c.PublishTimeout, 5*time.Second); err != nil {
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
	c.MinWorkerVersion = strings.TrimSpace(c.MinWorkerVersion)
	if c.MinWorkerVersion == "" {
		c.MinWorkerVersion = version.DefaultMinWorkerVersion
	}
	if !version.Valid(c.MinWorkerVersion) {
		return fmt.Errorf("invalid min_worker_version %q", c.MinWorkerVersion)
	}
	c.minWorkerVer = c.MinWorkerVersion
	seen := map[string]bool{}
	for i := range c.Projects {
		p := &c.Projects[i]
		p.ID = strings.TrimSpace(p.ID)
		provider, err := settings.NormalizeProvider(p.Provider)
		if err != nil {
			return fmt.Errorf("project %q: %w", p.ID, err)
		}
		p.Provider = provider
		p.Repo = strings.TrimSpace(p.Repo)
		p.GiteaURL = strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
		p.BotUsername = strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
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
		if p.GiteaURL != "" {
			u, err := url.ParseRequestURI(p.GiteaURL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				return fmt.Errorf("project %q has invalid gitea_url", p.ID)
			}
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
	}
	return nil
}
