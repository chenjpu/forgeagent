package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// NotifyOffline best-effort marks this worker offline on relay immediately on
// graceful shutdown or via `forgeagent-worker -offline`. Forced kills cannot
// run this hook and still fall back to the heartbeat TTL.
func NotifyOffline(cfg *Config, logf func(string, ...any)) error {
	if cfg == nil {
		return nil
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	relayURL := strings.TrimRight(strings.TrimSpace(cfg.RelayURL), "/")
	workerID := strings.TrimSpace(cfg.WorkerID)
	if relayURL == "" || workerID == "" {
		return nil
	}
	token := cfg.WorkerTokenValue()
	if token == "" {
		return nil
	}
	body, err := json.Marshal(map[string]string{"worker_id": workerID})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, relayURL+"/api/workers/offline", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		logf("worker: notify offline to %s failed: %v", relayURL, err)
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err = fmt.Errorf("relay returned HTTP %d", resp.StatusCode)
		logf("worker: notify offline to %s rejected: HTTP %d", relayURL, resp.StatusCode)
		return err
	}
	logf("worker: marked offline on relay relay=%s worker_id=%s", relayURL, workerID)
	return nil
}
