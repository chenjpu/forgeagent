package gitea

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIssuePinMethods(t *testing.T) {
	var calls []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues/pinned":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 42, "pin_order": 1, "title": "guide"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/new_pin_allowed":
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": true, "pull_requests": false})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/issues/42/pin":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/o/r/issues/42/pin/1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/repos/o/r/issues/42/pin":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	c, err := NewClient(ts.URL, "tok", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pinned, err := c.ListPinnedIssues(ctx)
	if err != nil || len(pinned) != 1 || pinned[0].Number != 42 || pinned[0].PinOrder != 1 {
		t.Fatalf("ListPinnedIssues = %+v, %v", pinned, err)
	}
	allowed, err := c.NewIssuePinsAllowed(ctx)
	if err != nil || !allowed {
		t.Fatalf("NewIssuePinsAllowed = %v, %v", allowed, err)
	}
	if err := c.PinIssue(ctx, 42); err != nil {
		t.Fatalf("PinIssue: %v", err)
	}
	if err := c.MoveIssuePin(ctx, 42, 1); err != nil {
		t.Fatalf("MoveIssuePin: %v", err)
	}
	if err := c.UnpinIssue(ctx, 42); err != nil {
		t.Fatalf("UnpinIssue: %v", err)
	}
	want := []string{
		"GET /api/v1/repos/o/r/issues/pinned",
		"GET /api/v1/repos/o/r/new_pin_allowed",
		"POST /api/v1/repos/o/r/issues/42/pin",
		"PATCH /api/v1/repos/o/r/issues/42/pin/1",
		"DELETE /api/v1/repos/o/r/issues/42/pin",
	}
	if got := strings.Join(calls, ","); got != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}
