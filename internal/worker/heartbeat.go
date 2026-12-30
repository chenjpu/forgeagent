package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

type heartbeatRequest = state.WorkerHeartbeat

func (s *Supervisor) snapshotSummary() *state.WorkerSummary {
	sum := &state.WorkerSummary{}
	if resources, err := s.store.Resources(); err == nil {
		for key, rec := range resources {
			if rec.SessionID == "" && rec.Deliveries == 0 && rec.LastCommentID == 0 {
				continue
			}
			parts := splitResourceKey(key)
			sum.Sessions = append(sum.Sessions, state.SessionSummary{
				Key:           key,
				Domain:        parts.domain,
				Number:        parts.number,
				SessionID:     rec.SessionID,
				Title:         rec.Title,
				Deliveries:    rec.Deliveries,
				LastCommentID: rec.LastCommentID,
				UpdatedAt:     rec.UpdatedAt,
			})
		}
		sort.Slice(sum.Sessions, func(i, j int) bool { return sum.Sessions[i].Key < sum.Sessions[j].Key })
	}
	if pending, err := s.store.PendingByKey(); err == nil {
		for key, list := range pending {
			if len(list) == 0 {
				continue
			}
			ps := state.PendingSummary{Key: key, Count: len(list)}
			for _, item := range list {
				ps.Deliveries = append(ps.Deliveries, item.Event.Delivery)
			}
			sum.Pending = append(sum.Pending, ps)
			sum.PendingTotal += len(list)
		}
		sort.Slice(sum.Pending, func(i, j int) bool { return sum.Pending[i].Key < sum.Pending[j].Key })
	}
	s.statsMu.Lock()
	sum.LastReconcileAt = s.reconcile.lastAt
	sum.LastReconcileChecked = s.reconcile.checked
	sum.LastReconcileSubmitted = s.reconcile.submitted
	s.statsMu.Unlock()
	sum.RecentErrors = s.snapshotRecentErrors()
	if s.sched != nil {
		active := s.sched.ActiveKeys()
		n := len(active)
		sum.Processing = &n
		if n > 0 {
			sum.ProcessingKeys = active
		}
	} else {
		zero := 0
		sum.Processing = &zero
	}
	return sum
}

type keyParts struct {
	domain string
	number int
}

func splitResourceKey(key string) keyParts {
	var p keyParts
	// gitea/<project>/<domain>/<number>
	parts := bytes.Split([]byte(key), []byte("/"))
	if len(parts) != 4 {
		return p
	}
	p.domain = string(parts[2])
	for _, c := range parts[3] {
		if c < '0' || c > '9' {
			return p
		}
		p.number = p.number*10 + int(c-'0')
	}
	return p
}

func (s *Supervisor) heartbeatLoop(ctx context.Context, cancel context.CancelFunc) {
	interval := s.cfg.heartbeatInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	host, _ := os.Hostname()
	base := heartbeatRequest{
		WorkerID:        s.cfg.WorkerID,
		Hostname:        host,
		Version:         version.Version,
		StartedAt:       s.started.Format(time.RFC3339),
		IntervalSeconds: int(interval.Seconds()),
	}
	endpoint := s.cfg.RelayURL + "/api/workers/heartbeat"
	registered := false
	token := s.cfg.WorkerTokenValue()
	var (
		lastFailKey        string
		lastFailAt         time.Time
		lastVersionWarning string
	)
	// logFailure rate-limits repeated heartbeat failures (at most once per
	// minute while the same failure repeats) without ever logging the token.
	logFailure := func(key, format string, args ...any) {
		now := s.now()
		if key == lastFailKey && now.Sub(lastFailAt) < time.Minute {
			return
		}
		lastFailKey, lastFailAt = key, now
		s.logf(format, args...)
	}

	send := func() {
		payload := base
		payload.TS = s.now().UTC().Format(time.RFC3339)
		if s.observeOnly.Load() {
			// Observe-only workers report heartbeat/version only and never claim
			// projects or task processing.
			payload.ObserveOnly = true
		} else {
			payload.Projects = s.projectIDs()
			payload.ActiveProjects = s.activeProjectIDs()
			payload.Summary = s.snapshotSummary()
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := s.hb.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				logFailure("network: "+err.Error(), "worker: heartbeat to %s failed: %v", endpoint, err)
			}
			return
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				var info struct {
					Code             string `json:"code"`
					ServerVersion    string `json:"server_version"`
					MinWorkerVersion string `json:"min_worker_version"`
				}
				_ = json.Unmarshal(respBody, &info)
				if info.Code == "unsupported_version" {
					if !s.observeOnly.Load() {
						s.logf("worker: heartbeat rejected by %s: worker version %s is not supported by server %s (minimum %s); upgrade required; entering observe-only mode",
							endpoint, version.Version, info.ServerVersion, info.MinWorkerVersion)
						s.enterObserveOnly()
						registered = false
						return
					}
					// Observe-only already active but relay is older and still rejects
					// it; keep heartbeating without processing tasks.
					logFailure("unsupported_version", "worker: observe-only heartbeat rejected by %s (relay does not accept observe-only heartbeats yet); keeping heartbeat, not processing tasks", endpoint)
					return
				}
				s.logf("worker: heartbeat rejected by %s: HTTP %d (credentials invalid/disabled); stopping worker", endpoint, resp.StatusCode)
				s.heartbeatAuthFailed.Store(true)
				if cancel != nil {
					cancel()
				}
				return
			}
			logFailure("http: "+resp.Status, "worker: heartbeat rejected by %s: HTTP %d", endpoint, resp.StatusCode)
			return
		}
		var ack struct {
			VersionStatus  string `json:"version_status"`
			VersionWarning string `json:"version_warning"`
		}
		if len(respBody) > 0 && json.Unmarshal(respBody, &ack) == nil &&
			(ack.VersionStatus == version.StatusOutdated || ack.VersionStatus == version.StatusUnsupported) &&
			ack.VersionWarning != "" && ack.VersionWarning != lastVersionWarning {
			lastVersionWarning = ack.VersionWarning
			s.logf("worker: NOTICE version compatibility: %s", ack.VersionWarning)
		}
		if !registered || lastFailKey != "" {
			registered = true
			lastFailKey = ""
			if s.observeOnly.Load() {
				s.logf("worker: observe-only heartbeat accepted relay=%s worker_id=%s interval=%s; no task processing",
					s.cfg.RelayURL, s.cfg.WorkerID, interval)
			} else {
				s.logf("worker: heartbeat accepted relay=%s worker_id=%s interval=%s", s.cfg.RelayURL, s.cfg.WorkerID, interval)
			}
		}
	}

	send()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			send()
		}
	}
}
