package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/version"
)

func TestBootstrapFetchesSharedSettingsWithBearerToken(t *testing.T) {
	const token = "agent-bootstrap-token"
	var gotAuth, gotPath, gotWorkerID, gotClientVersion string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		body, _ := io.ReadAll(r.Body)
		var req v1.BootstrapRequest
		_ = proto.Unmarshal(body, &req)
		gotWorkerID, gotClientVersion = req.GetWorkerId(), req.GetClientVersion()
		resp, _ := proto.Marshal(&v1.BootstrapResponse{
			WorkerId:          "worker-1",
			NatsUrl:           "nats://nats.example:4222",
			KvPrefix:          "demo_pfx",
			RelayUrl:          "https://relay.example",
			EventTtl:          "2h0m0s",
			AckWait:           "45s",
			MaxDeliver:        7,
			DlqTtl:            "72h0m0s",
			SweepInterval:     "15s",
			InflightTtl:       "26h0m0s",
			GuardrailsBackend: "database",
			ServerVersion:     version.Version,
			MinWorkerVersion:  version.Version,
			VersionStatus:     version.StatusOutdated,
			VersionWarning:    "worker is outdated",
		})
		w.Header().Set("Content-Type", "application/proto")
		_, _ = w.Write(resp)
	}))
	defer ts.Close()

	info, err := Bootstrap(context.Background(), ts.URL+"/", "worker-1", token, ts.Client())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if gotPath != "/forgeagent.v1.WorkerService/Bootstrap" || gotAuth != "Bearer "+token || gotWorkerID != "worker-1" {
		t.Fatalf("request path=%q auth=%q worker=%q", gotPath, gotAuth, gotWorkerID)
	}
	if gotClientVersion != version.Version {
		t.Fatalf("bootstrap client_version = %q, want %q", gotClientVersion, version.Version)
	}
	if info.WorkerID != "worker-1" || info.NATSURL != "nats://nats.example:4222" || info.KVPrefix != "demo_pfx" ||
		info.RelayURL != "https://relay.example" || info.EventTTL != "2h0m0s" || info.AckWait != "45s" ||
		info.MaxDeliver != 7 || info.DLQTTL != "72h0m0s" || info.SweepInterval != "15s" ||
		info.InflightTTL != "26h0m0s" || info.GuardrailsBackend != "database" ||
		info.ServerVersion != version.Version || info.VersionStatus != version.StatusOutdated ||
		info.VersionWarning != "worker is outdated" || info.MinWorkerVersion != version.Version {
		t.Fatalf("bootstrap info = %+v", info)
	}
	if err := info.CompatibilityError(); err != nil {
		t.Fatalf("outdated bootstrap must remain usable, got %v", err)
	}
	if err := (&BootstrapInfo{VersionStatus: version.StatusUnsupported, VersionWarning: "upgrade required"}).CompatibilityError(); err == nil ||
		!strings.Contains(err.Error(), "upgrade required") {
		t.Fatalf("unsupported bootstrap error = %v", err)
	}
}

func TestBootstrapErrorReportsOnlyConnectCode(t *testing.T) {
	const token = "agent-secret-token"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"invalid worker token for ` + token + `"}`))
	}))
	defer ts.Close()

	_, err := Bootstrap(context.Background(), ts.URL, "worker-1", token, ts.Client())
	if err == nil {
		t.Fatal("expected bootstrap error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "unauthenticated") {
		t.Fatalf("error = %q, want Connect code", msg)
	}
	if strings.Contains(msg, token) || strings.Contains(msg, "invalid worker token") {
		t.Fatalf("error leaked token or server message: %q", msg)
	}
}

func TestBootstrapRequiresInputs(t *testing.T) {
	cases := []struct {
		name       string
		controlURL string
		workerID   string
		token      string
	}{
		{"missing control url", "", "worker-1", "t"},
		{"missing worker id", "http://control.example", "", "t"},
		{"missing token", "http://control.example", "worker-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Bootstrap(context.Background(), tc.controlURL, tc.workerID, tc.token, nil); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestApplyBootstrapOverlaysSettingsAndValidates(t *testing.T) {
	t.Setenv("TEST_AGENT_TOKEN", "agent-secret-token")
	cfg, err := ParseConfig([]byte(`{
		"control_url": "http://control.example",
		"worker_id": "worker-1",
		"worker_token_env": "TEST_AGENT_TOKEN",
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": []
	}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	info := &BootstrapInfo{
		WorkerID:      "worker-1",
		NATSURL:       "nats://nats.example:4222",
		KVPrefix:      "boot_pfx",
		RelayURL:      "https://relay.example",
		EventTTL:      "2h",
		AckWait:       "45s",
		MaxDeliver:    7,
		DLQTTL:        "72h",
		SweepInterval: "15s",
		InflightTTL:   "30h",
	}
	if err := cfg.ApplyBootstrap(info); err != nil {
		t.Fatalf("ApplyBootstrap: %v", err)
	}
	if cfg.NATSURL != info.NATSURL || cfg.KVPrefix != info.KVPrefix || cfg.RelayURL != info.RelayURL {
		t.Fatalf("overlaid connection settings = %+v", cfg)
	}
	es := cfg.EventStreamConfig()
	if es.Prefix != "boot_pfx" || es.EventTTL.String() != "2h0m0s" || es.AckWait.String() != "45s" || es.MaxDeliver != 7 {
		t.Fatalf("EventStreamConfig = %+v", es)
	}
	if cfg.DLQRetention().String() != "72h0m0s" || cfg.SweepPeriod().String() != "15s" || cfg.InflightTTL().String() != "30h0m0s" {
		t.Fatalf("ttls = dlq:%s sweep:%s inflight:%s", cfg.DLQRetention(), cfg.SweepPeriod(), cfg.InflightTTL())
	}

	if err := cfg.ApplyBootstrap(&BootstrapInfo{WorkerID: "worker-other", NATSURL: "nats://other:4222"}); err == nil {
		t.Fatal("expected worker_id mismatch to fail")
	}
	if err := cfg.ApplyBootstrap(&BootstrapInfo{WorkerID: "worker-1", InflightTTL: "nope"}); err == nil {
		t.Fatal("expected invalid inflight_ttl to fail")
	}

	legacy, err := ParseConfig([]byte(`{
		"opencode": {"url": "http://127.0.0.1:28894", "password": "pw"},
		"projects": [{"id": "demo", "gitea_url": "https://g", "repo": "o/r", "token": "t"}]
	}`))
	if err != nil {
		t.Fatalf("legacy ParseConfig: %v", err)
	}
	if err := legacy.ApplyBootstrap(info); err == nil {
		t.Fatal("expected legacy config to reject bootstrap")
	}
}
