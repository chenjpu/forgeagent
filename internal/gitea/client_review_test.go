package gitea

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientEditCommentAndLabels(t *testing.T) {
	var calls []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/o/r/issues/comments/7":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["body"] != "updated body" {
				t.Errorf("edit body = %q", in["body"])
			}
			_ = json.NewEncoder(w).Encode(Comment{ID: 7, Body: in["body"]})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/labels":
			_ = json.NewEncoder(w).Encode([]Label{{ID: 1, Name: "status/needs-design-review"}, {ID: 2, Name: "other"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues/5":
			labels := []Label{}
			if strings.Contains(strings.Join(calls, ","), "POST /api/v1/repos/o/r/issues/5/labels") {
				labels = append(labels, Label{ID: 1, Name: "status/needs-design-review"})
			}
			_ = json.NewEncoder(w).Encode(Issue{Number: 5, Labels: labels})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/issues/5/labels":
			var in struct {
				Labels []int64 `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if len(in.Labels) != 1 || in.Labels[0] != 1 {
				t.Errorf("add labels = %v", in.Labels)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/repos/o/r/issues/5/labels/1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/o/r/issues/5":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			if _, ok := in["assignees"]; !ok {
				t.Errorf("assignees missing in %v", in)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/collaborators/alice/permission":
			_ = json.NewEncoder(w).Encode(map[string]string{"permission": "write"})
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
	if got, err := c.EditComment(ctx, 7, "updated body"); err != nil || got.Body != "updated body" {
		t.Fatalf("EditComment = %+v, %v", got, err)
	}
	if err := c.AddLabel(ctx, 5, "status/needs-design-review"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	// Second add is idempotent: issue now reports the label.
	before := len(calls)
	if err := c.AddLabel(ctx, 5, "status/needs-design-review"); err != nil {
		t.Fatalf("AddLabel idempotent: %v", err)
	}
	if len(calls)-before > 1 { // only GetIssue should be called
		t.Fatalf("unexpected calls on idempotent add: %v", calls[before:])
	}
	if err := c.RemoveLabel(ctx, 5, "status/needs-design-review"); err != nil {
		t.Fatalf("RemoveLabel: %v", err)
	}
	if err := c.UpdateIssueAssignees(ctx, 5, nil); err != nil {
		t.Fatalf("UpdateIssueAssignees: %v", err)
	}
	if perm, err := c.CollaboratorPermission(ctx, "alice"); err != nil || perm != "write" {
		t.Fatalf("CollaboratorPermission = %q, %v", perm, err)
	}
}

func TestClientPullReviewMergeAndMetadata(t *testing.T) {
	var mergeBody map[string]any
	var createdBody map[string]any
	var requested map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/pulls":
			_ = json.NewDecoder(r.Body).Decode(&createdBody)
			_ = json.NewEncoder(w).Encode(PullRequest{Number: 12, HTMLURL: "https://git.example/o/r/pulls/12"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/pulls/12/requested_reviewers":
			_ = json.NewDecoder(r.Body).Decode(&requested)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/labels":
			_ = json.NewEncoder(w).Encode([]Label{{ID: 3, Name: "status/needs-human-review"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/pulls/12/reviews":
			_ = json.NewEncoder(w).Encode([]Review{{ID: 9, State: "APPROVED", User: User{Login: "alice"}, CommitID: "sha1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/pulls/12/reviews/9/comments":
			_ = json.NewEncoder(w).Encode([]ReviewComment{{ID: 4, Body: "inline", User: User{Login: "alice"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/pulls/12/merge":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &mergeBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/repos/o/r/branches/feat/x":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/commits/sha1/status":
			_ = json.NewEncoder(w).Encode(map[string]string{"state": "success"})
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
	pr, err := c.CreatePullRequestWithOptions(ctx, PullRequestOptions{
		Title: "t", Body: "b", Head: "feat/x", Base: "main",
		Assignees: []string{"alice"}, Reviewers: []string{"bob"}, Labels: []string{"status/needs-human-review"},
	})
	if err != nil || pr.Number != 12 {
		t.Fatalf("CreatePullRequestWithOptions = %+v, %v", pr, err)
	}
	if ids, ok := createdBody["labels"].([]any); !ok || len(ids) != 1 || ids[0].(float64) != 3 {
		t.Fatalf("created labels body = %#v", createdBody)
	}
	if got, _ := requested["reviewers"].([]any); len(got) != 1 || got[0] != "bob" {
		t.Fatalf("requested reviewers = %#v", requested)
	}
	reviews, err := c.ListPullReviews(ctx, 12)
	if err != nil || len(reviews) != 1 || reviews[0].State != "APPROVED" || reviews[0].CommitID != "sha1" {
		t.Fatalf("ListPullReviews = %+v, %v", reviews, err)
	}
	comments, err := c.ListPullReviewComments(ctx, 12, 9)
	if err != nil || len(comments) != 1 || comments[0].Body != "inline" {
		t.Fatalf("ListPullReviewComments = %+v, %v", comments, err)
	}
	if err := c.MergePullRequest(ctx, 12, MergePullRequestOptions{HeadSHA: "sha1", DeleteBranch: true, Message: "m"}); err != nil {
		t.Fatalf("MergePullRequest: %v", err)
	}
	if mergeBody["Do"] != "squash" || mergeBody["head_commit_id"] != "sha1" || mergeBody["delete_branch_after_merge"] != true {
		t.Fatalf("merge body = %#v", mergeBody)
	}
	if err := c.DeleteBranch(ctx, "feat/x", false); err != nil {
		t.Fatalf("DeleteBranch: %v", err)
	}
	if state, err := c.CombinedStatus(ctx, "sha1"); err != nil || state != "success" {
		t.Fatalf("CombinedStatus = %q, %v", state, err)
	}
}

func TestClientCommitTime(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/o/r/git/commits/sha1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"commit":{"committer":{"date":"2026-12-28T01:02:03Z"}}}`))
	}))
	defer ts.Close()
	c, err := NewClient(ts.URL, "tok", "o/r")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.CommitTime(context.Background(), "sha1")
	if err != nil || got.Format(time.RFC3339) != "2026-12-28T01:02:03Z" {
		t.Fatalf("CommitTime = %v, %v", got, err)
	}
}
