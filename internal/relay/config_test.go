package relay

import (
	"testing"
	"time"
)

func TestParseConfigEventStreamDefaultsAndOverrides(t *testing.T) {
	base := `{
		"projects": [{
			"id": "demo", "gitea_url": "https://git.example.com", "repo": "o/r", "webhook_secret": "sec"
		}]
	}`
	cfg, err := ParseConfig([]byte(base))
	if err != nil {
		t.Fatalf("ParseConfig defaults: %v", err)
	}
	if cfg.KVPrefix != "forgeagent" || cfg.PublishDeadline() != 5*time.Second || cfg.DedupeWindow() != 24*time.Hour {
		t.Fatalf("defaults prefix=%q publish=%s dedupe=%s", cfg.KVPrefix, cfg.PublishDeadline(), cfg.DedupeWindow())
	}
	es := cfg.EventStreamConfig()
	if es.Prefix != "forgeagent" || es.EventTTL != 24*time.Hour || es.AckWait != 30*time.Second || es.MaxDeliver != 5 {
		t.Fatalf("EventStreamConfig defaults = %+v", es)
	}
	if cfg.InflightTTL() != 48*time.Hour || cfg.DLQRetention() != 7*24*time.Hour || cfg.SweepPeriod() != 30*time.Second {
		t.Fatalf("journal defaults inflight=%s dlq=%s sweep=%s", cfg.InflightTTL(), cfg.DLQRetention(), cfg.SweepPeriod())
	}

	raw := `{
		"kv_prefix": "demo",
		"dedupe_ttl": "2h",
		"publish_timeout": "1s",
		"event_ttl": "10m",
		"ack_wait": "5s",
		"max_deliver": 3,
		"dlq_ttl": "12h",
		"sweep_interval": "15s",
		"projects": [{
			"id": "demo", "gitea_url": "https://git.example.com", "repo": "o/r", "webhook_secret": "sec"
		}]
	}`
	cfg, err = ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig overrides: %v", err)
	}
	if cfg.PublishDeadline() != time.Second || cfg.DedupeWindow() != 2*time.Hour {
		t.Fatalf("overrides publish=%s dedupe=%s", cfg.PublishDeadline(), cfg.DedupeWindow())
	}
	es = cfg.EventStreamConfig()
	if es.Prefix != "demo" || es.EventTTL != 10*time.Minute || es.AckWait != 5*time.Second || es.MaxDeliver != 3 {
		t.Fatalf("EventStreamConfig overrides = %+v", es)
	}
	if cfg.InflightTTL() != 24*time.Hour+10*time.Minute || cfg.DLQRetention() != 12*time.Hour || cfg.SweepPeriod() != 15*time.Second {
		t.Fatalf("journal overrides inflight=%s dlq=%s sweep=%s", cfg.InflightTTL(), cfg.DLQRetention(), cfg.SweepPeriod())
	}
}

func TestParseConfigAllowsEmptyProjects(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"kv_prefix":"forgeagent","projects":[]}`))
	if err != nil {
		t.Fatalf("ParseConfig empty projects: %v", err)
	}
	if len(cfg.Projects) != 0 {
		t.Fatalf("projects = %d, want 0", len(cfg.Projects))
	}
}

func TestParseConfigRejectsBadEventStreamSettings(t *testing.T) {
	for name, raw := range map[string]string{
		"bad prefix":     `{"kv_prefix":"bad prefix","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"bad publish":    `{"publish_timeout":"nope","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"zero publish":   `{"publish_timeout":"0s","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"bad event_ttl":  `{"event_ttl":"-1s","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"bad ack_wait":   `{"ack_wait":"nope","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"negative max":   `{"max_deliver":-1,"projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"huge max":       `{"max_deliver":1001,"projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"bad dlq_ttl":    `{"dlq_ttl":"0s","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"bad sweep":      `{"sweep_interval":"nope","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
		"bad min_worker": `{"min_worker_version":"nope","projects":[{"id":"demo","repo":"o/r","webhook_secret":"s"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(raw)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}
