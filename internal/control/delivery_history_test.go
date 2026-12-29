package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/database"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func TestDeliveryHistoryProjectionAndReplayService(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "history.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })

	kv := newMemBackend()
	kv.hasDoc = true
	kv.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", Name: "Demo", GiteaURL: "https://git.example", Repo: "o/r",
		BotUsername: "bot", Token: "t", WebhookSecret: "s",
	}}}
	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.MigrateFromKV(); err != nil {
		t.Fatalf("MigrateFromKV: %v", err)
	}
	srv, err := NewServer(&Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}, backend, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerToken := loginTestUser(t, ts.URL, "admin", "test-password")
	ownerAuth := "Bearer " + ownerToken

	// Initial delivery accepted and processed with a bot reply.
	t0 := "2026-12-29T10:00:00Z"
	if err := kv.AddEvent(state.HookEvent{
		Time: t0, Project: "demo", Delivery: "del-1", Event: "issue_comment", Status: "accepted",
		Actor: "alice", Kind: "comment", Action: "created", Domain: "issue", Number: 7,
		URL: "https://git.example/o/r/issues/7#issuecomment-55",
	}); err != nil {
		t.Fatal(err)
	}
	kv.replies = append(kv.replies, state.ReplyRecord{
		Time: "2026-12-29T10:00:05Z", WorkerID: "0001", Project: "demo", Domain: "issue",
		Number: 7, Delivery: "del-1", SessionID: "s1", CommentID: 101, Bytes: 10,
	})
	kv.processed["demo:del-1"] = state.ProcessedDelivery{Delivery: "demo:del-1", WorkerID: "0001", FinishedAt: "2026-12-29T10:00:05Z"}
	// Ignored/rejected webhooks are not replayable deliveries and must not
	// enter the long-term history ledger.
	_ = kv.AddEvent(state.HookEvent{
		Time: t0, Project: "demo", Delivery: "ign-1", Event: "issue_comment", Status: "ignored",
		Reason: "event sent by bot account", Kind: "comment", Action: "created", Domain: "issue", Number: 7,
	})
	_ = kv.AddEvent(state.HookEvent{
		Time: t0, Project: "demo", Delivery: "rej-1", Event: "issue_comment", Status: "rejected",
		Reason: "invalid signature",
	})
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory: %v", err)
	}

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ListDeliveries", ownerAuth, map[string]any{"limit": 50})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"delivery":"del-1"`) ||
		!strings.Contains(string(body), `"available":true`) || !strings.Contains(string(body), `"replyCommentId":"101"`) ||
		strings.Contains(string(body), `"ign-1"`) || strings.Contains(string(body), `"rej-1"`) {
		t.Fatalf("list deliveries = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"attemptNo":1`) ||
		!strings.Contains(string(body), `"workerId":"0001"`) || !strings.Contains(string(body), `"replyAction":"created"`) {
		t.Fatalf("get delivery = %d %s", resp.StatusCode, body)
	}

	// Replay from history creates only one new attempt snapshot (queued) on the
	// same root delivery and publishes a replay event with replay_of + comment.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ReplayDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status":"published"`) ||
		!strings.Contains(string(body), `"triggerCommentId":"55"`) {
		t.Fatalf("replay delivery = %d %s", resp.StatusCode, body)
	}
	var replayResp struct {
		Delivery string `json:"delivery"`
		Event    struct {
			Replay       bool   `json:"replay"`
			ReplayOf     string `json:"replayOf"`
			ReplyComment string `json:"replyCommentId"`
			Project      string `json:"project"`
		} `json:"event"`
	}
	if err := json.Unmarshal(body, &replayResp); err != nil {
		t.Fatal(err)
	}
	replayDelivery := replayResp.Delivery
	if replayDelivery == "" || !replayResp.Event.Replay || replayResp.Event.ReplayOf != "del-1" || replayResp.Event.ReplyComment != "101" {
		t.Fatalf("replay event = %+v body=%s", replayResp, body)
	}
	// Concurrent replay is rejected while the attempt is queued.
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ReplayDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	expectConnectCode(t, resp, body, "failed_precondition")

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"replayCount":1`) ||
		!strings.Contains(string(body), `"replayInProgress":true`) || !strings.Contains(string(body), `"status":"queued"`) {
		t.Fatalf("delivery during replay = %d %s", resp.StatusCode, body)
	}

	// Worker completes the replay by editing the same comment. Projector folds
	// the result into attempt #2 without overwriting attempt #1.
	_ = kv.AddEvent(state.HookEvent{
		Time: "2026-12-29T10:01:00Z", Project: "demo", Delivery: replayDelivery, Event: "replay",
		Status: "accepted", Actor: "alice", Kind: "comment", Action: "created", Domain: "issue",
		Number: 7, URL: "https://git.example/o/r/issues/7#issuecomment-55", ReplayOf: "del-1",
	})
	kv.replies = append(kv.replies, state.ReplyRecord{
		Time: "2026-12-29T10:01:08Z", WorkerID: "0002", Project: "demo", Domain: "issue",
		Number: 7, Delivery: replayDelivery, SessionID: "s2", CommentID: 101, ReplayOf: "del-1", Bytes: 10,
	})
	kv.processed["demo:"+replayDelivery] = state.ProcessedDelivery{Delivery: "demo:" + replayDelivery, WorkerID: "0002", FinishedAt: "2026-12-29T10:01:08Z"}
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory after replay: %v", err)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	if resp.StatusCode != 200 {
		t.Fatalf("get delivery after replay = %d %s", resp.StatusCode, body)
	}
	var got struct {
		Delivery struct {
			ReplayCount      int    `json:"replayCount"`
			ReplayInProgress bool   `json:"replayInProgress"`
			Status           string `json:"status"`
			WorkerId         string `json:"workerId"`
			ReplyCommentId   string `json:"replyCommentId"`
			Attempts         []struct {
				AttemptNo   int    `json:"attemptNo"`
				Status      string `json:"status"`
				WorkerId    string `json:"workerId"`
				ReplyAction string `json:"replyAction"`
				Trigger     string `json:"trigger"`
				RequestedBy string `json:"requestedBy"`
			} `json:"attempts"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	d := got.Delivery
	if d.ReplayCount != 1 || d.ReplayInProgress || d.Status != "success" || d.WorkerId != "0002" ||
		d.ReplyCommentId != "101" || len(d.Attempts) != 2 {
		t.Fatalf("history after replay = %+v body=%s", d, body)
	}
	if d.Attempts[0].AttemptNo != 1 || d.Attempts[0].WorkerId != "0001" || d.Attempts[0].ReplyAction != "created" {
		t.Fatalf("attempt 1 overwritten: %+v", d.Attempts[0])
	}
	if d.Attempts[1].AttemptNo != 2 || d.Attempts[1].Status != "success" || d.Attempts[1].WorkerId != "0002" ||
		d.Attempts[1].ReplyAction != "edited" || d.Attempts[1].Trigger != "manual_replay" || d.Attempts[1].RequestedBy != "admin" {
		t.Fatalf("attempt 2 incorrect: %+v", d.Attempts[1])
	}

}

func TestIgnoredReceiptsProjectionAndRedelivery(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "receipts.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	dbStore, err := database.Open(context.Background(), database.Config{Driver: "sqlite", DSN: dsn})
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = dbStore.Close() })

	kv := newMemBackend()
	kv.hasDoc = true
	kv.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", Name: "Demo", GiteaURL: "https://git.example", Repo: "o/r",
		BotUsername: "bot", Token: "t", WebhookSecret: "s",
	}}}
	backend, err := NewDBBackend(kv, dbStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.MigrateFromKV(); err != nil {
		t.Fatalf("MigrateFromKV: %v", err)
	}
	srv, err := NewServer(&Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}, backend, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	_ = kv.AddEvent(state.HookEvent{
		Time: "2026-12-29T11:00:00Z", Project: "demo", Delivery: "paused-1",
		Event: "issue_comment", Status: "ignored", Reason: "project paused",
		Actor: "alice", Kind: "comment", Action: "created", Domain: "issue", Number: 12,
		URL: "https://git.example/o/r/issues/12#issuecomment-5",
	})
	// Non-replayable ignored event must not create an ignored receipt.
	_ = kv.AddEvent(state.HookEvent{
		Time: "2026-12-29T11:00:01Z", Project: "demo", Delivery: "bot-1",
		Event: "issue_comment", Status: "ignored", Reason: "ignored: event sent by bot account",
		Actor: "bot", Kind: "comment", Action: "created", Domain: "issue", Number: 12,
	})

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ListIgnoredReceipts", ownerAuth, map[string]any{"limit": 20})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"delivery":"paused-1"`) ||
		!strings.Contains(string(body), `"reasonCode":"project_paused"`) || strings.Contains(string(body), `"bot-1"`) {
		t.Fatalf("list ignored receipts = %d %s", resp.StatusCode, body)
	}

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/RedeliverIgnoredReceipt", ownerAuth, map[string]any{"project": "demo", "delivery": "paused-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status":"published"`) {
		t.Fatalf("redeliver ignored receipt = %d %s", resp.StatusCode, body)
	}
	var out struct {
		Delivery string `json:"delivery"`
		Event    struct {
			Project  string `json:"project"`
			Domain   string `json:"domain"`
			Number   int    `json:"number"`
			Actor    string `json:"actor"`
			Replay   bool   `json:"replay"`
			ReplayOf string `json:"replayOf"`
		} `json:"event"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.Delivery, "redeliver-") || out.Event.Project != "demo" ||
		out.Event.Domain != "issue" || out.Event.Number != 12 || out.Event.Actor != "alice" ||
		out.Event.Replay || out.Event.ReplayOf != "" {
		t.Fatalf("redelivery event = %+v body=%s", out, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ListIgnoredReceipts", ownerAuth, map[string]any{"limit": 20})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status":"redelivered"`) ||
		!strings.Contains(string(body), `"redeliveredDelivery":"`+out.Delivery+`"`) ||
		!strings.Contains(string(body), `"redeliveredBy":"admin"`) {
		t.Fatalf("receipt after redelivery = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/RedeliverIgnoredReceipt", ownerAuth, map[string]any{"project": "demo", "delivery": "paused-1"})
	expectConnectCode(t, resp, body, "failed_precondition")
}

func TestGetGiteaWebhookDelivery(t *testing.T) {
	giteaTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/hooks":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 42, "type": "gitea", "active": true,
				"config": map[string]any{"url": "http://relay.local/hooks/demo", "content_type": "json"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/hooks/42/deliveries/del-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uuid": "del-1", "event_type": "issue_comment",
				"is_delivered": true, "is_succeeded": true,
				"delivered_at": "2026-12-29T12:00:00Z",
				"request": map[string]any{
					"url": "http://relay.local/hooks/demo", "http_method": "POST",
					"headers": map[string]string{"Authorization": "Bearer super-secret", "X-Gitea-Event": "issue_comment"},
					"body":    `{"action":"created","comment":{"body":"hello"}}`,
				},
				"response": map[string]any{
					"status": 200, "headers": map[string]string{"Content-Type": "application/json"},
					"body": `{"status":"accepted"}`,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer giteaTS.Close()

	mem := newMemBackend()
	mem.hasDoc = true
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{{
		ID: "demo", Name: "Demo", GiteaURL: giteaTS.URL, Repo: "o/r",
		BotUsername: "bot", Token: "t", WebhookSecret: "s",
	}}}
	srv, err := NewServer(&Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetGiteaWebhookDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"available":true`) ||
		!strings.Contains(string(body), `"hookId":"42"`) ||
		!strings.Contains(string(body), `/settings/hooks/42`) ||
		!strings.Contains(string(body), `"Authorization":"***"`) ||
		!strings.Contains(string(body), `"eventType":"issue_comment"`) ||
		!strings.Contains(string(body), `accepted`) ||
		strings.Contains(string(body), "super-secret") {
		t.Fatalf("get gitea webhook delivery = %d %s", resp.StatusCode, body)
	}
}

func TestDeliveryHistoryUnavailableWithoutDB(t *testing.T) {
	mem := newMemBackend()
	srv, err := NewServer(&Config{AdminUser: "admin", adminPassword: "test-password", WebhookBaseURL: "http://relay.local"}, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ownerAuth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ListDeliveries", ownerAuth, map[string]any{})
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"deliveries"`) ||
		!strings.Contains(string(body), `{}`) {
		t.Fatalf("nats-only list deliveries = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ReplayDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "del-1"})
	expectConnectCode(t, resp, body, "unimplemented")
}
