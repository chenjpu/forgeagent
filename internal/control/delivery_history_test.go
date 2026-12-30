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

func TestDeliveryHistorySkippedReason(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "skip.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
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
		Time: "2026-12-29T12:00:00Z", Project: "demo", Delivery: "skip-1", Event: "issue_comment",
		Status: "accepted", Actor: "alice", Kind: "comment", Action: "created", Domain: "issue", Number: 7,
		URL: "https://git.example/o/r/issues/7#issuecomment-55",
	})
	kv.processed["demo:skip-1"] = state.ProcessedDelivery{
		Delivery: "demo:skip-1", WorkerID: "0001", FinishedAt: "2026-12-29T12:00:01Z", Reason: "not_triggered",
	}
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory: %v", err)
	}
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "skip-1"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"status":"skipped"`) ||
		!strings.Contains(string(body), `"reason":"not_triggered"`) {
		t.Fatalf("skipped history = %d %s", resp.StatusCode, body)
	}
}

func TestDeliveryHistoryIncludesReconcileReplyWithoutWebhookEvent(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "reconcile.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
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

	delivery := "reconcile-1798619155027411000-pr171"
	// The original comment webhook was skipped/coalesced; its trigger comment
	// ID is the only hint for attributing the later reconcile reply.
	_ = kv.AddEvent(state.HookEvent{
		Time: "2026-12-30T16:14:24+08:00", Project: "demo", Delivery: "comment-4318",
		Event: "issue_comment", Status: "accepted", Actor: "alice", Kind: "comment", Action: "created",
		Domain: "pr", Number: 171, URL: "https://git.example/o/r/pulls/171#issuecomment-4318",
	})
	kv.processed["demo:comment-4318"] = state.ProcessedDelivery{
		Delivery: "demo:comment-4318", WorkerID: "0001", FinishedAt: "2026-12-30T16:15:24+08:00", Reason: "coalesced",
	}
	// No accepted webhook event exists for the reconcile synthetic delivery;
	// only the worker reply and processed marker are in KV.
	kv.replies = append(kv.replies, state.ReplyRecord{
		Time: "2026-12-30T16:28:33+08:00", WorkerID: "0001", Project: "demo",
		Key: "gitea/demo/pr/171", Domain: "pr", Number: 171, Delivery: delivery,
		SessionID: "s1", CommentID: 4325, Bytes: 123,
	})
	kv.processed["demo:"+delivery] = state.ProcessedDelivery{
		Delivery: "demo:" + delivery, WorkerID: "0001", FinishedAt: "2026-12-30T16:28:33+08:00",
	}
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory: %v", err)
	}
	// Repeat sync to ensure projection is idempotent.
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory second: %v", err)
	}
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": delivery})
	if resp.StatusCode != 200 {
		t.Fatalf("get reconcile delivery = %d %s", resp.StatusCode, body)
	}
	var got struct {
		Delivery struct {
			Project          string `json:"project"`
			Delivery         string `json:"delivery"`
			Domain           string `json:"domain"`
			Number           int    `json:"number"`
			Kind             string `json:"kind"`
			Action           string `json:"action"`
			Actor            string `json:"actor"`
			URL              string `json:"url"`
			TriggerCommentID string `json:"triggerCommentId"`
			Status           string `json:"status"`
			WorkerID         string `json:"workerId"`
			ReplyCommentID   string `json:"replyCommentId"`
			Attempts         []struct {
				Trigger        string `json:"trigger"`
				Status         string `json:"status"`
				ReplyCommentID string `json:"replyCommentId"`
				ReplyAction    string `json:"replyAction"`
			} `json:"attempts"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	d := got.Delivery
	if d.Delivery != delivery || d.Project != "demo" || d.Domain != "pr" || d.Number != 171 ||
		d.Kind != "reconcile" || d.Action != "swept" || d.Actor != "reconcile" ||
		d.URL != "https://git.example/o/r/pulls/171#issuecomment-4318" || d.TriggerCommentID != "4318" ||
		d.Status != "success" || d.WorkerID != "0001" || d.ReplyCommentID != "4325" ||
		len(d.Attempts) != 1 || d.Attempts[0].Trigger != "reconcile" ||
		d.Attempts[0].Status != "success" || d.Attempts[0].ReplyCommentID != "4325" ||
		d.Attempts[0].ReplyAction != "created" {
		t.Fatalf("reconcile delivery history = %+v\nbody=%s", d, body)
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

func TestDeliveryHistoryProjectionRecordsImplementationAndIssuePRLinks(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "links.db")) + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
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

	_ = kv.AddEvent(state.HookEvent{
		Time: "2026-12-30T01:09:40Z", Project: "demo", Delivery: "assign-102", Event: "issues", Status: "accepted",
		Actor: "chenjpu", Kind: "assign", Action: "assigned", Domain: "issue", Number: 102,
		URL: "https://git.example/o/r/issues/102",
	})
	kv.replies = append(kv.replies, state.ReplyRecord{
		Time: "2026-12-30T01:10:00Z", WorkerID: "0001", Project: "demo", Domain: "issue",
		Number: 102, Delivery: "assign-102", SessionID: "s1", CommentID: 200, Bytes: 10,
	})
	kv.processed["demo:assign-102"] = state.ProcessedDelivery{
		Delivery: "demo:assign-102", WorkerID: "0001", FinishedAt: "2026-12-30T01:10:00Z",
		ImplementationStatus: "pr_created", ClaimCommentID: 199,
		ImplementationBranch: "feat/102-issue-pr-links", ImplementationOwner: "chenjpu",
		PRNumber: 250, PRURL: "https://git.example/o/r/pulls/250",
		DesignRound: 3, DesignCommentID: 4007, LinkedIssues: []int{102},
	}
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory: %v", err)
	}
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/GetDelivery", ownerAuth, map[string]any{"project": "demo", "delivery": "assign-102"})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"implementationStatus":"pr_created"`) ||
		!strings.Contains(string(body), `"claimCommentId":"199"`) ||
		!strings.Contains(string(body), `"prNumber":250`) ||
		!strings.Contains(string(body), `"prUrl":"https://git.example/o/r/pulls/250"`) ||
		!strings.Contains(string(body), `"implementationBranch":"feat/102-issue-pr-links"`) ||
		!strings.Contains(string(body), `"designRound":3`) || !strings.Contains(string(body), `"designCommentId":"4007"`) {
		t.Fatalf("get delivery with implementation = %d %s", resp.StatusCode, body)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ListIssuePRLinks", ownerAuth, map[string]any{"project": "demo", "issueNumber": 102})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"prNumber":250`) ||
		!strings.Contains(string(body), `"relation":"closes"`) || !strings.Contains(string(body), `"source":"implementation"`) ||
		!strings.Contains(string(body), `"prState":"open"`) {
		t.Fatalf("list issue pr links = %d %s", resp.StatusCode, body)
	}
	_ = kv.AddEvent(state.HookEvent{
		Time: "2026-12-30T02:00:00Z", Project: "demo", Delivery: "pr-250-closed", Event: "pull_request", Status: "accepted",
		Actor: "chenjpu", Kind: "pull_request", Action: "closed", Domain: "pr", Number: 250,
		URL: "https://git.example/o/r/pulls/250",
	})
	kv.processed["demo:pr-250-closed"] = state.ProcessedDelivery{
		Delivery: "demo:pr-250-closed", WorkerID: "0001", FinishedAt: "2026-12-30T02:00:01Z",
		LinkedIssues: []int{102},
	}
	if err := srv.SyncDeliveryHistory(context.Background()); err != nil {
		t.Fatalf("SyncDeliveryHistory after PR closed: %v", err)
	}
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.DeliveryService/ListIssuePRLinks", ownerAuth, map[string]any{"prNumber": 250})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"prState":"closed"`) {
		t.Fatalf("issue pr link after PR closed = %d %s", resp.StatusCode, body)
	}
}
