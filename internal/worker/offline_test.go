package worker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNotifyOfflinePostsAuthenticatedOfflineEvent(t *testing.T) {
	var gotPath, gotAuth, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		buf := make([]byte, 256)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"status":"offline"}`))
	}))
	defer ts.Close()
	logs := &logBuffer{}
	cfg := &Config{WorkerID: "worker-1", RelayURL: ts.URL, workerToken: "secret-token"}
	if err := NotifyOffline(cfg, logs.logf); err != nil {
		t.Fatalf("NotifyOffline: %v", err)
	}
	if gotPath != "/api/workers/offline" || gotAuth != "Bearer secret-token" ||
		!strings.Contains(gotBody, `"worker_id":"worker-1"`) {
		t.Fatalf("offline request path=%q auth=%q body=%q", gotPath, gotAuth, gotBody)
	}
	if got := logs.String(); !strings.Contains(got, "marked offline on relay") || strings.Contains(got, "secret-token") {
		t.Fatalf("offline logs = %q", got)
	}
}

func TestNotifyOfflineUsesRelayOnRegistrationShutdown(t *testing.T) {
	// Missing relay URL/token is a no-op so legacy/local-file workers do not
	// fail shutdown.
	if err := NotifyOffline(&Config{WorkerID: "worker-1"}, nil); err != nil {
		t.Fatalf("NotifyOffline no relay: %v", err)
	}
}
