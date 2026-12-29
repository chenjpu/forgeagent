package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func TestControlProjectGuardRPCs(t *testing.T) {
	const token = "agent-guard-token"
	var (
		mu       sync.Mutex
		paths    []string
		auths    []string
		admitReq v1.AdmitProjectGuardRequest
		relReq   v1.ReleaseProjectGuardRequest
		succReq  v1.RecordProjectGuardSuccessRequest
		failReq  v1.RecordProjectGuardFailureRequest
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		var resp proto.Message
		switch r.URL.Path {
		case "/forgeagent.v1.WorkerService/AdmitProjectGuard":
			_ = proto.Unmarshal(body, &admitReq)
			resp = &v1.AdmitProjectGuardResponse{Available: true, SlotId: "slot-1", Allowed: true}
		case "/forgeagent.v1.WorkerService/ReleaseProjectGuard":
			_ = proto.Unmarshal(body, &relReq)
			resp = &v1.ReleaseProjectGuardResponse{Available: true}
		case "/forgeagent.v1.WorkerService/RecordProjectGuardSuccess":
			_ = proto.Unmarshal(body, &succReq)
			resp = &v1.RecordProjectGuardSuccessResponse{Available: true}
		case "/forgeagent.v1.WorkerService/RecordProjectGuardFailure":
			_ = proto.Unmarshal(body, &failReq)
			resp = &v1.RecordProjectGuardFailureResponse{Available: true, Tripped: true}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := proto.Marshal(resp)
		w.Header().Set("Content-Type", "application/proto")
		_, _ = w.Write(raw)
	}))
	defer ts.Close()

	cfg := &Config{ControlURL: ts.URL, WorkerID: "worker-1", workerToken: token}
	store, err := NewControlProjectGuard(cfg)
	if err != nil {
		t.Fatalf("NewControlProjectGuard: %v", err)
	}
	policy := state.ProjectGuardPolicy{
		MaxConcurrent: 2, MinTriggerInterval: 30 * time.Second,
		MaxPerMinute: 3, MaxPerDay: 4, MaxFailures: 5, Cooldown: 10 * time.Minute,
	}
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	slot, allowed, reason, err := store.AdmitProjectGuard("demo", "gitea/demo/issue/1", "d-1", policy, now, 90*time.Second)
	if err != nil || !allowed || reason != "" || slot != "slot-1" {
		t.Fatalf("Admit = slot=%q allowed=%v reason=%q err=%v", slot, allowed, reason, err)
	}
	if admitReq.GetWorkerId() != "worker-1" || admitReq.GetProject() != "demo" ||
		admitReq.GetResourceKey() != "gitea/demo/issue/1" || admitReq.GetDelivery() != "d-1" ||
		admitReq.GetSlotTtlMs() != 90000 {
		t.Fatalf("admit request = %+v", &admitReq)
	}
	gotPolicy := admitReq.GetPolicy()
	if gotPolicy.GetMaxConcurrentTurns() != 2 || gotPolicy.GetMinTriggerInterval() != "30s" ||
		gotPolicy.GetMaxTriggersPerMinute() != 3 || gotPolicy.GetMaxTriggersPerDay() != 4 ||
		gotPolicy.GetMaxConsecutiveFailures() != 5 || gotPolicy.GetCooldown() != "10m0s" {
		t.Fatalf("admit policy = %+v", gotPolicy)
	}
	if err := store.ReleaseProjectGuard("demo", slot); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if relReq.GetWorkerId() != "worker-1" || relReq.GetProject() != "demo" || relReq.GetSlotId() != "slot-1" {
		t.Fatalf("release request = %+v", &relReq)
	}
	if err := store.RecordProjectGuardSuccess("demo"); err != nil {
		t.Fatalf("Success: %v", err)
	}
	if succReq.GetWorkerId() != "worker-1" || succReq.GetProject() != "demo" {
		t.Fatalf("success request = %+v", &succReq)
	}
	tripped, err := store.RecordProjectGuardFailure("demo", now, 5, 10*time.Minute)
	if err != nil || !tripped {
		t.Fatalf("Failure = tripped=%v err=%v", tripped, err)
	}
	if failReq.GetWorkerId() != "worker-1" || failReq.GetProject() != "demo" ||
		failReq.GetMaxConsecutiveFailures() != 5 || failReq.GetCooldownMs() != 600000 {
		t.Fatalf("failure request = %+v", &failReq)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 4 || len(auths) != 4 {
		t.Fatalf("calls = %v auths=%v", paths, auths)
	}
	for i := range paths {
		if paths[i] != [...]string{
			"/forgeagent.v1.WorkerService/AdmitProjectGuard",
			"/forgeagent.v1.WorkerService/ReleaseProjectGuard",
			"/forgeagent.v1.WorkerService/RecordProjectGuardSuccess",
			"/forgeagent.v1.WorkerService/RecordProjectGuardFailure",
		}[i] || auths[i] != "Bearer "+token {
			t.Fatalf("call %d path=%q auth=%q", i, paths[i], auths[i])
		}
	}
}

func TestControlProjectGuardUnavailableAndErrorsDoNotLeakToken(t *testing.T) {
	const token = "agent-secret-guard-token"
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "unavailable",
			status: http.StatusOK,
			body:   `{"available":false}`,
		},
		{
			name:   "connect error",
			status: http.StatusUnauthorized,
			body:   `{"code":"unauthenticated","message":"invalid worker token for ` + token + `"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			store, err := NewControlProjectGuard(&Config{ControlURL: ts.URL, WorkerID: "worker-1", workerToken: token})
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, err = store.AdmitProjectGuard("demo", "k", "d", state.ProjectGuardPolicy{MaxConcurrent: 1}, time.Now(), time.Minute)
			if err == nil {
				t.Fatal("expected admit error")
			}
			if msg := err.Error(); strings.Contains(msg, token) || strings.Contains(msg, "invalid worker token") {
				t.Fatalf("error leaked token or server message: %q", msg)
			}
			if tc.name == "connect error" && !strings.Contains(err.Error(), "unauthenticated") {
				t.Fatalf("error = %q, want Connect code", err.Error())
			}
		})
	}
	if _, err := NewControlProjectGuard(&Config{WorkerID: "worker-1"}); err == nil {
		t.Fatal("expected non-registration config to fail")
	}
}

type stubProjectGuardStore struct {
	mu        sync.Mutex
	allow     bool
	reason    string
	admitErr  error
	slots     []string
	admitKeys []string
	released  []string
	successes int
	failures  int
	policies  []state.ProjectGuardPolicy
}

func (s *stubProjectGuardStore) AdmitProjectGuard(project, key, delivery string, policy state.ProjectGuardPolicy, _ time.Time, _ time.Duration) (string, bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admitKeys = append(s.admitKeys, project+":"+delivery)
	s.policies = append(s.policies, policy)
	if s.admitErr != nil {
		return "", false, "", s.admitErr
	}
	if !s.allow {
		return "", false, s.reason, nil
	}
	return "slot-1", true, "", nil
}

func (s *stubProjectGuardStore) ReleaseProjectGuard(project, slotID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, project+":"+slotID)
	return nil
}

func (s *stubProjectGuardStore) RecordProjectGuardSuccess(project string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.successes++
	return nil
}

func (s *stubProjectGuardStore) RecordProjectGuardFailure(project string, _ time.Time, _ int, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures++
	return false, nil
}

func TestSupervisorUsesInjectedProjectGuardStore(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.sup.mu.Lock()
	f.sup.projects["demo"].Guardrails = &settings.GuardrailsConfig{}
	f.sup.mu.Unlock()
	stub := &stubProjectGuardStore{allow: true}
	f.sup.SetProjectGuardStore(stub)
	f.g.seedIssue(40, gitea.Issue{Title: "Guard", Body: "Body", State: "open"})
	f.g.addHumanComment(40, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("pg-1", 40)); err != nil {
		t.Fatalf("first handle: %v", err)
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("first handle prompts = %d", got)
	}
	stub.mu.Lock()
	admitCalls := len(stub.admitKeys)
	released := append([]string(nil), stub.released...)
	successes := stub.successes
	policies := append([]state.ProjectGuardPolicy(nil), stub.policies...)
	stub.mu.Unlock()
	if admitCalls != 1 || len(released) != 1 || released[0] != "demo:slot-1" || successes != 1 {
		t.Fatalf("guard calls admit=%d released=%v successes=%d", admitCalls, released, successes)
	}
	if policies[0].MaxConcurrent != settings.DefaultMaxConcurrentTurns || policies[0].MaxPerMinute != settings.DefaultMaxTriggersPerMinute {
		t.Fatalf("guard policy = %+v", policies[0])
	}

	// A denied shared admission fails the delivery (retryable/visible error)
	// without calling OpenCode and without marking it processed.
	stub.mu.Lock()
	stub.allow = false
	stub.reason = "minute_limit"
	stub.mu.Unlock()
	f.g.addHumanComment(40, "bob", "@agent second")
	err := f.sup.handle(ctx, issueCommentEvent("pg-2", 40))
	if err == nil || !strings.Contains(err.Error(), "guardrails blocked: minute_limit") {
		t.Fatalf("second handle error = %v, want guardrails blocked: minute_limit", err)
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("blocked delivery should not call OpenCode; prompts=%d", got)
	}
	if f.processed("demo:pg-2") {
		t.Fatal("blocked delivery must not be marked processed/successful")
	}
	stub.mu.Lock()
	if len(stub.released) != 1 || stub.successes != 1 || len(stub.admitKeys) != 2 {
		t.Fatalf("blocked guard calls released=%v successes=%d admits=%v", stub.released, stub.successes, stub.admitKeys)
	}
	stub.mu.Unlock()

	// A backend error fails the delivery closed (retryable error, no model call).
	stub.mu.Lock()
	stub.admitErr = errors.New("control unavailable")
	stub.mu.Unlock()
	f.g.addHumanComment(40, "carol", "@agent third")
	if err := f.sup.handle(ctx, issueCommentEvent("pg-3", 40)); err == nil {
		t.Fatal("expected guard backend error to fail the delivery")
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("failed admission should not call OpenCode; prompts=%d", got)
	}
}
