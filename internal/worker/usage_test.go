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
)

func TestReportWorkerUsageSendsBearerTokenAndMetrics(t *testing.T) {
	const token = "agent-usage-token"
	var gotAuth, gotPath string
	var gotReq v1.ReportUsageRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = proto.Unmarshal(body, &gotReq)
		resp, _ := proto.Marshal(&v1.ReportUsageResponse{Recorded: true})
		w.Header().Set("Content-Type", "application/proto")
		_, _ = w.Write(resp)
	}))
	defer ts.Close()

	cfg := &Config{ControlURL: ts.URL, WorkerID: "worker-1", workerToken: token}
	report := UsageReport{
		Project: "demo", Delivery: "delivery-1", SessionID: "ses_1", Model: "agnes/agnes-2.0-flash",
		InputTokens: 120, OutputTokens: 34, DurationMS: 1500,
	}
	if err := reportWorkerUsage(context.Background(), cfg, report); err != nil {
		t.Fatalf("reportWorkerUsage: %v", err)
	}
	if gotPath != "/forgeagent.v1.WorkerService/ReportUsage" || gotAuth != "Bearer "+token {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if gotReq.GetWorkerId() != "worker-1" || gotReq.GetProject() != "demo" || gotReq.GetDelivery() != "delivery-1" ||
		gotReq.GetSessionId() != "ses_1" || gotReq.GetModel() != report.Model ||
		gotReq.GetInputTokens() != 120 || gotReq.GetOutputTokens() != 34 || gotReq.GetDurationMs() != 1500 {
		t.Fatalf("usage request = %+v", &gotReq)
	}
}

func TestReportWorkerUsageErrorsDoNotLeakToken(t *testing.T) {
	const token = "agent-secret-usage-token"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"invalid worker token for ` + token + `"}`))
	}))
	defer ts.Close()
	cfg := &Config{ControlURL: ts.URL, WorkerID: "worker-1", workerToken: token}
	err := reportWorkerUsage(context.Background(), cfg, UsageReport{Project: "demo", Delivery: "d"})
	if err == nil {
		t.Fatal("expected usage report error")
	}
	if msg := err.Error(); !strings.Contains(msg, "unauthenticated") || strings.Contains(msg, token) {
		t.Fatalf("unexpected error: %q", msg)
	}
}

func TestReportWorkerUsageSkippedOutsideRegistrationMode(t *testing.T) {
	cfg := &Config{WorkerID: "worker-1", workerToken: "unused"}
	if err := reportWorkerUsage(context.Background(), cfg, UsageReport{Project: "demo"}); err != nil {
		t.Fatalf("non-registration report should be no-op: %v", err)
	}
}
