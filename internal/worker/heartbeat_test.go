package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/state"
)

func newHeartbeatTestSupervisor(t *testing.T, token, relayURL string, logf func(string, ...any)) *Supervisor {
	t.Helper()
	fs, err := state.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		WorkerID:          "worker-1",
		RelayURL:          relayURL,
		workerToken:       token,
		heartbeatInterval: 5 * time.Millisecond,
	}
	return &Supervisor{
		cfg:     cfg,
		store:   state.NewFileStore(fs),
		logf:    logf,
		now:     func() time.Time { return time.Now().UTC() },
		started: time.Now().UTC(),
		hb:      &http.Client{Timeout: time.Second},
	}
}

func TestHeartbeatLoopSendsBearerToken(t *testing.T) {
	const token = "agent-heartbeat-token"
	var (
		mu       sync.Mutex
		auths    []string
		payloads []map[string]any
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workers/heartbeat" {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		payloads = append(payloads, payload)
		n := len(auths)
		mu.Unlock()
		if n > 32 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	logs := &logBuffer{}
	sup := newHeartbeatTestSupervisor(t, token, ts.URL, logs.logf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.heartbeatLoop(ctx, cancel)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(auths)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("heartbeat did not reach test server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	for i, got := range auths {
		if got != "Bearer "+token {
			t.Fatalf("heartbeat %d Authorization = %q, want bearer token", i, got)
		}
		if payloads[i]["worker_id"] != "worker-1" {
			t.Fatalf("heartbeat %d payload = %+v", i, payloads[i])
		}
	}
	if strings.Contains(logs.String(), token) {
		t.Fatalf("worker logs leaked heartbeat token: %s", logs.String())
	}
}

func TestHeartbeatLoopRateLimitsFailureLogsAndHidesToken(t *testing.T) {
	const token = "agent-heartbeat-secret"
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer ts.Close()

	logs := &logBuffer{}
	sup := newHeartbeatTestSupervisor(t, token, ts.URL, logs.logf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.heartbeatLoop(ctx, cancel)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("heartbeat did not retry against test server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	if got := logs.String(); strings.Count(got, "heartbeat rejected") != 1 || !strings.Contains(got, "HTTP 500") {
		t.Fatalf("failure log not rate-limited as expected: %s", got)
	}
	if strings.Contains(logs.String(), token) {
		t.Fatalf("worker logs leaked heartbeat token: %s", logs.String())
	}
}

func TestHeartbeatLoopLegacyModeOmitsAuthorization(t *testing.T) {
	var (
		mu      sync.Mutex
		present bool
		calls   int
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		if calls == 1 {
			_, present = r.Header["Authorization"]
		}
		mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()

	logs := &logBuffer{}
	sup := newHeartbeatTestSupervisor(t, "", ts.URL, logs.logf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.heartbeatLoop(ctx, cancel)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("heartbeat did not reach test server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if present {
		t.Fatal("legacy heartbeat without token must omit Authorization header")
	}
}

func TestHeartbeatLoopStopsOnAuthRejection(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer ts.Close()
	logs := &logBuffer{}
	sup := newHeartbeatTestSupervisor(t, "bad-token", ts.URL, logs.logf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.heartbeatLoop(ctx, cancel)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat loop did not stop on HTTP 401")
	}
	if ctx.Err() == nil {
		t.Fatal("HTTP 401 heartbeat rejection must cancel the worker context")
	}
	if !sup.HeartbeatAuthFailed() {
		t.Fatal("HTTP 401 heartbeat rejection must mark auth failure for main shutdown")
	}
	if got := logs.String(); !strings.Contains(got, "HTTP 401") || !strings.Contains(got, "stopping worker") {
		t.Fatalf("unexpected logs: %s", got)
	}
}

func TestHeartbeatLoopEntersObserveOnlyOnUnsupportedVersion(t *testing.T) {
	var (
		mu       sync.Mutex
		payloads []map[string]any
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		payloads = append(payloads, payload)
		first := len(payloads) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"unsupported_version","error":"worker version 0.2.0 is below minimum supported version 0.3.0","server_version":"0.3.0","min_worker_version":"0.3.0","worker_version":"0.2.0"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"version_status":"unsupported","version_warning":"version incompatible, observe only"}`))
	}))
	defer ts.Close()
	logs := &logBuffer{}
	sup := newHeartbeatTestSupervisor(t, "secret-token", ts.URL, logs.logf)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.heartbeatLoop(ctx, cancel)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(payloads)
		mu.Unlock()
		if n >= 2 && sup.observeOnly.Load() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("heartbeat loop did not enter observe-only mode; payloads=%d observe=%v logs=%s", n, sup.observeOnly.Load(), logs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("unsupported_version must not cancel the worker context in observe-only mode")
	}
	mu.Lock()
	first, second := payloads[0], payloads[1]
	mu.Unlock()
	if observe, _ := first["observe_only"].(bool); observe {
		t.Fatalf("first heartbeat must be normal before upgrade detection: %+v", first)
	}
	if observe, _ := second["observe_only"].(bool); !observe {
		t.Fatalf("observe-only heartbeat missing observe_only=true: %+v", second)
	}
	if _, hasProjects := second["projects"]; hasProjects {
		t.Fatalf("observe-only heartbeat must not report/claim projects: %+v", second)
	}
	if _, hasSummary := second["summary"]; hasSummary {
		t.Fatalf("observe-only heartbeat must not claim task processing: %+v", second)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat loop did not stop after cancel")
	}
	got := logs.String()
	if !strings.Contains(got, "entering observe-only mode") || !strings.Contains(got, "observe-only heartbeat accepted") ||
		strings.Contains(got, "secret-token") {
		t.Fatalf("unexpected observe-only logs: %s", got)
	}
}

func TestRunObserveOnlySendsHeartbeatWithoutTasks(t *testing.T) {
	const token = "observe-secret-token"
	var (
		mu       sync.Mutex
		payloads []map[string]any
		auths    []string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workers/heartbeat" {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		payloads = append(payloads, payload)
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"version_status":"unsupported","version_warning":"upgrade required"}`))
	}))
	defer ts.Close()
	cfg := &Config{WorkerID: "worker-observe", RelayURL: ts.URL, workerToken: token, heartbeatInterval: 5 * time.Millisecond}
	logs := &logBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = RunObserveOnly(ctx, cfg, logs.logf)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(payloads)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("observe-only heartbeat did not reach test server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunObserveOnly did not stop after cancel")
	}
	if runErr != nil {
		t.Fatalf("RunObserveOnly: %v", runErr)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, payload := range payloads {
		if payload["observe_only"] != true || payload["worker_id"] != "worker-observe" {
			t.Fatalf("observe payload %d = %+v", i, payload)
		}
		if _, ok := payload["projects"]; ok {
			t.Fatalf("observe-only payload must not include projects: %+v", payload)
		}
		if _, ok := payload["summary"]; ok {
			t.Fatalf("observe-only payload must not include summary: %+v", payload)
		}
		if auths[i] != "Bearer "+token {
			t.Fatalf("observe heartbeat %d auth = %q", i, auths[i])
		}
	}
	if got := logs.String(); strings.Contains(got, token) || !strings.Contains(got, "observe-only heartbeat accepted") {
		t.Fatalf("unexpected observe-only logs: %s", got)
	}
}

type logBuffer struct {
	mu    sync.Mutex
	lines []string
}

func (b *logBuffer) logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, fmt.Sprintf(format, args...))
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.lines, "\n")
}
