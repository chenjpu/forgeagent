package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/state"
	"github.com/chenjpu/forgeagent/internal/version"
)

func heartbeatRequest(t *testing.T, workerID, token string) *http.Request {
	t.Helper()
	body := `{"worker_id":"` + workerID + `","hostname":"host","version":"` + version.Version + `","interval_seconds":5}`
	req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestWorkerHeartbeatRequiresValidToken(t *testing.T) {
	const token = "test-token-value"
	otherToken := "other-token-value"
	s := newTestServer(t, &fakePublisher{})
	coord := s.coord.(*memoryCoord)
	coord.putAgent(state.AgentRecord{WorkerID: "worker-a", TokenHash: auth.HashSessionToken(token)})
	coord.putAgent(state.AgentRecord{WorkerID: "worker-b", TokenHash: auth.HashSessionToken(otherToken)})

	cases := []struct {
		name     string
		workerID string
		token    string
		status   int
	}{
		{name: "missing token", workerID: "worker-a", token: "", status: http.StatusUnauthorized},
		{name: "invalid token", workerID: "worker-a", token: "wrong", status: http.StatusUnauthorized},
		{name: "wrong worker", workerID: "worker-b", token: token, status: http.StatusForbidden},
		{name: "valid token", workerID: "worker-a", token: token, status: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, heartbeatRequest(t, tc.workerID, tc.token))
			if rr.Code != tc.status {
				t.Fatalf("status = %d, want %d body=%s", rr.Code, tc.status, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), token) || strings.Contains(rr.Body.String(), otherToken) {
				t.Fatalf("response leaked token: %s", rr.Body.String())
			}
		})
	}

	// Only the successful worker identity was persisted.
	workers, _ := coord.ListWorkers(s.now())
	if len(workers) != 1 || workers[0].WorkerID != "worker-a" {
		t.Fatalf("workers = %+v", workers)
	}
}

func TestWorkerHeartbeatDisabledRotatedAndDeletedToken(t *testing.T) {
	const token = "lifecycle-token"
	var logs bytes.Buffer
	s, err := NewServer(testRelayConfig(t), &fakePublisher{}, log.New(&logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	coord := s.coord.(*memoryCoord)
	rec := state.AgentRecord{WorkerID: "worker-a", TokenHash: auth.HashSessionToken(token)}
	coord.putAgent(rec)

	post := func(workerID, tok string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, heartbeatRequest(t, workerID, tok))
		_, _ = io.Copy(io.Discard, rr.Body)
		return rr
	}

	// Disabling rejects with 403.
	rec.Disabled = true
	coord.putAgent(rec)
	if rr := post("worker-a", token); rr.Code != http.StatusForbidden {
		t.Fatalf("disabled status = %d, want 403", rr.Code)
	}
	if workers, _ := coord.ListWorkers(s.now()); len(workers) != 0 {
		t.Fatalf("disabled heartbeat should not persist: %+v", workers)
	}

	// Re-enable and rotate: the old token immediately fails with 401.
	rec.Disabled = false
	rec.TokenHash = auth.HashSessionToken("rotated-token")
	coord.putAgent(rec)
	if rr := post("worker-a", token); rr.Code != http.StatusUnauthorized {
		t.Fatalf("old token after rotate = %d, want 401", rr.Code)
	}
	if rr := post("worker-a", "rotated-token"); rr.Code != http.StatusOK {
		t.Fatalf("rotated token = %d, want 200", rr.Code)
	}

	// Deletion removes the hash: the token no longer resolves (401).
	coord.mu.Lock()
	delete(coord.agents, rec.TokenHash)
	coord.mu.Unlock()
	if rr := post("worker-a", "rotated-token"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("deleted token = %d, want 401", rr.Code)
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "rotated-token") {
		t.Fatalf("relay log leaked token: %s", logs.String())
	}
}

func TestWorkerHeartbeatErrorsDoNotLeakTokenInJSON(t *testing.T) {
	s := newTestServer(t, &fakePublisher{})
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, heartbeatRequest(t, "worker-a", "secret-token-xyz"))
	var body map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if rr.Code != http.StatusUnauthorized || strings.Contains(rr.Body.String(), "secret-token-xyz") {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}
