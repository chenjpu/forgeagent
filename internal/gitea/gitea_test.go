package gitea

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

const sampleIssueComment = `{
  "action": "created",
  "number": 12,
  "repository": {"id": 99, "full_name": "chenjpu/demo"},
  "sender": {"login": "alice"},
  "issue": {"number": 12, "title": "A bug", "body": "details"},
  "comment": {"id": 7, "body": "/agent please explain"}
}`

func TestNormalizeIssueComment(t *testing.T) {
	now := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	b, reason, err := Normalize("demo", "https://git.example", "agent-bot", "issue_comment", "d-1", []byte(sampleIssueComment), now)
	if err != nil || reason != "" {
		t.Fatalf("Normalize = %v, %q, %v", b, reason, err)
	}
	if b.Schema != event.SchemaV1 || b.Project != "demo" || b.RepoID != 99 || b.Repo != "chenjpu/demo" {
		t.Fatalf("unexpected envelope: %+v", b)
	}
	if b.Domain != event.DomainIssue || b.Number != 12 || b.Kind != "comment" || b.Action != "created" || b.Actor != "alice" {
		t.Fatalf("unexpected event fields: %+v", b)
	}
	if got, want := b.Subject(), "evt.gitea.demo.issue.12.comment.created"; got != want {
		t.Fatalf("subject = %q, want %q", got, want)
	}
	if b.URL != "https://git.example/chenjpu/demo/issues/12" {
		t.Fatalf("url = %q", b.URL)
	}
}

func TestNormalizeReviewCommentEvent(t *testing.T) {
	payload := `{"action":"created","number":5,"repository":{"id":1,"full_name":"o/r"},"sender":{"login":"bob"},
	"pull_request":{"number":5}}`
	b, reason, err := Normalize("demo", "https://git.example", "", "pull_request_review_comment", "d-rc", []byte(payload), time.Now())
	if err != nil || reason != "" {
		t.Fatalf("Normalize = %v, %q, %v", b, reason, err)
	}
	if b.Domain != event.DomainPR || b.Number != 5 || b.Kind != "review_comment" || b.Action != "created" {
		t.Fatalf("unexpected: %+v", b)
	}
}

func TestNormalizePRCommentUsesPRDomain(t *testing.T) {
	payload := `{"action":"created","number":5,"repository":{"id":1,"full_name":"o/r"},"sender":{"login":"bob"},
	"issue":{"number":5,"pull_request":{"merged":false}},"pull_request":{"number":5},"comment":{"body":"hi"}}`
	b, reason, err := Normalize("demo", "https://git.example", "", "issue_comment", "d-2", []byte(payload), time.Now())
	if err != nil || reason != "" {
		t.Fatalf("Normalize = %v, %q, %v", b, reason, err)
	}
	if b.Domain != event.DomainPR || b.Subject() != "evt.gitea.demo.pr.5.comment.created" {
		t.Fatalf("unexpected: %+v", b)
	}
}

func TestClientCurrentUser(t *testing.T) {
	var gotPath, gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 42, "login": "agent-bot", "username": "agent-bot", "full_name": "Event Bot",
		})
	}))
	defer ts.Close()
	c, err := NewClient(ts.URL, "bot-token", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	acct, err := c.CurrentUser(context.Background())
	if err != nil {
		t.Fatalf("CurrentUser: %v", err)
	}
	if gotPath != "/api/v1/user" || gotAuth != "token bot-token" {
		t.Fatalf("request path=%q auth=%q", gotPath, gotAuth)
	}
	if acct.ID != 42 || acct.EffectiveLogin() != "agent-bot" || acct.FullName != "Event Bot" {
		t.Fatalf("account = %+v", acct)
	}
	if (Account{Username: "legacy-user"}).EffectiveLogin() != "legacy-user" {
		t.Fatal("EffectiveLogin should fall back to username")
	}
}

func TestNormalizeBotAndUnsupportedIgnored(t *testing.T) {
	now := time.Now()
	_, reason, err := Normalize("demo", "https://git.example", "agent-bot",
		"issue_comment", "d-3", []byte(`{"action":"created","number":1,"repository":{"full_name":"o/r"},"sender":{"login":"Agent-Bot"},"issue":{"number":1}}`), now)
	if err != nil || reason == "" {
		t.Fatalf("bot event should be ignored, got reason=%q err=%v", reason, err)
	}
	_, reason, err = Normalize("demo", "https://git.example", "", "push", "d-4",
		[]byte(`{"repository":{"full_name":"o/r"},"sender":{"login":"a"},"ref":"refs/heads/main"}`), now)
	if err != nil || reason == "" {
		t.Fatalf("push should be ignored, got reason=%q err=%v", reason, err)
	}
}

func TestNormalizeEventMappings(t *testing.T) {
	cases := []struct {
		name       string
		event      string
		payload    string
		wantDomain string
		wantKind   string
		wantAction string
		wantSubj   string
	}{
		{
			name: "issue label", event: "issues",
			payload:    `{"action":"label_updated","number":3,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"issue":{"number":3}}`,
			wantDomain: "issue", wantKind: "label", wantAction: "label_updated",
			wantSubj: "evt.gitea.demo.issue.3.label.label_updated",
		},
		{
			name: "issue assigned", event: "issues",
			payload:    `{"action":"assigned","number":3,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"issue":{"number":3}}`,
			wantDomain: "issue", wantKind: "assign", wantAction: "assigned",
			wantSubj: "evt.gitea.demo.issue.3.assign.assigned",
		},
		{
			name: "pr opened", event: "pull_request",
			payload:    `{"action":"opened","number":8,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"number":8}}`,
			wantDomain: "pr", wantKind: "state", wantAction: "opened",
			wantSubj: "evt.gitea.demo.pr.8.state.opened",
		},
		{
			name: "pr synchronized", event: "pull_request",
			payload:    `{"action":"synchronized","number":8,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"number":8}}`,
			wantDomain: "pr", wantKind: "sync", wantAction: "synchronized",
			wantSubj: "evt.gitea.demo.pr.8.sync.synchronized",
		},
		{
			name: "pr review requested", event: "pull_request",
			payload:    `{"action":"review_requested","number":8,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"number":8}}`,
			wantDomain: "pr", wantKind: "review_request", wantAction: "review_requested",
			wantSubj: "evt.gitea.demo.pr.8.review_request.review_requested",
		},
		{
			name: "pr review submitted", event: "pull_request_review",
			payload:    `{"action":"submitted","number":8,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"number":8}}`,
			wantDomain: "pr", wantKind: "review", wantAction: "submitted",
			wantSubj: "evt.gitea.demo.pr.8.review.submitted",
		},
		{
			name: "pr review request removed", event: "pull_request_review_request",
			payload:    `{"action":"review_request_removed","number":8,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"number":8}}`,
			wantDomain: "pr", wantKind: "review_request", wantAction: "review_request_removed",
			wantSubj: "evt.gitea.demo.pr.8.review_request.review_request_removed",
		},
		{
			name: "pr label via pull_request_label", event: "pull_request_label",
			payload:    `{"action":"label_updated","number":8,"repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"number":8}}`,
			wantDomain: "pr", wantKind: "label", wantAction: "label_updated",
			wantSubj: "evt.gitea.demo.pr.8.label.label_updated",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, reason, err := Normalize("demo", "https://g", "", tc.event, "d", []byte(tc.payload), time.Now())
			if err != nil || reason != "" {
				t.Fatalf("Normalize reason=%q err=%v", reason, err)
			}
			if b.Domain != tc.wantDomain || b.Kind != tc.wantKind || b.Action != tc.wantAction {
				t.Fatalf("got %s/%s/%s", b.Domain, b.Kind, b.Action)
			}
			if b.Subject() != tc.wantSubj {
				t.Fatalf("subject = %q, want %q", b.Subject(), tc.wantSubj)
			}
		})
	}
}

func TestNormalizeNumberFallbackAndBadPayload(t *testing.T) {
	payload := `{"action":"created","repository":{"full_name":"o/r"},"sender":{"login":"a"},"pull_request":{"index":21}}`
	b, reason, err := Normalize("demo", "https://g", "", "pull_request_comment", "d-5", []byte(payload), time.Now())
	if err != nil || reason != "" {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
	if b.Number != 21 || b.Domain != event.DomainPR {
		t.Fatalf("got %+v", b)
	}
	if _, _, err := Normalize("demo", "https://g", "", "issues", "d-6", []byte(`{bad`), time.Now()); err == nil {
		t.Fatal("expected JSON error")
	}
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"hello":"world"}`)
	sig := Sign("s3cret", body)
	if !VerifySignature("s3cret", body, sig) {
		t.Fatal("valid signature rejected")
	}
	if !VerifySignature("s3cret", body, "sha256="+sig) {
		t.Fatal("sha256= prefixed signature rejected")
	}
	if VerifySignature("wrong", body, sig) {
		t.Fatal("wrong secret accepted")
	}
	if VerifySignature("s3cret", body, "not-hex") || VerifySignature("", body, sig) {
		t.Fatal("malformed/empty accepted")
	}
}

func TestParseAndNormalizeCommitStatus(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	payload := []byte(`{
		"sha": "4f1b87bd0d7a9907f5fcc543e091cdc72057e510",
		"state": "success",
		"context": "CI / Baseline verification",
		"repository": {"id": 175, "full_name": "chenjpu/demo"},
		"sender": {"login": "gitea-actions"}
	}`)
	st, reason, err := ParseCommitStatus(payload)
	if err != nil || reason != "" {
		t.Fatalf("ParseCommitStatus = %+v reason=%q err=%v", st, reason, err)
	}
	if st.Repo != "chenjpu/demo" || st.RepoID != 175 || st.SHA != "4f1b87bd0d7a9907f5fcc543e091cdc72057e510" ||
		st.State != "success" || st.Context != "CI / Baseline verification" || st.Actor != "gitea-actions" {
		t.Fatalf("status = %+v", st)
	}
	b, err := NormalizeCommitStatus("demo", "https://git.example", "d-status", st, 36, now)
	if err != nil {
		t.Fatalf("NormalizeCommitStatus: %v", err)
	}
	if b.Domain != event.DomainPR || b.Number != 36 || b.Kind != "status" || b.Action != "success" ||
		b.Actor != "gitea-actions" || b.RepoID != 175 ||
		b.Key() != "gitea/demo/pr/36" || b.URL != "https://git.example/chenjpu/demo/pulls/36" ||
		b.SubjectForPrefix("forgeagent") != "evt.forgeagent.gitea.demo.pr.36.status.success" {
		t.Fatalf("normalized status event = %+v", b)
	}
	if _, err := NormalizeCommitStatus("demo", "https://git.example", "d-status", st, 0, now); err == nil {
		t.Fatal("expected error without PR number")
	}

	// Pending and unsupported states are ignored without error.
	for _, tc := range []struct {
		state string
		want  string
	}{
		{"pending", "ignored: pending commit status"},
		{"cancelled", "ignored: unsupported commit status state cancelled"},
	} {
		p := []byte(`{"sha":"abc","state":"` + tc.state + `","repository":{"full_name":"o/r"},"sender":{"login":"ci"}}`)
		if _, reason, err := ParseCommitStatus(p); err != nil || reason != tc.want {
			t.Fatalf("state %s: reason=%q err=%v want %q", tc.state, reason, err, tc.want)
		}
	}
	if _, _, err := ParseCommitStatus([]byte(`{"state":"success","repository":{"full_name":"o/r"}}`)); err == nil {
		t.Fatal("expected error without sha")
	}
	if _, _, err := ParseCommitStatus([]byte(`{"sha":"abc","state":"success"}`)); err == nil {
		t.Fatal("expected error without repository")
	}
}

func TestClientFindOpenPullRequestBySHA(t *testing.T) {
	pages := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/o/r/pulls" {
			http.NotFound(w, r)
			return
		}
		pages++
		w.Header().Set("Content-Type", "application/json")
		if pages == 1 {
			list := make([]map[string]any, 50)
			for i := range list {
				list[i] = map[string]any{"number": i + 1, "head": map[string]any{"sha": "other"}}
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 51, "head": map[string]any{"sha": "4F1B87BD"}},
		})
	}))
	defer ts.Close()
	c, err := NewClient(ts.URL, "tok", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := c.FindOpenPullRequestBySHA(context.Background(), "4f1b87bd")
	if err != nil || pr == nil || pr.Number != 51 || pages != 2 {
		t.Fatalf("FindOpenPullRequestBySHA = %+v pages=%d err=%v", pr, pages, err)
	}
	pages = 0
	if none, err := c.FindOpenPullRequestBySHA(context.Background(), "missing"); err != nil || none != nil {
		t.Fatalf("missing sha = %+v err=%v", none, err)
	}
	if _, err := c.FindOpenPullRequestBySHA(context.Background(), " "); err == nil {
		t.Fatal("empty sha should fail")
	}
}

func TestClientRepositoryAndPullRequests(t *testing.T) {
	var created map[string]string
	var gotAuth string
	var calls []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "full_name": "o/r", "default_branch": "main",
				"permissions": map[string]any{"admin": false, "push": true, "pull": true},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"number": 3, "state": "open", "head": map[string]any{"ref": "other"}, "base": map[string]any{"ref": "main"}},
				{"number": 4, "state": "open", "head": map[string]any{"ref": "forgeagent/issue-7"}, "base": map[string]any{"ref": "main"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/pulls":
			_ = json.NewDecoder(r.Body).Decode(&created)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 9, "title": created["title"], "state": "open",
				"html_url": "https://git.example/o/r/pulls/9",
				"head":     map[string]any{"ref": created["head"]}, "base": map[string]any{"ref": created["base"]},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	c, err := NewClient(ts.URL, "bot-token", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo, err := c.GetRepository(ctx)
	if err != nil || repo.DefaultBranch != "main" || !repo.Permissions.Push || !repo.Permissions.Pull || repo.Permissions.Admin {
		t.Fatalf("GetRepository = %+v, %v", repo, err)
	}
	existing, err := c.FindOpenPullRequest(ctx, "forgeagent/issue-7", "main")
	if err != nil || existing == nil || existing.Number != 4 {
		t.Fatalf("FindOpenPullRequest = %+v, %v", existing, err)
	}
	if none, err := c.FindOpenPullRequest(ctx, "forgeagent/issue-7", "develop"); err != nil || none != nil {
		t.Fatalf("FindOpenPullRequest base mismatch = %+v, %v", none, err)
	}
	pr, err := c.CreatePullRequest(ctx, "title", "body", "forgeagent/issue-7", "main")
	if err != nil || pr.Number != 9 || pr.HTMLURL != "https://git.example/o/r/pulls/9" {
		t.Fatalf("CreatePullRequest = %+v, %v", pr, err)
	}
	if created["title"] != "title" || created["body"] != "body" || created["head"] != "forgeagent/issue-7" || created["base"] != "main" {
		t.Fatalf("create payload = %+v", created)
	}
	if gotAuth != "token bot-token" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if len(calls) != 4 {
		t.Fatalf("calls = %v", calls)
	}
}
