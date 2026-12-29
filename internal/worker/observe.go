package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

// RunObserveOnly keeps an incompatible worker alive in degraded mode: it only
// sends heartbeats with observe_only=true and never connects NATS, subscribes
// events, acquires project leases, runs reconcile or calls OpenCode.
func RunObserveOnly(ctx context.Context, cfg *Config, logf func(string, ...any)) error {
	if cfg == nil {
		return errors.New("worker config is nil")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	relayURL := strings.TrimRight(strings.TrimSpace(cfg.RelayURL), "/")
	if relayURL == "" {
		return errors.New("observe-only mode requires relay_url")
	}
	endpoint := relayURL + "/api/workers/heartbeat"
	interval := cfg.HeartbeatPeriod()
	if interval <= 0 {
		interval = 15 * time.Second
	}
	host, _ := os.Hostname()
	started := time.Now().UTC().Format(time.RFC3339)
	token := cfg.WorkerTokenValue()
	client := &http.Client{Timeout: 10 * time.Second}

	var (
		lastFailKey string
		lastFailAt  time.Time
		accepted    bool
		lastWarning string
	)
	logFailure := func(key, format string, args ...any) {
		now := time.Now()
		if key == lastFailKey && now.Sub(lastFailAt) < time.Minute {
			return
		}
		lastFailKey, lastFailAt = key, now
		logf(format, args...)
	}

	send := func() error {
		payload := state.WorkerHeartbeat{
			WorkerID:        cfg.WorkerID,
			Hostname:        host,
			Version:         version.Version,
			StartedAt:       started,
			IntervalSeconds: int(interval.Seconds()),
			ObserveOnly:     true,
			TS:              time.Now().UTC().Format(time.RFC3339),
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				logFailure("network: "+err.Error(), "worker: observe-only heartbeat to %s failed: %v", endpoint, err)
			}
			return nil
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			var ack struct {
				VersionStatus  string `json:"version_status"`
				VersionWarning string `json:"version_warning"`
			}
			_ = json.Unmarshal(respBody, &ack)
			if ack.VersionWarning != "" && ack.VersionWarning != lastWarning {
				lastWarning = ack.VersionWarning
				logf("worker: WARNING %s", ack.VersionWarning)
			}
			if !accepted {
				accepted = true
				lastFailKey = ""
				logf("worker: observe-only heartbeat accepted relay=%s worker_id=%s; no NATS subscription/project lease/task processing",
					cfg.RelayURL, cfg.WorkerID)
			}
			return nil
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			var info struct {
				Code             string `json:"code"`
				ServerVersion    string `json:"server_version"`
				MinWorkerVersion string `json:"min_worker_version"`
			}
			_ = json.Unmarshal(respBody, &info)
			if info.Code == "unsupported_version" {
				// Older relay does not accept observe_only yet; keep heartbeating
				// without processing tasks until relay is upgraded.
				logFailure("unsupported_version", "worker: observe-only heartbeat rejected by %s (relay does not accept observe-only heartbeats yet); keeping heartbeat, not processing tasks", endpoint)
				return nil
			}
			if resp.StatusCode == http.StatusForbidden {
				return fmt.Errorf("observe-only heartbeat rejected by %s: HTTP %d (worker token disabled or worker_id mismatch)", endpoint, resp.StatusCode)
			}
			return fmt.Errorf("observe-only heartbeat rejected by %s: HTTP %d (worker token invalid)", endpoint, resp.StatusCode)
		}
		logFailure("http: "+resp.Status, "worker: observe-only heartbeat rejected by %s: HTTP %d", endpoint, resp.StatusCode)
		return nil
	}

	if err := send(); err != nil {
		return err
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if err := send(); err != nil {
				return err
			}
		}
	}
}
