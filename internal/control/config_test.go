package control

import (
	"testing"
	"time"
)

func TestParseConfigEventStreamDefaultsAndOverrides(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"admin_password":"pw"}`))
	if err != nil {
		t.Fatalf("ParseConfig defaults: %v", err)
	}
	if cfg.KVPrefix != "forgeagent" || cfg.PublishDeadline() != 5*time.Second {
		t.Fatalf("defaults prefix=%q publish=%s", cfg.KVPrefix, cfg.PublishDeadline())
	}
	es := cfg.EventStreamConfig()
	if es.Prefix != "forgeagent" || es.EventTTL != 24*time.Hour || es.AckWait != 30*time.Second || es.MaxDeliver != 5 {
		t.Fatalf("EventStreamConfig defaults = %+v", es)
	}
	if cfg.InflightTTL() != 48*time.Hour || cfg.DLQRetention() != 7*24*time.Hour || cfg.SweepPeriod() != 30*time.Second {
		t.Fatalf("journal defaults inflight=%s dlq=%s sweep=%s", cfg.InflightTTL(), cfg.DLQRetention(), cfg.SweepPeriod())
	}

	cfg, err = ParseConfig([]byte(`{
		"kv_prefix": "demo",
		"publish_timeout": "1s",
		"event_ttl": "10m",
		"ack_wait": "5s",
		"max_deliver": 2,
		"dlq_ttl": "12h",
		"sweep_interval": "15s",
		"admin_password_env": "TEST_CONTROL_PASSWORD"
	}`))
	if err == nil {
		t.Fatal("expected empty password env error")
	}
	t.Setenv("TEST_CONTROL_PASSWORD", "env-pw")
	cfg, err = ParseConfig([]byte(`{
		"kv_prefix": "demo",
		"publish_timeout": "1s",
		"event_ttl": "10m",
		"ack_wait": "5s",
		"max_deliver": 2,
		"dlq_ttl": "12h",
		"sweep_interval": "15s",
		"admin_password_env": "TEST_CONTROL_PASSWORD"
	}`))
	if err != nil {
		t.Fatalf("ParseConfig overrides: %v", err)
	}
	if cfg.AdminPasswordValue() != "env-pw" || cfg.PublishDeadline() != time.Second {
		t.Fatalf("resolved admin/publish mismatch")
	}
	es = cfg.EventStreamConfig()
	if es.Prefix != "demo" || es.EventTTL != 10*time.Minute || es.AckWait != 5*time.Second || es.MaxDeliver != 2 {
		t.Fatalf("EventStreamConfig overrides = %+v", es)
	}
	if cfg.InflightTTL() != 24*time.Hour+10*time.Minute || cfg.DLQRetention() != 12*time.Hour || cfg.SweepPeriod() != 15*time.Second {
		t.Fatalf("journal overrides inflight=%s dlq=%s sweep=%s", cfg.InflightTTL(), cfg.DLQRetention(), cfg.SweepPeriod())
	}
}

func TestParseConfigRejectsBadEventStreamSettings(t *testing.T) {
	for name, raw := range map[string]string{
		"bad prefix":    `{"admin_password":"pw","kv_prefix":"bad prefix"}`,
		"bad publish":   `{"admin_password":"pw","publish_timeout":"nope"}`,
		"zero publish":  `{"admin_password":"pw","publish_timeout":"0s"}`,
		"bad event_ttl": `{"admin_password":"pw","event_ttl":"-1s"}`,
		"bad ack_wait":  `{"admin_password":"pw","ack_wait":"nope"}`,
		"negative max":  `{"admin_password":"pw","max_deliver":-1}`,
		"huge max":      `{"admin_password":"pw","max_deliver":1001}`,
		"bad dlq_ttl":   `{"admin_password":"pw","dlq_ttl":"0s"}`,
		"bad sweep":     `{"admin_password":"pw","sweep_interval":"nope"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(raw)); err == nil {
				t.Fatal("expected config error")
			}
		})
	}
}
