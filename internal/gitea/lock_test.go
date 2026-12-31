package gitea

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIssueLockMethods(t *testing.T) {
	var calls []string
	var lockReason string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues/42":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "is_locked": true, "title": "guide"})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/repos/o/r/issues/42/lock":
			var in struct {
				LockReason string `json:"lock_reason"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Errorf("decode lock body: %v", err)
			}
			lockReason = in.LockReason
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/repos/o/r/issues/42/lock":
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
	issue, err := c.GetIssue(ctx, 42)
	if err != nil || !issue.IsLocked {
		t.Fatalf("GetIssue = %+v, %v", issue, err)
	}
	if err := c.LockIssue(ctx, 42, "resolved"); err != nil {
		t.Fatalf("LockIssue: %v", err)
	}
	if lockReason != "resolved" {
		t.Fatalf("lock_reason = %q, want resolved", lockReason)
	}
	if err := c.UnlockIssue(ctx, 42); err != nil {
		t.Fatalf("UnlockIssue: %v", err)
	}
	want := []string{
		"GET /api/v1/repos/o/r/issues/42",
		"PUT /api/v1/repos/o/r/issues/42/lock",
		"DELETE /api/v1/repos/o/r/issues/42/lock",
	}
	if got := strings.Join(calls, ","); got != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}
