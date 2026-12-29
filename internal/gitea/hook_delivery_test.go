package gitea

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientGetHookDelivery(t *testing.T) {
	delivered := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/repos/o/r/hooks/42/deliveries/del-uuid-1" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "token tok" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(HookDelivery{
			UUID: "del-uuid-1", EventType: "issue_comment", IsDelivered: true, IsSucceeded: true,
			DeliveredAt: &delivered,
			Request: &HookDeliveryRequest{
				URL: "http://relay/hooks/demo", HTTPMethod: "POST",
				Headers: map[string]string{"X-Gitea-Event": "issue_comment"},
				Body:    `{"action":"created"}`,
			},
			Response: &HookDeliveryResponse{Status: 200, Body: `{"status":"accepted"}`},
		})
	}))
	defer ts.Close()
	c, err := NewClient(ts.URL, "tok", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.GetHookDelivery(context.Background(), 42, "del-uuid-1")
	if err != nil {
		t.Fatalf("GetHookDelivery: %v", err)
	}
	if got.UUID != "del-uuid-1" || got.EventType != "issue_comment" || !got.IsSucceeded ||
		got.Request == nil || got.Request.Body != `{"action":"created"}` ||
		got.Response == nil || got.Response.Status != 200 {
		t.Fatalf("delivery = %+v", got)
	}
	if _, err := c.GetHookDelivery(context.Background(), 42, "missing"); !IsNotFound(err) {
		t.Fatalf("missing delivery err=%v want not found", err)
	}
}
