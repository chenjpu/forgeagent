package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/designrules"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/scheduler"
	"github.com/chenjpu/forgeagent/internal/state"
)

type workflowFakeGitea struct {
	mu              sync.Mutex
	server          *httptest.Server
	repo            string
	token           string
	botLogin        string
	issues          map[int]*gitea.Issue
	prs             map[int]*gitea.PullRequest
	comments        map[int][]gitea.Comment
	reviews         map[int][]gitea.Review
	reviewComments  map[int64][]gitea.ReviewComment
	repoLabels      []gitea.Label
	diffs           map[int]string
	status          map[string]string
	permissions     map[string]string
	nextCommentID   int64
	commentCreates  int
	commentEdits    []int64
	merges          []map[string]any
	mergedBody      map[string]any
	deletedBranches []string
	deletedComments []int64
	patched         []map[string]any
}

func newWorkflowFakeGitea(t *testing.T) *workflowFakeGitea {
	t.Helper()
	f := &workflowFakeGitea{
		repo: "o/r", token: "tok", botLogin: "botuser",
		issues: map[int]*gitea.Issue{}, prs: map[int]*gitea.PullRequest{},
		comments: map[int][]gitea.Comment{}, reviews: map[int][]gitea.Review{},
		reviewComments: map[int64][]gitea.ReviewComment{}, diffs: map[int]string{},
		status: map[string]string{}, permissions: map[string]string{"alice": "write", "bob": "read"},
		repoLabels: []gitea.Label{
			{ID: 1, Name: "status/design-in-progress"}, {ID: 2, Name: "status/needs-design-review"},
			{ID: 3, Name: "status/design-approved"}, {ID: 4, Name: "status/needs-human-review"},
			{ID: 5, Name: "status/in-progress"}, {ID: 6, Name: "ai-assist"},
		},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *workflowFakeGitea) seedIssue(number int, issue gitea.Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	issue.Number = number
	cp := issue
	f.issues[number] = &cp
}

func (f *workflowFakeGitea) seedPR(number int, pr gitea.PullRequest, issue gitea.Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr.Number = number
	cp := pr
	f.prs[number] = &cp
	issue.Number = number
	icp := issue
	f.issues[number] = &icp
}

func (f *workflowFakeGitea) addComment(number int, login, body string) gitea.Comment {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCommentID++
	c := gitea.Comment{ID: f.nextCommentID, Body: body, User: gitea.User{Login: login}, CreatedAt: time.Now().UTC()}
	f.comments[number] = append(f.comments[number], c)
	return c
}

func (f *workflowFakeGitea) addReview(number int, rv gitea.Review) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rv.ID == 0 {
		var max int64
		for _, r := range f.reviews[number] {
			if r.ID > max {
				max = r.ID
			}
		}
		rv.ID = max + 1
	}
	if rv.SubmittedAt.IsZero() {
		rv.SubmittedAt = time.Now().UTC()
	}
	f.reviews[number] = append(f.reviews[number], rv)
}

func (f *workflowFakeGitea) addReviewComment(reviewID int64, rc gitea.ReviewComment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rc.ID == 0 {
		rc.ID = int64(len(f.reviewComments[reviewID]) + 1)
	}
	if rc.CreatedAt.IsZero() {
		rc.CreatedAt = time.Now().UTC()
	}
	f.reviewComments[reviewID] = append(f.reviewComments[reviewID], rc)
}

func (f *workflowFakeGitea) setIssueLabels(number int, names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	setLabels := func(issue *gitea.Issue) {
		if issue == nil {
			return
		}
		var labels []gitea.Label
		for _, name := range names {
			for _, l := range f.repoLabels {
				if strings.EqualFold(l.Name, name) {
					labels = append(labels, l)
					break
				}
			}
		}
		issue.Labels = labels
	}
	setLabels(f.issues[number])
	if pr := f.prs[number]; pr != nil {
		pr.Labels = append([]gitea.Label(nil), f.issues[number].Labels...)
	}
}

func (f *workflowFakeGitea) issue(number int) gitea.Issue {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.issues[number]; i != nil {
		return *i
	}
	return gitea.Issue{}
}

func (f *workflowFakeGitea) commentsFor(number int) []gitea.Comment {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]gitea.Comment(nil), f.comments[number]...)
}

func (f *workflowFakeGitea) deleteComment(number int, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []gitea.Comment
	for _, c := range f.comments[number] {
		if c.ID != id {
			kept = append(kept, c)
		}
	}
	f.comments[number] = kept
}

func (f *workflowFakeGitea) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "token "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	const prefix = "/api/v1/repos/o/r"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/")
	var parts []string
	if rest != "" {
		parts = strings.Split(rest, "/")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	writeJSON := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	// DELETE /issues/comments/{id}
	if len(parts) == 3 && parts[0] == "issues" && parts[1] == "comments" && r.Method == http.MethodDelete {
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		for n, list := range f.comments {
			kept := make([]gitea.Comment, 0, len(list))
			for _, c := range list {
				if c.ID == id {
					f.deletedComments = append(f.deletedComments, id)
					continue
				}
				kept = append(kept, c)
			}
			f.comments[n] = kept
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// PATCH /issues/comments/{id}
	if len(parts) == 3 && parts[0] == "issues" && parts[1] == "comments" && r.Method == http.MethodPatch {
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		var in struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		for n, list := range f.comments {
			for i := range list {
				if list[i].ID == id {
					list[i].Body = in.Body
					list[i].UpdatedAt = time.Now().UTC()
					f.comments[n] = list
					f.commentEdits = append(f.commentEdits, id)
					writeJSON(http.StatusOK, list[i])
					return
				}
			}
		}
		http.NotFound(w, r)
		return
	}
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		writeJSON(http.StatusOK, map[string]any{"id": 1, "full_name": f.repo, "default_branch": "main"})
	case len(parts) == 1 && parts[0] == "labels" && r.Method == http.MethodGet:
		writeJSON(http.StatusOK, f.repoLabels)
	case len(parts) == 1 && parts[0] == "pulls" && r.Method == http.MethodGet:
		var list []gitea.PullRequest
		for _, pr := range f.prs {
			if !pr.Merged && pr.State == "open" {
				list = append(list, *pr)
			}
		}
		writeJSON(http.StatusOK, list)
	case len(parts) == 2 && parts[0] == "pulls" && r.Method == http.MethodGet:
		raw := parts[1]
		if strings.HasSuffix(raw, ".diff") {
			n, _ := strconv.Atoi(strings.TrimSuffix(raw, ".diff"))
			_, _ = w.Write([]byte(f.diffs[n]))
			return
		}
		n, _ := strconv.Atoi(raw)
		pr := f.prs[n]
		if pr == nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(http.StatusOK, pr)
	case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "reviews" && r.Method == http.MethodGet:
		n, _ := strconv.Atoi(parts[1])
		writeJSON(http.StatusOK, f.reviews[n])
	case len(parts) == 5 && parts[0] == "pulls" && parts[2] == "reviews" && parts[4] == "comments" && r.Method == http.MethodGet:
		rid, _ := strconv.ParseInt(parts[3], 10, 64)
		writeJSON(http.StatusOK, f.reviewComments[rid])
	case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge" && r.Method == http.MethodPost:
		n, _ := strconv.Atoi(parts[1])
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.merges = append(f.merges, body)
		f.mergedBody = body
		if pr := f.prs[n]; pr != nil {
			pr.Merged = true
			pr.State = "closed"
			now := time.Now().UTC()
			pr.MergedAt = &now
		}
		writeJSON(http.StatusOK, map[string]any{})
	case len(parts) >= 2 && parts[0] == "branches" && r.Method == http.MethodDelete:
		f.deletedBranches = append(f.deletedBranches, strings.Join(parts[1:], "/"))
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "collaborators" && parts[2] == "permission" && r.Method == http.MethodGet:
		perm, ok := f.permissions[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(http.StatusOK, map[string]string{"permission": perm})
	case len(parts) == 3 && parts[0] == "commits" && parts[2] == "status" && r.Method == http.MethodGet:
		st := f.status[parts[1]]
		if st == "" {
			st = "pending"
		}
		writeJSON(http.StatusOK, map[string]string{"state": st})
	case len(parts) == 2 && parts[0] == "issues" && r.Method == http.MethodGet:
		n, _ := strconv.Atoi(parts[1])
		issue := f.issues[n]
		if issue == nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(http.StatusOK, issue)
	case len(parts) == 2 && parts[0] == "issues" && r.Method == http.MethodPatch:
		n, _ := strconv.Atoi(parts[1])
		issue := f.issues[n]
		if issue == nil {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.patched = append(f.patched, map[string]any{"number": n, "body": body})
		if stateStr, ok := body["state"].(string); ok {
			issue.State = stateStr
		}
		if bodyStr, ok := body["body"].(string); ok {
			issue.Body = bodyStr
		}
		if raw, ok := body["assignees"].([]any); ok {
			issue.Assignees = nil
			for _, v := range raw {
				if login, ok := v.(string); ok {
					issue.Assignees = append(issue.Assignees, gitea.User{Login: login})
				}
			}
		}
		writeJSON(http.StatusOK, issue)
	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "comments":
		n, _ := strconv.Atoi(parts[1])
		if f.issues[n] == nil {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(http.StatusOK, f.comments[n])
		case http.MethodPost:
			f.commentCreates++
			var in struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.nextCommentID++
			c := gitea.Comment{ID: f.nextCommentID, Body: in.Body, User: gitea.User{Login: f.botLogin}, CreatedAt: time.Now().UTC()}
			f.comments[n] = append(f.comments[n], c)
			writeJSON(http.StatusCreated, c)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "labels" && r.Method == http.MethodPost:
		n, _ := strconv.Atoi(parts[1])
		var in struct {
			Labels []int64 `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		issue := f.issues[n]
		if issue == nil {
			http.NotFound(w, r)
			return
		}
		for _, id := range in.Labels {
			for _, l := range f.repoLabels {
				if l.ID == id && !hasLabel(issue.Labels, l.Name) {
					issue.Labels = append(issue.Labels, l)
				}
			}
		}
		if pr := f.prs[n]; pr != nil {
			pr.Labels = append([]gitea.Label(nil), issue.Labels...)
		}
		writeJSON(http.StatusOK, issue.Labels)
	case len(parts) == 4 && parts[0] == "issues" && parts[2] == "labels" && r.Method == http.MethodDelete:
		n, _ := strconv.Atoi(parts[1])
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		issue := f.issues[n]
		if issue == nil {
			http.NotFound(w, r)
			return
		}
		var kept []gitea.Label
		for _, l := range issue.Labels {
			if l.ID != id {
				kept = append(kept, l)
			}
		}
		issue.Labels = kept
		if pr := f.prs[n]; pr != nil {
			pr.Labels = append([]gitea.Label(nil), issue.Labels...)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func newWorkflowFixture(t *testing.T) (*workflowFakeGitea, *fakeOpenCode, *Supervisor, state.Store) {
	t.Helper()
	g := newWorkflowFakeGitea(t)
	o := newFakeOpenCode(t, "oc-password")
	statePath := filepath.Join(t.TempDir(), "state", "worker-state.json")
	raw := fmt.Sprintf(`{
		"worker_id": "worker-1", "nats_url": "nats://127.0.0.1:4222", "state_file": %q,
		"opencode": {"url": %q, "password": "oc-password", "agent": "general", "wait_timeout": "5s"},
		"retry": {"max_attempts": 2, "backoff": "1ms"}, "guardrails": {"disable": true},
		"projects": [{
			"id": "demo", "name": "Demo", "gitea_url": %q, "repo": "o/r",
			"token": "tok", "bot_token": "tok", "bot_username": "botuser",
			"triggers": {"mention_names": ["@agent"], "labels": ["ai-assist"]},
			"workflow": {
				"enabled": true, "participants_only": true,
				"design": {"prompt": "Follow RongLabel workflow and AGENTS.md"},
				"pr": {"review_label": "status/needs-human-review", "auto_merge": true, "auto_merge_delay": "0s", "merge_method": "squash",
					"cleanup": true, "default_reviewers": ["alice"], "merge_commands": ["可合并"]}
			}
		}]
	}`, statePath, o.server.URL, g.server.URL)
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	fs, err := state.Load(cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	store := state.NewFileStore(fs)
	oc := opencode.NewClient(cfg.OpenCode.URL, cfg.OpenCode.Password, cfg.OpenCode.Agent)
	sup, err := NewSupervisor(cfg, store, oc, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	return g, o, sup, store
}

func testMergeScheduleRef(sup *Supervisor, seq uint64) eventstream.ScheduleRef {
	return eventstream.ScheduleRef{Stream: eventstream.ScheduleStreamName(sup.cfg.KVPrefix), Sequence: seq}
}

func workflowEvent(domain, kind, action, delivery string, number int, actor string) event.Event {
	b := event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: domain, Number: number,
		Kind: kind, Action: action, Actor: actor, TS: time.Now().UTC().Format(time.RFC3339),
	}
	return b
}

func TestWorkflowDesignRoundsAndLabels(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(10, gitea.Issue{Title: "Design me", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(10, "alice", "@agent 启动设计")

	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d1", 10, "alice")); err != nil {
		t.Fatalf("handle d1: %v", err)
	}
	comments := g.commentsFor(10)
	if len(comments) != 2 || g.commentCreates != 1 || len(g.commentEdits) != 1 {
		t.Fatalf("after r1: comments=%d creates=%d edits=%v", len(comments), g.commentCreates, g.commentEdits)
	}
	if !strings.Contains(comments[1].Body, "assistant reply #1") || !strings.Contains(comments[1].Body, "<!-- forgeagent:v1") {
		t.Fatalf("r1 comment = %q", comments[1].Body)
	}
	issue := g.issue(10)
	if !hasLabel(issue.Labels, "status/needs-design-review") || hasLabel(issue.Labels, "status/design-in-progress") {
		t.Fatalf("labels after r1 = %v", issue.Labels)
	}
	rec, ok, _ := store.Resource("gitea/demo/issue/10")
	if !ok || rec.DesignRound != 1 || rec.DesignCommentID != comments[1].ID || rec.LastCommentID != 1 || rec.DesignPhase != "review" {
		t.Fatalf("resource after r1 = %+v (ok=%v)", rec, ok)
	}
	if len(o.prompts("ses_1")) != 1 || !strings.Contains(o.prompts("ses_1")[0], "Follow RongLabel workflow") {
		t.Fatalf("r1 prompt = %v", o.prompts("ses_1"))
	}
	r1Prompt := o.prompts("ses_1")[0]
	for _, want := range []string{
		"Design content and implementation contract (mandatory)",
		"implementation mapping (affected modules/files/tests/rollout/deploy impact)",
	} {
		if !strings.Contains(r1Prompt, want) {
			t.Fatalf("r1 design prompt missing %q:\n%s", want, r1Prompt)
		}
	}
	if strings.Contains(r1Prompt, "本版修订摘要") {
		t.Fatalf("r1 design prompt must not require revision summary:\n%s", r1Prompt)
	}

	// Review comment triggers a new round as a new comment (old r1 preserved).
	g.addComment(10, "alice", "@agent 请补充失败回滚")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d2", 10, "alice")); err != nil {
		t.Fatalf("handle d2: %v", err)
	}
	comments = g.commentsFor(10)
	if len(comments) != 4 || g.commentCreates != 2 || len(g.commentEdits) != 2 {
		t.Fatalf("after r2: comments=%d creates=%d edits=%v", len(comments), g.commentCreates, g.commentEdits)
	}
	if !strings.Contains(comments[1].Body, "assistant reply #1") || !strings.Contains(comments[3].Body, "assistant reply #2") {
		t.Fatalf("round comments not preserved: %#v", comments)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.DesignRound != 2 || rec.DesignCommentID != comments[3].ID || rec.LastCommentID != 3 {
		t.Fatalf("resource after r2 = %+v", rec)
	}
	r2Prompt := o.prompts("ses_1")[1]
	for _, want := range []string{
		"Design revision traceability (mandatory for r2)",
		"## 本版修订摘要（r2）",
		"| 来源 | 问题/需求 | 处理结果 | 对应变更 |",
		"上一版设计：r1（评论 #" + strconv.FormatInt(comments[1].ID, 10) + "）",
		"已采纳 / 部分采纳 / 暂不采纳（原因） / 待确认",
	} {
		if !strings.Contains(r2Prompt, want) {
			t.Fatalf("r2 design prompt missing %q:\n%s", want, r2Prompt)
		}
	}
	issue = g.issue(10)
	if !hasLabel(issue.Labels, "status/needs-design-review") || hasLabel(issue.Labels, "status/design-in-progress") {
		t.Fatalf("labels after r2 = %v", issue.Labels)
	}

	// Human approval label stops design follow-up; no model call or reply.
	g.setIssueLabels(10, "status/design-approved")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "label", "label_added", "d3", 10, "alice")); err != nil {
		t.Fatalf("handle d3: %v", err)
	}
	if len(o.prompts("ses_1")) != 2 || len(g.commentsFor(10)) != 4 {
		t.Fatalf("approved label should not call model: prompts=%d comments=%d", len(o.prompts("ses_1")), len(g.commentsFor(10)))
	}

	// Non-participant mention is ignored by the workflow.
	g.addComment(10, "mallory", "@agent 也改一下")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d4", 10, "mallory")); err != nil {
		t.Fatalf("handle d4: %v", err)
	}
	if len(o.prompts("ses_1")) != 2 || len(g.commentsFor(10)) != 5 {
		t.Fatalf("non-participant should not trigger: prompts=%d comments=%d", len(o.prompts("ses_1")), len(g.commentsFor(10)))
	}
}

func TestWorkflowDesignStartRequiresExplicitCommand(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(60, gitea.Issue{Title: "Dependency Dashboard", Body: "deps updates", State: "open", User: gitea.User{Login: "deps-bot"}})
	c := g.addComment(60, "alice", "@agent 没效果")
	ev := workflowEvent(event.DomainIssue, "comment", "created", "no-start-1", 60, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("请说明具体哪里没有效果，我再帮你排查。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle ordinary mention: %v", err)
	}
	issue := g.issue(60)
	if hasLabel(issue.Labels, "status/design-in-progress") || hasLabel(issue.Labels, "status/needs-design-review") {
		t.Fatalf("ordinary mention must not enter design labels: %v", issue.Labels)
	}
	rec, _, _ := store.Resource("gitea/demo/issue/60")
	if rec.DesignRound != 0 || rec.DesignCommentID != 0 || rec.LastCommentID != c.ID {
		t.Fatalf("ordinary mention must not start design: %+v", rec)
	}
	comments := g.commentsFor(60)
	if len(comments) != 2 || !strings.Contains(comments[1].Body, "请说明具体哪里没有效果") {
		t.Fatalf("ordinary mention should get a generic reply: %#v", comments)
	}
	prompts := o.prompts("ses_1")
	if len(prompts) != 1 || strings.Contains(prompts[0], "Workflow: Issue design round") ||
		!strings.Contains(prompts[0], "Dependency Dashboard") {
		t.Fatalf("ordinary mention prompt should be generic, got: %v", prompts)
	}

	// Negation/extra text is not an exact start command and stays on the
	// generic reply path.
	c = g.addComment(60, "alice", "@agent 不要进入设计")
	ev = workflowEvent(event.DomainIssue, "comment", "created", "no-start-2", 60, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("好的，不进入设计。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle negation mention: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/60")
	if rec.DesignRound != 0 || hasLabel(g.issue(60).Labels, "status/needs-design-review") {
		t.Fatalf("non-exact start command entered design: rec=%+v labels=%v", rec, g.issue(60).Labels)
	}

	// Custom start_commands replace the defaults: default command no longer
	// starts design, configured command does.
	sup.projects["demo"].Workflow.Design.StartCommands = []string{"开始方案"}
	c = g.addComment(60, "alice", "@agent 进入设计")
	ev = workflowEvent(event.DomainIssue, "comment", "created", "no-start-3", 60, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("当前启动命令不匹配。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle replaced default start command: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/60")
	if rec.DesignRound != 0 {
		t.Fatalf("replaced default command must not start design: %+v", rec)
	}

	// A bare command without addressing the bot must not start design.
	promptsBefore := len(o.prompts("ses_1"))
	c = g.addComment(60, "alice", "开始方案")
	ev = workflowEvent(event.DomainIssue, "comment", "created", "start-bare", 60, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle bare start command: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/60")
	if rec.DesignRound != 0 || len(o.prompts("ses_1")) != promptsBefore {
		t.Fatalf("bare command must not start design or call model: rec=%+v prompts=%d->%d", rec, promptsBefore, len(o.prompts("ses_1")))
	}

	c = g.addComment(60, "alice", "@agent 开始方案")
	ev = workflowEvent(event.DomainIssue, "comment", "created", "start-custom-1", 60, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("# 设计说明\n\n自定义启动命令生效。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle custom start command: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/60")
	if rec.DesignRound != 1 || rec.DesignCommentID == 0 {
		t.Fatalf("custom start command did not start design: %+v", rec)
	}
	issue = g.issue(60)
	if !hasLabel(issue.Labels, "status/needs-design-review") || hasLabel(issue.Labels, "status/design-in-progress") {
		t.Fatalf("labels after explicit design start = %v", issue.Labels)
	}
	last := g.commentsFor(60)[len(g.commentsFor(60))-1]
	if !strings.Contains(last.Body, "自定义启动命令生效") {
		t.Fatalf("design comment missing: %+v", last)
	}
}

func TestWorkflowHumanConfirmationCommentApprovesWithoutModelTurn(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(10, gitea.Issue{Title: "Design me", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(10, "alice", "@agent 进入设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d1", 10, "alice")); err != nil {
		t.Fatalf("handle d1: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("prompts after design start = %d, want 1", len(o.prompts("ses_1")))
	}
	rec, _, _ := store.Resource("gitea/demo/issue/10")
	designCommentID := rec.DesignCommentID
	if rec.DesignRound != 1 || designCommentID == 0 {
		t.Fatalf("resource after design start = %+v", rec)
	}
	confirm := g.addComment(10, "alice", "@agent 确定，进入研发")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d2", 10, "alice")); err != nil {
		t.Fatalf("handle approval confirmation: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("human confirmation must not call model: prompts=%d", len(o.prompts("ses_1")))
	}
	issue := g.issue(10)
	if !hasLabel(issue.Labels, "status/design-approved") || hasLabel(issue.Labels, "status/needs-design-review") ||
		hasLabel(issue.Labels, "status/design-in-progress") {
		t.Fatalf("labels after confirmation approval = %v", issue.Labels)
	}
	comments := g.commentsFor(10)
	if len(comments) != 4 {
		t.Fatalf("comments after confirmation = %d, want 4: %#v", len(comments), comments)
	}
	approval := comments[len(comments)-1]
	if approval.User.Login != "botuser" || !strings.Contains(approval.Body, "<!-- forgeagent:v1 delivery=d2 ") ||
		!strings.Contains(approval.Body, "已确认 @alice") || !strings.Contains(approval.Body, "status/design-approved") {
		t.Fatalf("approval comment = %q", approval.Body)
	}
	if !strings.Contains(approval.Body, "请指定负责人") {
		t.Fatalf("approval comment should ask for an assignee before auto-claim: %q", approval.Body)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.DesignPhase != "approved" || rec.ApprovedBy != "alice" || rec.ApprovedAt == "" ||
		rec.ApprovedRound != 1 || rec.ApprovedCommentID != confirm.ID || rec.ApprovedDesignCommentID != designCommentID ||
		rec.LastCommentID != confirm.ID || rec.Checkpoint == nil || rec.Checkpoint.Stage != "design:approved" {
		t.Fatalf("state after confirmation approval = %+v", rec)
	}
	if ok, _ := store.IsProcessed("demo:d2"); !ok {
		t.Fatal("approval delivery was not marked processed")
	}
	if issue.Assignees != nil && len(issue.Assignees) > 0 {
		t.Fatalf("approval must not auto-assign issue: %+v", issue.Assignees)
	}
	if hasLabel(issue.Labels, "status/in-progress") {
		t.Fatalf("approval must not claim in-progress: %v", issue.Labels)
	}
}

func TestWorkflowDesignReplayEditsOriginalRoundComment(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(10, gitea.Issue{Title: "Design replay", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(10, "alice", "@agent /design")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d1", 10, "alice")); err != nil {
		t.Fatalf("handle d1: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 || g.commentCreates != 1 || len(g.commentEdits) != 1 {
		t.Fatalf("after d1: prompts=%d creates=%d edits=%v", len(o.prompts("ses_1")), g.commentCreates, g.commentEdits)
	}
	rec, _, _ := store.Resource("gitea/demo/issue/10")
	if rec.DesignRound != 1 || rec.DesignCommentID == 0 {
		t.Fatalf("resource after d1 = %+v", rec)
	}
	designCommentID := rec.DesignCommentID

	replay := workflowEvent(event.DomainIssue, "comment", "created", "replay-d1", 10, "alice")
	replay.Replay = true
	replay.ReplayOf = "d1"
	replay.ReplyCommentID = designCommentID
	if err := sup.handle(ctx, replay); err != nil {
		t.Fatalf("handle design replay: %v", err)
	}
	if len(o.prompts("ses_1")) != 2 {
		t.Fatalf("prompts after replay = %d, want 2", len(o.prompts("ses_1")))
	}
	comments := g.commentsFor(10)
	if len(comments) != 2 || g.commentCreates != 1 {
		t.Fatalf("replay must edit the existing design comment: comments=%d creates=%d", len(comments), g.commentCreates)
	}
	if comments[1].ID != designCommentID || !strings.Contains(comments[1].Body, "assistant reply #2") ||
		!strings.Contains(comments[1].Body, "delivery=replay-d1") ||
		!strings.Contains(comments[1].Body, "replay_of=d1") {
		t.Fatalf("design replay comment = %+v", comments[1])
	}
	if len(g.commentEdits) != 2 || g.commentEdits[len(g.commentEdits)-1] != designCommentID {
		t.Fatalf("comment edits = %v", g.commentEdits)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.DesignRound != 1 || rec.DesignCommentID != designCommentID || rec.DesignPhase != "review" {
		t.Fatalf("resource after design replay = %+v", rec)
	}
	issue := g.issue(10)
	if !hasLabel(issue.Labels, "status/needs-design-review") || hasLabel(issue.Labels, "status/design-in-progress") {
		t.Fatalf("labels after design replay = %v", issue.Labels)
	}

	// Replaying the same original delivery again finds the edited comment by
	// its replay_of marker even without an explicit comment ID, and rotates to
	// the newest delivery without adding a new round.
	replay2 := workflowEvent(event.DomainIssue, "comment", "created", "replay-d1-2", 10, "alice")
	replay2.Replay = true
	replay2.ReplayOf = "d1"
	if err := sup.handle(ctx, replay2); err != nil {
		t.Fatalf("handle second design replay: %v", err)
	}
	comments = g.commentsFor(10)
	if len(comments) != 2 || g.commentCreates != 1 || comments[1].ID != designCommentID ||
		!strings.Contains(comments[1].Body, "assistant reply #3") ||
		!strings.Contains(comments[1].Body, "delivery=replay-d1-2") ||
		!strings.Contains(comments[1].Body, "replay_of=d1") {
		t.Fatalf("second design replay comments = %+v (creates=%d)", comments, g.commentCreates)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.DesignRound != 1 || rec.DesignCommentID != designCommentID {
		t.Fatalf("resource after second design replay = %+v", rec)
	}
	if ok, _ := store.IsProcessed("demo:replay-d1-2"); !ok {
		t.Fatal("design replay delivery not marked processed")
	}

	// If the original design comment was deleted, replay falls back to a new
	// comment while keeping the same design round.
	g.deleteComment(10, designCommentID)
	replay3 := workflowEvent(event.DomainIssue, "comment", "created", "replay-d1-3", 10, "alice")
	replay3.Replay = true
	replay3.ReplayOf = "d1"
	replay3.ReplyCommentID = designCommentID
	if err := sup.handle(ctx, replay3); err != nil {
		t.Fatalf("handle missing design replay: %v", err)
	}
	comments = g.commentsFor(10)
	if len(comments) != 2 || g.commentCreates != 2 {
		t.Fatalf("missing design fallback comments=%d creates=%d", len(comments), g.commentCreates)
	}
	recreated := comments[len(comments)-1]
	if recreated.ID == designCommentID || !strings.Contains(recreated.Body, "delivery=replay-d1-3") ||
		!strings.Contains(recreated.Body, "replay_of=d1") {
		t.Fatalf("recreated design comment = %+v", recreated)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.DesignRound != 1 || rec.DesignCommentID != recreated.ID || rec.DesignPhase != "review" {
		t.Fatalf("resource after missing design fallback = %+v", rec)
	}
}

func TestWorkflowDesignApprovalReplayEditsConfirmationComment(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(10, gitea.Issue{Title: "Approval replay", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(10, "alice", "@agent 进入设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d1", 10, "alice")); err != nil {
		t.Fatalf("handle d1: %v", err)
	}
	confirm := g.addComment(10, "alice", "@agent 确定，进入研发")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d2", 10, "alice")); err != nil {
		t.Fatalf("handle d2: %v", err)
	}
	rec, _, _ := store.Resource("gitea/demo/issue/10")
	if rec.ApprovedReplyCommentID == 0 || rec.ApprovedAt == "" || len(o.prompts("ses_1")) != 1 {
		t.Fatalf("approval state after d2 = %+v prompts=%d", rec, len(o.prompts("ses_1")))
	}
	approvalID := rec.ApprovedReplyCommentID
	approvedAt := rec.ApprovedAt
	comments := g.commentsFor(10)
	if len(comments) != 4 || comments[3].ID != approvalID {
		t.Fatalf("comments after approval = %+v", comments)
	}
	createsBefore := g.commentCreates

	replay := workflowEvent(event.DomainIssue, "comment", "created", "replay-d2", 10, "alice")
	replay.Replay = true
	replay.ReplayOf = "d2"
	replay.ReplyCommentID = approvalID
	if err := sup.handle(ctx, replay); err != nil {
		t.Fatalf("handle approval replay: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("approval replay must not call model: prompts=%d", len(o.prompts("ses_1")))
	}
	comments = g.commentsFor(10)
	if len(comments) != 4 || g.commentCreates != createsBefore {
		t.Fatalf("approval replay must edit in place: comments=%d creates=%d/%d", len(comments), g.commentCreates, createsBefore)
	}
	if comments[3].ID != approvalID || !strings.Contains(comments[3].Body, "delivery=replay-d2") ||
		!strings.Contains(comments[3].Body, "replay_of=d2") || !strings.Contains(comments[3].Body, "已确认 @alice") {
		t.Fatalf("approval replay comment = %+v", comments[3])
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.ApprovedBy != "alice" || rec.ApprovedAt != approvedAt || rec.ApprovedCommentID != confirm.ID ||
		rec.ApprovedRound != 1 || rec.ApprovedReplyCommentID != approvalID || rec.DesignPhase != "approved" {
		t.Fatalf("approval state after replay = %+v", rec)
	}
	if !hasLabel(g.issue(10).Labels, "status/design-approved") {
		t.Fatalf("approval replay changed labels: %v", g.issue(10).Labels)
	}

	// Marker-only replay (no explicit comment ID) still edits the same reply.
	replay2 := workflowEvent(event.DomainIssue, "comment", "created", "replay-d2-2", 10, "alice")
	replay2.Replay = true
	replay2.ReplayOf = "d2"
	if err := sup.handle(ctx, replay2); err != nil {
		t.Fatalf("handle second approval replay: %v", err)
	}
	comments = g.commentsFor(10)
	if len(comments) != 4 || g.commentCreates != createsBefore || comments[3].ID != approvalID ||
		!strings.Contains(comments[3].Body, "delivery=replay-d2-2") {
		t.Fatalf("second approval replay comments = %+v (creates=%d)", comments, g.commentCreates)
	}

	// If the original approval comment was deleted, replay recreates one while
	// preserving the original approval metadata.
	g.deleteComment(10, approvalID)
	replay3 := workflowEvent(event.DomainIssue, "comment", "created", "replay-d2-3", 10, "alice")
	replay3.Replay = true
	replay3.ReplayOf = "d2"
	replay3.ReplyCommentID = approvalID
	if err := sup.handle(ctx, replay3); err != nil {
		t.Fatalf("handle missing approval replay: %v", err)
	}
	comments = g.commentsFor(10)
	if len(comments) != 4 || g.commentCreates != createsBefore+1 {
		t.Fatalf("missing approval fallback comments=%d creates=%d", len(comments), g.commentCreates)
	}
	recreated := comments[len(comments)-1]
	if recreated.ID == approvalID || !strings.Contains(recreated.Body, "delivery=replay-d2-3") ||
		!strings.Contains(recreated.Body, "replay_of=d2") || !strings.Contains(recreated.Body, "已确认 @alice") {
		t.Fatalf("recreated approval comment = %+v", recreated)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.ApprovedAt != approvedAt || rec.ApprovedCommentID != confirm.ID || rec.ApprovedReplyCommentID != recreated.ID {
		t.Fatalf("approval state after fallback = %+v", rec)
	}
}

func TestDesignConfirmationIntentDetection(t *testing.T) {
	commands := designrules.DefaultCommands()
	cases := []struct {
		body string
		want bool
	}{
		{"@opencode design-approved", true},
		{"DESIGN-APPROVED @opencode", true},
		{"LGTM", true},
		{"@agent 确定，进入研发", true},
		{"@agent 已确定，进入开发", true},
		{"@agent 确定，进入开发", true},
		{"@agent 进入开发", false},
		{"@agent 确认，进入研发，辛苦", false},
		{"确认，不需要修改", false},
		{"确认但需要改一下", false},
		{"不确定，再想想", false},
		{"@agent 请补充失败回滚", false},
	}
	for _, tc := range cases {
		if got := isDesignConfirmation(tc.body, commands); got != tc.want {
			t.Errorf("isDesignConfirmation(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestWorkflowHumanReviewMergeAndCleanup(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	// Linked issue #10 is implementation-locked and should be cleaned up.
	g.seedIssue(10, gitea.Issue{
		Title: "Issue 10", State: "open", User: gitea.User{Login: "alice"},
		Assignees: []gitea.User{{Login: "alice"}},
		Labels:    []gitea.Label{{ID: 5, Name: "status/in-progress"}},
	})
	pr := gitea.PullRequest{
		Title: "Fix #10", Body: "Closes #10", State: "open", Mergeable: true,
		User:               gitea.User{Login: "alice"},
		RequestedReviewers: []gitea.User{{Login: "alice"}},
	}
	pr.Head.Ref = "feat/fix-10"
	pr.Head.SHA = "sha1"
	pr.Base.Ref = "main"
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(20, pr, gitea.Issue{
		Title: "Fix #10", State: "open", User: gitea.User{Login: "alice"},
		Labels: []gitea.Label{{ID: 4, Name: "status/needs-human-review"}},
	})
	g.status["sha1"] = "success"
	g.addReview(20, gitea.Review{State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "sha1"})

	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "p1", 20, "alice")); err != nil {
		t.Fatalf("handle p1: %v", err)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("merge-only event should not call model: %v", o.prompts("ses_1"))
	}
	if len(g.merges) != 1 || g.mergedBody["Do"] != "squash" || g.mergedBody["head_commit_id"] != "sha1" {
		t.Fatalf("merge body = %#v (merges=%d)", g.mergedBody, len(g.merges))
	}
	if len(g.deletedBranches) == 0 || g.deletedBranches[0] != "feat/fix-10" {
		t.Fatalf("deleted branches = %v", g.deletedBranches)
	}
	linked := g.issue(10)
	if linked.State != "closed" || len(linked.Assignees) != 0 || hasLabel(linked.Labels, "status/in-progress") {
		t.Fatalf("linked issue not cleaned: %+v", linked)
	}
	rec, ok, _ := store.Resource("gitea/demo/pr/20")
	if !ok || rec.HeadSHA != "sha1" || len(rec.Reviewers) != 1 || rec.Reviewers[0] != "alice" {
		t.Fatalf("resource after merge = %+v (ok=%v)", rec, ok)
	}
}

func TestWorkflowHumanReviewWaitsForAllReviewersAndCurrentHead(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "PR", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/x"
	pr.Head.SHA = "sha2"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}, {Login: "bob"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(21, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["sha2"] = "success"
	g.permissions["bob"] = "write"
	// Approval from alice bound to an old head doesn't count for sha2.
	g.addReview(21, gitea.Review{State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "sha1"})

	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "p1", 21, "alice")); err != nil {
		t.Fatalf("handle p1: %v", err)
	}
	if len(g.merges) != 0 || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("must not merge on stale approval: merges=%d prompts=%d", len(g.merges), len(o.prompts("ses_1")))
	}
	// Bob's approval also bound to wrong head; still no merge.
	g.addReview(21, gitea.Review{State: "APPROVED", User: gitea.User{Login: "bob"}, CommitID: "sha1"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "p2", 21, "bob")); err != nil {
		t.Fatalf("handle p2: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("must not merge on old head approvals")
	}
	// Both approve sha2 -> merge.
	g.addReview(21, gitea.Review{State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "sha2"})
	g.addReview(21, gitea.Review{State: "APPROVED", User: gitea.User{Login: "bob"}, CommitID: "sha2"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "p3", 21, "alice")); err != nil {
		t.Fatalf("handle p3: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("expected merge after all reviewers approve current head, merges=%d", len(g.merges))
	}
}

func TestWorkflowPRReviewRepair(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "PR repair", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/repair"
	pr.Head.SHA = "head1"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(22, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["head1"] = "success"
	g.addReview(22, gitea.Review{State: "REQUEST_CHANGES", Body: "please fix the bug", User: gitea.User{Login: "alice"}, CommitID: "head1"})
	g.addReviewComment(1, gitea.ReviewComment{Body: "inline note", User: gitea.User{Login: "alice"}, CommitID: "head1", Path: "a.go"})

	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "r1", 22, "alice")); err != nil {
		t.Fatalf("handle r1: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("expected repair turn, prompts=%d", len(o.prompts("ses_1")))
	}
	prompt := o.prompts("ses_1")[0]
	for _, want := range []string{
		"please fix the bug", "inline note", "Designated reviewers: alice", "head1",
		"PR review response traceability (mandatory)",
		"## 本轮评审处理摘要",
		"| 来源 | 评审意见 | 处理结果 | 代码/验证 |",
		"已修复 / 部分修复 / 暂不采纳（原因） / 待确认",
		"Never put review/comment IDs in source code",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("repair prompt missing %q\n%s", want, prompt)
		}
	}
	comments := g.commentsFor(22)
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "assistant reply #1") {
		t.Fatalf("repair reply = %#v", comments)
	}
	if len(g.merges) != 0 {
		t.Fatalf("repair turn must not merge")
	}
	rec, _, _ := store.Resource("gitea/demo/pr/22")
	if rec.LastReviewID == 0 || rec.LastReviewCommentID == 0 || rec.HeadSHA != "head1" {
		t.Fatalf("resource after repair = %+v", rec)
	}
}

func TestWorkflowAutoMergeAndHighRiskEscalation(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	mk := func(num int, sha string) {
		pr := gitea.PullRequest{Title: "auto", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
		pr.Head.Ref = fmt.Sprintf("feat/auto-%d", num)
		pr.Head.SHA = sha
		pr.Base.Ref = "main"
		g.seedPR(num, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
		g.status[sha] = "success"
	}
	mk(30, "auto1")
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "state", "opened", "a1", 30, "alice")); err != nil {
		t.Fatalf("handle a1: %v", err)
	}
	if len(g.merges) != 1 || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("expected auto merge without model: merges=%d prompts=%d", len(g.merges), len(o.prompts("ses_1")))
	}

	// High-risk diff escalates to human review instead of merging.
	mk(31, "auto2")
	g.diffs[31] = "--- a/internal/auth/session.go\n+++ b/internal/auth/session.go\n@@ -1 +1 @@\n-a\n+b\n"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "state", "opened", "a2", 31, "alice")); err != nil {
		t.Fatalf("handle a2: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("high-risk PR must not auto merge, merges=%d", len(g.merges))
	}
	if !hasLabel(g.issue(31).Labels, "status/needs-human-review") {
		t.Fatalf("high-risk PR not escalated: %v", g.issue(31).Labels)
	}
}

func TestWorkflowAutoMergeDelayPendingAndDueMerge(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	var dueCalls []eventstream.MergeDue
	sup.mergeScheduleHook = func(_ context.Context, due eventstream.MergeDue, deadline time.Time) (eventstream.ScheduleRef, error) {
		if !deadline.Equal(now.Add(5 * time.Minute)) {
			t.Errorf("scheduled deadline = %s, want %s", deadline, now.Add(5*time.Minute))
		}
		dueCalls = append(dueCalls, due)
		return testMergeScheduleRef(sup, uint64(len(dueCalls))), nil
	}
	pr := gitea.PullRequest{Title: "Delayed auto merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/delay"
	pr.Head.SHA = "delay-head"
	pr.Base.Ref = "main"
	g.seedPR(35, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["delay-head"] = "success"

	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-open", 35, "gitea-actions")); err != nil {
		t.Fatalf("handle arm: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("must not merge before delay: merges=%d", len(g.merges))
	}
	if len(dueCalls) != 1 || dueCalls[0].PendingID == "" || dueCalls[0].HeadSHA != "delay-head" {
		t.Fatalf("scheduled due calls = %+v", dueCalls)
	}
	rec, _, _ := store.Resource("gitea/demo/pr/35")
	if rec.MergePending == nil || rec.MergePending.PendingID != dueCalls[0].PendingID ||
		rec.MergePending.DeadlineAt != now.Add(5*time.Minute).Format(time.RFC3339) ||
		rec.MergePending.ScheduleSeq != 1 || rec.MergePending.ScheduleStream == "" {
		t.Fatalf("pending state = %+v", rec.MergePending)
	}
	comments := g.commentsFor(35)
	if len(comments) != 1 || comments[0].User.Login != "botuser" ||
		!strings.Contains(comments[0].Body, "自动合并已排期") ||
		!strings.Contains(comments[0].Body, "forgeagent:merge-pending pr=35") {
		t.Fatalf("pending notice comments = %+v", comments)
	}
	noticeID := comments[0].ID

	// Repeated status before deadline must not reset deadline or post another comment.
	now = now.Add(2 * time.Minute)
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-repeat", 35, "gitea-actions")); err != nil {
		t.Fatalf("handle repeat status: %v", err)
	}
	if len(g.merges) != 0 || len(dueCalls) != 1 || len(g.commentsFor(35)) != 1 {
		t.Fatalf("repeat status changed pending: merges=%d calls=%d comments=%d", len(g.merges), len(dueCalls), len(g.commentsFor(35)))
	}
	rec, _, _ = store.Resource("gitea/demo/pr/35")
	if rec.MergePending == nil || rec.MergePending.DeadlineAt != now.Add(3*time.Minute).Format(time.RFC3339) {
		t.Fatalf("deadline reset on repeat: %+v", rec.MergePending)
	}

	// Due wake-up merges after the deadline and updates the same notice.
	now = now.Add(3*time.Minute + time.Second)
	dueEvent := workflowEvent(event.DomainPR, "merge", "due", mergeDueDelivery(dueCalls[0].PendingID), 35, "forgeagent-scheduler")
	if err := sup.handle(ctx, dueEvent); err != nil {
		t.Fatalf("handle due: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("due merge count = %d, want 1", len(g.merges))
	}
	rec, _, _ = store.Resource("gitea/demo/pr/35")
	if rec.MergePending != nil {
		t.Fatalf("pending not cleared after merge: %+v", rec.MergePending)
	}
	comments = g.commentsFor(35)
	if len(comments) != 1 || comments[0].ID != noticeID || !strings.Contains(comments[0].Body, "已自动合并") ||
		strings.Contains(comments[0].Body, "自动合并已排期") {
		t.Fatalf("merged notice = %+v", comments)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("auto-merge delay must not call model: %v", o.prompts("ses_1"))
	}

	// Stale due event after completion is a no-op.
	if err := sup.handle(ctx, dueEvent); err != nil {
		t.Fatalf("handle duplicate due: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("duplicate due merged again: %d", len(g.merges))
	}
}

func TestWorkflowAutoMergeDelayCanceledByCommentAndStaleDueNoop(t *testing.T) {
	g, _, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	var pendingID string
	var deletedRefs []eventstream.ScheduleRef
	sup.mergeScheduleHook = func(_ context.Context, due eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
		pendingID = due.PendingID
		return testMergeScheduleRef(sup, 9), nil
	}
	// Deletion failures are best-effort: cancellation and stale-due no-op must
	// still succeed using the authoritative KV state.
	sup.mergeDeleteScheduleHook = func(_ context.Context, ref eventstream.ScheduleRef) error {
		deletedRefs = append(deletedRefs, ref)
		return errors.New("simulated delete failure")
	}
	pr := gitea.PullRequest{Title: "Cancel delayed merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/cancel-delay"
	pr.Head.SHA = "cancel-head"
	pr.Base.Ref = "main"
	g.seedPR(36, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["cancel-head"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-arm-cancel", 36, "gitea-actions")); err != nil {
		t.Fatalf("arm: %v", err)
	}
	if pendingID == "" || len(g.merges) != 0 {
		t.Fatalf("arm state pending=%q merges=%d", pendingID, len(g.merges))
	}
	// Any new participant comment cancels the countdown.
	c := g.addComment(36, "alice", "先等一下，先不要合并")
	ev := workflowEvent(event.DomainPR, "comment", "created", "delay-human-comment", 36, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("cancel comment: %v", err)
	}
	rec, _, _ := store.Resource("gitea/demo/pr/36")
	if rec.MergePending != nil || len(g.merges) != 0 {
		t.Fatalf("comment must cancel pending: pending=%+v merges=%d", rec.MergePending, len(g.merges))
	}
	if len(deletedRefs) != 1 || deletedRefs[0] != testMergeScheduleRef(sup, 9) {
		t.Fatalf("best-effort schedule delete refs = %+v", deletedRefs)
	}
	comments := g.commentsFor(36)
	if len(comments) != 2 {
		t.Fatalf("comments after cancel = %d, want 2", len(comments))
	}
	foundNotice := false
	for _, c := range comments {
		if strings.Contains(c.Body, "forgeagent:merge-pending pr=36") {
			foundNotice = true
			if !strings.Contains(c.Body, "已取消自动合并") || !strings.Contains(c.Body, "新的参与人评论") {
				t.Fatalf("canceled notice = %+v", c)
			}
		}
	}
	if !foundNotice {
		t.Fatalf("missing canceled pending notice: %+v", comments)
	}
	// Old due message arrives after cancel: must not merge.
	now = now.Add(6 * time.Minute)
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "merge", "due", mergeDueDelivery(pendingID), 36, "forgeagent-scheduler")); err != nil {
		t.Fatalf("stale due: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("stale due merged canceled PR: merges=%d", len(g.merges))
	}
	rec, _, _ = store.Resource("gitea/demo/pr/36")
	if rec.MergePending != nil {
		t.Fatalf("stale due rearmed pending: %+v", rec.MergePending)
	}
}

func TestWorkflowAutoMergeDelayCancelsOnChecksFailure(t *testing.T) {
	g, _, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	sup.mergeScheduleHook = func(_ context.Context, _ eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
		return testMergeScheduleRef(sup, 1), nil
	}
	pr := gitea.PullRequest{Title: "CI cancel delayed merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/ci-cancel"
	pr.Head.SHA = "ci-cancel-head"
	pr.Base.Ref = "main"
	g.seedPR(37, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["ci-cancel-head"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-arm-ci", 37, "gitea-actions")); err != nil {
		t.Fatalf("arm: %v", err)
	}
	g.status["ci-cancel-head"] = "failure"
	now = now.Add(time.Minute)
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "failure", "delay-ci-failure", 37, "gitea-actions")); err != nil {
		t.Fatalf("status failure: %v", err)
	}
	rec, _, _ := store.Resource("gitea/demo/pr/37")
	if rec.MergePending != nil || len(g.merges) != 0 {
		t.Fatalf("checks failure must cancel pending: pending=%+v merges=%d", rec.MergePending, len(g.merges))
	}
	comments := g.commentsFor(37)
	last := comments[len(comments)-1]
	if !strings.Contains(last.Body, "已取消自动合并") || !strings.Contains(last.Body, "CI 检查未通过") {
		t.Fatalf("canceled notice after checks failure = %+v", last)
	}
}

func TestWorkflowAutoMergeDelayRearmsInPlaceAndHeadChangeCancels(t *testing.T) {
	g, _, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	var dueCalls []eventstream.MergeDue
	var deletedRefs []eventstream.ScheduleRef
	sup.mergeScheduleHook = func(_ context.Context, due eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
		dueCalls = append(dueCalls, due)
		return testMergeScheduleRef(sup, uint64(len(dueCalls))), nil
	}
	sup.mergeDeleteScheduleHook = func(_ context.Context, ref eventstream.ScheduleRef) error {
		deletedRefs = append(deletedRefs, ref)
		return nil
	}
	pr := gitea.PullRequest{Title: "Rearm delayed merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/rearm-delay"
	pr.Head.SHA = "rearm-head"
	pr.Base.Ref = "main"
	g.seedPR(38, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["rearm-head"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-rearm-arm", 38, "gitea-actions")); err != nil {
		t.Fatalf("arm: %v", err)
	}
	if len(dueCalls) != 1 || len(g.commentsFor(38)) != 1 {
		t.Fatalf("arm due=%d comments=%d", len(dueCalls), len(g.commentsFor(38)))
	}
	noticeID := g.commentsFor(38)[0].ID

	// New review feedback cancels the countdown and updates the single notice.
	g.addReview(38, gitea.Review{State: "COMMENTED", Body: "please check edge case", User: gitea.User{Login: "alice"}, CommitID: "rearm-head"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "delay-rearm-review", 38, "alice")); err != nil {
		t.Fatalf("review cancel: %v", err)
	}
	rec, _, _ := store.Resource("gitea/demo/pr/38")
	if rec.MergePending != nil || len(g.merges) != 0 {
		t.Fatalf("review must cancel pending: pending=%+v merges=%d", rec.MergePending, len(g.merges))
	}
	comments := g.commentsFor(38)
	if len(comments) != 1 || comments[0].ID != noticeID || !strings.Contains(comments[0].Body, "已取消自动合并") ||
		!strings.Contains(comments[0].Body, "新的评审反馈") {
		t.Fatalf("review canceled notice = %+v", comments)
	}
	if len(deletedRefs) != 1 || deletedRefs[0] != testMergeScheduleRef(sup, 1) {
		t.Fatalf("deleted refs after review cancel = %+v", deletedRefs)
	}

	// A new eligible event re-arms in place using the same notice comment.
	now = now.Add(time.Minute)
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-rearm-again", 38, "gitea-actions")); err != nil {
		t.Fatalf("rearm: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/pr/38")
	if rec.MergePending == nil || rec.MergePending.PendingID != dueCalls[1].PendingID ||
		rec.MergePending.DeadlineAt != now.Add(5*time.Minute).Format(time.RFC3339) ||
		rec.MergePending.ScheduleStream != eventstream.ScheduleStreamName(sup.cfg.KVPrefix) ||
		rec.MergePending.ScheduleSeq != 2 {
		t.Fatalf("rearmed pending = %+v due=%+v", rec.MergePending, dueCalls)
	}
	comments = g.commentsFor(38)
	if len(comments) != 1 || comments[0].ID != noticeID ||
		!strings.Contains(comments[0].Body, "自动合并已排期") || !strings.Contains(comments[0].Body, "forgeagent:merge-pending pr=38") {
		t.Fatalf("comments after rearm = %+v", comments)
	}

	// Head change cancels the countdown for the old head.
	oldPendingID := dueCalls[1].PendingID
	g.mu.Lock()
	g.prs[38].Head.SHA = "rearm-head-2"
	g.mu.Unlock()
	g.status["rearm-head-2"] = "pending"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "state", "synchronize", "delay-rearm-head-change", 38, "alice")); err != nil {
		t.Fatalf("head change: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/pr/38")
	if rec.MergePending != nil || len(g.merges) != 0 {
		t.Fatalf("head change must cancel pending: pending=%+v merges=%d", rec.MergePending, len(g.merges))
	}
	if len(deletedRefs) != 2 || deletedRefs[1] != testMergeScheduleRef(sup, 2) {
		t.Fatalf("deleted refs after head change = %+v", deletedRefs)
	}
	foundHeadCancel := false
	for _, c := range g.commentsFor(38) {
		if c.ID == noticeID && strings.Contains(c.Body, "已取消自动合并") && strings.Contains(c.Body, "head 已变更") {
			foundHeadCancel = true
		}
	}
	if !foundHeadCancel {
		t.Fatalf("missing head-change canceled notice: %+v", g.commentsFor(38))
	}

	// Old scheduled wake-up is stale and must not merge or re-arm.
	now = now.Add(6 * time.Minute)
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "merge", "due", mergeDueDelivery(oldPendingID), 38, "forgeagent-scheduler")); err != nil {
		t.Fatalf("stale due: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("stale due merged after head change: %d", len(g.merges))
	}
	if len(deletedRefs) != 2 {
		t.Fatalf("stale due must not trigger another delete: %+v", deletedRefs)
	}

	// Once CI passes on the new head, a fresh schedule is armed in place.
	g.status["rearm-head-2"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "delay-rearm-new-head", 38, "gitea-actions")); err != nil {
		t.Fatalf("arm new head: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/pr/38")
	if rec.MergePending == nil || !strings.EqualFold(rec.MergePending.HeadSHA, "rearm-head-2") ||
		rec.MergePending.PendingID == oldPendingID || rec.MergePending.NoticeCommentID != noticeID ||
		rec.MergePending.ScheduleSeq != 3 {
		t.Fatalf("new head pending = %+v", rec.MergePending)
	}
}

func TestWorkflowAutoMergeDelayDueRechecksGuards(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*workflowFakeGitea, *Supervisor)
		wantReason string
		wantLabel  bool
	}{
		{
			name: "checks failure",
			mutate: func(g *workflowFakeGitea, _ *Supervisor) {
				g.status["guard-head"] = "failure"
			},
			wantReason: "CI 检查未通过",
		},
		{
			name: "high risk escalation",
			mutate: func(g *workflowFakeGitea, _ *Supervisor) {
				g.diffs[42] = "--- a/internal/auth/session.go\n+++ b/internal/auth/session.go\n@@ -1 +1 @@\n-a\n+b\n"
			},
			wantReason: "高风险",
			wantLabel:  true,
		},
		{
			name: "auto merge disabled",
			mutate: func(_ *workflowFakeGitea, sup *Supervisor) {
				sup.projects["demo"].Workflow.PR.AutoMerge = false
			},
			wantReason: "未开启自动合并",
		},
		{
			name: "pr not mergeable",
			mutate: func(g *workflowFakeGitea, _ *Supervisor) {
				g.mu.Lock()
				g.prs[42].Mergeable = false
				g.mu.Unlock()
			},
			wantReason: "不可合并",
		},
		{
			name: "human review label",
			mutate: func(g *workflowFakeGitea, _ *Supervisor) {
				g.setIssueLabels(42, "status/needs-human-review")
			},
			wantReason: "人工评审",
			wantLabel:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, _, sup, store := newWorkflowFixture(t)
			ctx := context.Background()
			sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
			now := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
			sup.now = func() time.Time { return now }
			var due eventstream.MergeDue
			sup.mergeScheduleHook = func(_ context.Context, d eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
				due = d
				return testMergeScheduleRef(sup, 1), nil
			}
			pr := gitea.PullRequest{Title: "Guard due", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
			pr.Head.Ref = "feat/guard-due"
			pr.Head.SHA = "guard-head"
			pr.Base.Ref = "main"
			g.seedPR(42, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
			g.status["guard-head"] = "success"
			if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "guard-arm", 42, "gitea-actions")); err != nil {
				t.Fatalf("arm: %v", err)
			}
			if due.PendingID == "" {
				t.Fatal("pending was not armed")
			}
			tc.mutate(g, sup)
			now = now.Add(5*time.Minute + time.Second)
			if err := sup.handle(ctx, workflowEvent(event.DomainPR, "merge", "due", mergeDueDelivery(due.PendingID), 42, "forgeagent-scheduler")); err != nil {
				t.Fatalf("due: %v", err)
			}
			if len(g.merges) != 0 {
				t.Fatalf("guard violation merged: %d", len(g.merges))
			}
			rec, _, _ := store.Resource("gitea/demo/pr/42")
			if rec.MergePending != nil {
				t.Fatalf("pending not cleared after cancel: %+v", rec.MergePending)
			}
			found := false
			for _, c := range g.commentsFor(42) {
				if strings.Contains(c.Body, "forgeagent:merge-pending pr=42") &&
					strings.Contains(c.Body, "已取消自动合并") && strings.Contains(c.Body, tc.wantReason) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing canceled notice containing %q: %+v", tc.wantReason, g.commentsFor(42))
			}
			if tc.wantLabel && !hasLabel(g.issue(42).Labels, "status/needs-human-review") {
				t.Fatalf("expected human review label, labels=%v", g.issue(42).Labels)
			}
		})
	}
}

func TestWorkflowAutoMergeDelaySurvivesWorkerRestart(t *testing.T) {
	g, _, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 5, 0, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	var due eventstream.MergeDue
	sup.mergeScheduleHook = func(_ context.Context, d eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
		due = d
		return testMergeScheduleRef(sup, 1), nil
	}
	pr := gitea.PullRequest{Title: "Restart delayed merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/restart-delay"
	pr.Head.SHA = "restart-head"
	pr.Base.Ref = "main"
	g.seedPR(43, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["restart-head"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "restart-arm", 43, "gitea-actions")); err != nil {
		t.Fatalf("arm: %v", err)
	}
	if due.PendingID == "" {
		t.Fatal("pending was not armed")
	}

	// Simulate a worker restart: a new supervisor loads the same durable KV
	// state and handles the scheduled wake-up.
	restarted, err := NewSupervisor(sup.cfg, store, sup.oc, t.Logf)
	if err != nil {
		t.Fatalf("restart supervisor: %v", err)
	}
	now = now.Add(5*time.Minute + time.Second)
	restarted.now = func() time.Time { return now }
	if err := restarted.handle(ctx, workflowEvent(event.DomainPR, "merge", "due", mergeDueDelivery(due.PendingID), 43, "forgeagent-scheduler")); err != nil {
		t.Fatalf("due after restart: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("restart due merge count = %d, want 1", len(g.merges))
	}
	rec, _, _ := store.Resource("gitea/demo/pr/43")
	if rec.MergePending != nil {
		t.Fatalf("pending not cleared after restart merge: %+v", rec.MergePending)
	}
	comments := g.commentsFor(43)
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "已自动合并") {
		t.Fatalf("restart merged notice = %+v", comments)
	}
}

func TestWorkflowAutoMergeDelayReconcileFallbackMergesExpiredPending(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 5, 30, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	sup.mergeScheduleHook = func(_ context.Context, _ eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
		return testMergeScheduleRef(sup, 1), nil
	}
	pr := gitea.PullRequest{Title: "Reconcile delayed merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/reconcile-delay"
	pr.Head.SHA = "reconcile-head"
	pr.Base.Ref = "main"
	g.seedPR(45, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["reconcile-head"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "reconcile-arm", 45, "gitea-actions")); err != nil {
		t.Fatalf("arm: %v", err)
	}
	// The NATS due wake-up is lost; reconcile still scans expired pending state.
	now = now.Add(6 * time.Minute)
	runCtx, cancel := context.WithCancel(ctx)
	events := make(chan event.Event, 2)
	sup.sched = scheduler.NewScheduler(runCtx, func(_ context.Context, b event.Event) error {
		events <- b
		return nil
	}, t.Logf, 1, 0)
	sup.reconcileOnce(ctx)
	var swept event.Event
	select {
	case swept = <-events:
	case <-time.After(2 * time.Second):
		cancel()
		sup.sched.Wait()
		t.Fatal("reconcile did not submit expired pending PR")
	}
	cancel()
	sup.sched.Wait()
	if swept.Kind != "reconcile" || swept.Domain != event.DomainPR || swept.Number != 45 {
		t.Fatalf("reconcile event = %+v", swept)
	}
	if err := sup.handle(ctx, swept); err != nil {
		t.Fatalf("handle reconcile fallback: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("reconcile fallback merge count = %d, want 1", len(g.merges))
	}
	rec, _, _ := store.Resource("gitea/demo/pr/45")
	if rec.MergePending != nil {
		t.Fatalf("pending not cleared after reconcile merge: %+v", rec.MergePending)
	}
	comments := g.commentsFor(45)
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "已自动合并") {
		t.Fatalf("reconcile merged notice = %+v", comments)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("reconcile fallback must not call model: %v", o.prompts("ses_1"))
	}
}

func TestWorkflowHumanReviewMergeIgnoresAutoMergeDelay(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "Human merge unchanged", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/human-delay"
	pr.Head.SHA = "human-head"
	pr.Base.Ref = "main"
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(44, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["human-head"] = "success"
	g.addReview(44, gitea.Review{State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "human-head"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "human-delay-merge", 44, "alice")); err != nil {
		t.Fatalf("human review merge: %v", err)
	}
	if len(g.merges) != 1 || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("human review path must still merge immediately: merges=%d prompts=%d",
			len(g.merges), len(o.prompts("ses_1")))
	}
	rec, _, _ := store.Resource("gitea/demo/pr/44")
	if rec.MergePending != nil {
		t.Fatalf("human review merge must not arm pending: %+v", rec.MergePending)
	}
	for _, c := range g.commentsFor(44) {
		if strings.Contains(c.Body, "forgeagent:merge-pending") {
			t.Fatalf("human review merge must not post pending notice: %+v", c)
		}
	}
}

func TestWorkflowPRBareFeedbackDeferredUntilExplicitMention(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "Deferred feedback", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/deferred"
	pr.Head.SHA = "deferred-head"
	pr.Base.Ref = "main"
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(62, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["deferred-head"] = "success"

	// Bare comments, COMMENTED reviews and inline comments do not start a model
	// turn; they are recorded as deferred context and consumed by the cursor.
	c1 := g.addComment(62, "alice", "这个边界需要调整一下")
	ev := workflowEvent(event.DomainPR, "comment", "created", "deferred-comment", 62, "alice")
	ev.TriggerCommentID = c1.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle bare comment: %v", err)
	}
	if len(o.prompts("ses_1")) != 0 || len(g.commentsFor(62)) != 1 {
		t.Fatalf("bare comment must not trigger model or reply: prompts=%d comments=%d", len(o.prompts("ses_1")), len(g.commentsFor(62)))
	}
	rec, _, _ := store.Resource("gitea/demo/pr/62")
	if rec.LastCommentID != c1.ID || len(rec.DeferredFeedback) != 1 || !strings.Contains(rec.DeferredFeedback[0].Body, "这个边界需要调整一下") {
		t.Fatalf("state after bare comment = %+v", rec)
	}

	g.addReview(62, gitea.Review{ID: 1, State: "COMMENTED", Body: "评审讨论：注意回滚", User: gitea.User{Login: "alice"}, CommitID: "deferred-head"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "deferred-review", 62, "alice")); err != nil {
		t.Fatalf("handle bare review: %v", err)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("bare COMMENTED review must not trigger model: %d", len(o.prompts("ses_1")))
	}
	g.addReviewComment(1, gitea.ReviewComment{ID: 1, Body: "这里最好加测试", User: gitea.User{Login: "alice"}, CommitID: "deferred-head", Path: "internal/x.go"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review_comment", "created", "deferred-inline", 62, "alice")); err != nil {
		t.Fatalf("handle bare inline: %v", err)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("bare inline comment must not trigger model: %d", len(o.prompts("ses_1")))
	}
	rec, _, _ = store.Resource("gitea/demo/pr/62")
	if len(rec.DeferredFeedback) != 3 {
		t.Fatalf("deferred feedback = %+v", rec.DeferredFeedback)
	}

	// Explicit @bot mention triggers one turn carrying all deferred context.
	c2 := g.addComment(62, "alice", "@agent 请按上面的评审意见修改")
	ev = workflowEvent(event.DomainPR, "comment", "created", "deferred-addressed", 62, "alice")
	ev.TriggerCommentID = c2.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle addressed comment: %v", err)
	}
	prompts := o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("addressed feedback prompts = %d, want 1", len(prompts))
	}
	for _, want := range []string{"@agent 请按上面的评审意见修改", "这个边界需要调整一下", "评审讨论：注意回滚", "这里最好加测试"} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("repair prompt missing %q:\n%s", want, prompts[0])
		}
	}
	rec, _, _ = store.Resource("gitea/demo/pr/62")
	if len(rec.DeferredFeedback) != 0 || rec.LastCommentID != c2.ID || rec.LastReviewID != 1 || rec.LastReviewCommentID != 1 {
		t.Fatalf("state after addressed turn = %+v", rec)
	}
}

func TestWorkflowHumanReviewBareCommentDoesNotAutoMerge(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "Bare comment no merge", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/bare-no-merge"
	pr.Head.SHA = "bare-merge-head"
	pr.Base.Ref = "main"
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(63, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["bare-merge-head"] = "success"
	g.addReview(63, gitea.Review{ID: 1, State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "bare-merge-head"})
	c := g.addComment(63, "alice", "讨论一下，先不要合并")
	ev := workflowEvent(event.DomainPR, "comment", "created", "bare-no-merge-comment", 63, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle bare comment: %v", err)
	}
	if len(g.merges) != 0 || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("bare comment event must neither merge nor call model: merges=%d prompts=%d", len(g.merges), len(o.prompts("ses_1")))
	}
	// A later system status event can still perform the guarded merge.
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "bare-no-merge-status", 63, "gitea-actions")); err != nil {
		t.Fatalf("handle status: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("status event merge count = %d, want 1", len(g.merges))
	}
}

func TestWorkflowPRRequestChangesAutoTriggersOnlyDesignatedReviewer(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.permissions["bob"] = "write"
	pr := gitea.PullRequest{Title: "Request changes reviewer", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/request-changes"
	pr.Head.SHA = "rc-head"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(64, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["rc-head"] = "success"

	// Non-designated reviewer request changes are deferred, not auto-triggered.
	g.addReview(64, gitea.Review{ID: 1, State: "REQUEST_CHANGES", Body: "非指定评审人建议", User: gitea.User{Login: "bob"}, CommitID: "rc-head"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "rc-non-designated", 64, "bob")); err != nil {
		t.Fatalf("handle non-designated review: %v", err)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("non-designated request changes must not auto-trigger: %d", len(o.prompts("ses_1")))
	}

	// Designated reviewer REQUEST_CHANGES triggers without an @mention and
	// includes its inline comments plus deferred previous context.
	g.addReview(64, gitea.Review{ID: 2, State: "REQUEST_CHANGES", Body: "指定评审人要求修改", User: gitea.User{Login: "alice"}, CommitID: "rc-head"})
	g.addReviewComment(2, gitea.ReviewComment{ID: 1, Body: "请补一个测试", User: gitea.User{Login: "alice"}, CommitID: "rc-head", Path: "internal/y.go"})
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "rc-designated", 64, "alice")); err != nil {
		t.Fatalf("handle designated review: %v", err)
	}
	prompts := o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("designated request changes prompts = %d, want 1", len(prompts))
	}
	for _, want := range []string{"指定评审人要求修改", "请补一个测试", "非指定评审人建议"} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("request changes prompt missing %q:\n%s", want, prompts[0])
		}
	}
	rec, _, _ := store.Resource("gitea/demo/pr/64")
	if len(rec.DeferredFeedback) != 0 {
		t.Fatalf("deferred feedback not cleared after successful turn: %+v", rec.DeferredFeedback)
	}
}

func TestWorkflowAutoMergeHumanCommentDoesNotArmSchedule(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	sup.projects["demo"].Workflow.PR.AutoMergeDelay = "5m"
	now := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	sup.now = func() time.Time { return now }
	var dueCalls []eventstream.MergeDue
	sup.mergeScheduleHook = func(_ context.Context, due eventstream.MergeDue, _ time.Time) (eventstream.ScheduleRef, error) {
		dueCalls = append(dueCalls, due)
		return testMergeScheduleRef(sup, uint64(len(dueCalls))), nil
	}
	pr := gitea.PullRequest{Title: "Human comment no arm", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/human-no-arm"
	pr.Head.SHA = "human-arm-head"
	pr.Base.Ref = "main"
	g.seedPR(65, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
	g.status["human-arm-head"] = "success"

	c := g.addComment(65, "alice", "先别合并，我再看一下")
	ev := workflowEvent(event.DomainPR, "comment", "created", "human-arm-comment", 65, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle bare comment: %v", err)
	}
	rec, _, _ := store.Resource("gitea/demo/pr/65")
	if len(dueCalls) != 0 || rec.MergePending != nil || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("human comment must not arm auto-merge: due=%d pending=%+v prompts=%d",
			len(dueCalls), rec.MergePending, len(o.prompts("ses_1")))
	}
	if rec.LastCommentID != c.ID {
		t.Fatalf("comment cursor after ignored comment = %d, want %d", rec.LastCommentID, c.ID)
	}

	// System status event still arms normally.
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "human-arm-status", 65, "gitea-actions")); err != nil {
		t.Fatalf("handle status: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/pr/65")
	if len(dueCalls) != 1 || rec.MergePending == nil {
		t.Fatalf("status event must arm auto-merge: due=%d pending=%+v", len(dueCalls), rec.MergePending)
	}
}

func TestWorkflowIssueBareDesignCommentsDeferredForAddressedTurn(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(66, gitea.Issue{Title: "Deferred design", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(66, "alice", "@agent 进入设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "design-deferred-start", 66, "alice")); err != nil {
		t.Fatalf("start design: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("design start prompts = %d, want 1", len(o.prompts("ses_1")))
	}
	g.addComment(66, "alice", "请补充回滚方案")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "design-deferred-bare", 66, "alice")); err != nil {
		t.Fatalf("bare review comment: %v", err)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("bare issue comment must not trigger model: %d", len(o.prompts("ses_1")))
	}
	rec, _, _ := store.Resource("gitea/demo/issue/66")
	if len(rec.DeferredFeedback) != 1 || !strings.Contains(rec.DeferredFeedback[0].Body, "请补充回滚方案") {
		t.Fatalf("deferred issue feedback = %+v", rec.DeferredFeedback)
	}
	g.addComment(66, "alice", "@agent 请按上面的意见补充")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "design-deferred-addressed", 66, "alice")); err != nil {
		t.Fatalf("addressed review comment: %v", err)
	}
	prompts := o.prompts("ses_1")
	if len(prompts) != 2 || !strings.Contains(prompts[1], "请补充回滚方案") {
		t.Fatalf("addressed design prompt missing deferred context: prompts=%d\n%v", len(prompts), prompts)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/66")
	if len(rec.DeferredFeedback) != 0 {
		t.Fatalf("deferred issue feedback not cleared: %+v", rec.DeferredFeedback)
	}
}

func TestWorkflowMergeCommandSkipRepliesWithReason(t *testing.T) {
	processedReason := func(t *testing.T, store state.Store, delivery string) string {
		t.Helper()
		lookup, ok := store.(interface {
			GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
		})
		if !ok {
			t.Fatal("store lacks GetProcessedDelivery")
		}
		rec, found, err := lookup.GetProcessedDelivery("demo:" + delivery)
		if err != nil || !found {
			t.Fatalf("processed marker missing delivery=%s found=%v err=%v", delivery, found, err)
		}
		return rec.Reason
	}
	lastComment := func(t *testing.T, g *workflowFakeGitea, number int) gitea.Comment {
		t.Helper()
		comments := g.commentsFor(number)
		if len(comments) == 0 {
			t.Fatalf("no comments for #%d", number)
		}
		return comments[len(comments)-1]
	}

	t.Run("no designated reviewers", func(t *testing.T) {
		g, o, sup, store := newWorkflowFixture(t)
		sup.projects["demo"].Workflow.PR.DefaultReviewers = nil
		pr := gitea.PullRequest{Title: "PR no reviewers", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
		pr.Head.Ref = "feat/no-reviewers"
		pr.Head.SHA = "sha-no-reviewers"
		pr.Base.Ref = "main"
		pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
		g.seedPR(25, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
		g.status["sha-no-reviewers"] = "success"
		g.addComment(25, "alice", "@agent 可合并")

		delivery := "skip-no-reviewers"
		if err := sup.handle(context.Background(), workflowEvent(event.DomainPR, "comment", "created", delivery, 25, "alice")); err != nil {
			t.Fatalf("handle: %v", err)
		}
		if len(g.merges) != 0 || len(o.prompts("ses_1")) != 0 {
			t.Fatalf("must not merge or call model: merges=%d prompts=%d", len(g.merges), len(o.prompts("ses_1")))
		}
		reply := lastComment(t, g, 25)
		if reply.User.Login != "botuser" || !strings.Contains(reply.Body, "暂未合并 PR") ||
			!strings.Contains(reply.Body, "未指定评审人") || !strings.Contains(reply.Body, "delivery="+delivery+" ") {
			t.Fatalf("skip reply = %+v", reply)
		}
		if got := processedReason(t, store, delivery); got != "" {
			t.Fatalf("processed reason = %q, want empty after notice reply", got)
		}
		firstReplyID := reply.ID

		// A later merge command after config/CI changes updates the same single
		// notice comment in place instead of posting another one.
		sup.projects["demo"].Workflow.PR.DefaultReviewers = []string{"alice"}
		g.status["sha-no-reviewers"] = "failure"
		g.addComment(25, "alice", "@agent 可合并")
		delivery2 := "skip-checks-after-update"
		if err := sup.handle(context.Background(), workflowEvent(event.DomainPR, "comment", "created", delivery2, 25, "alice")); err != nil {
			t.Fatalf("handle second: %v", err)
		}
		replies := 0
		for _, c := range g.commentsFor(25) {
			if c.User.Login == "botuser" && strings.Contains(c.Body, "forgeagent:merge-block pr=25") {
				replies++
				if c.ID != firstReplyID || !strings.Contains(c.Body, "检查未通过") || !strings.Contains(c.Body, "failure") {
					t.Fatalf("updated merge-block reply = %+v", c)
				}
			}
		}
		if replies != 1 {
			t.Fatalf("merge-block replies = %d, want 1", replies)
		}
		if len(g.commentEdits) == 0 {
			t.Fatal("expected merge-block comment edit")
		}
		if got := processedReason(t, store, delivery2); got != "" {
			t.Fatalf("second processed reason = %q, want empty after notice reply", got)
		}

		// Once checks pass and the merge succeeds, the stale notice is removed.
		g.status["sha-no-reviewers"] = "success"
		g.addComment(25, "alice", "@agent 可合并")
		if err := sup.handle(context.Background(), workflowEvent(event.DomainPR, "comment", "created", "merge-after-skip", 25, "alice")); err != nil {
			t.Fatalf("handle merge: %v", err)
		}
		if len(g.merges) != 1 {
			t.Fatalf("merges = %d, want 1", len(g.merges))
		}
		for _, c := range g.commentsFor(25) {
			if strings.Contains(c.Body, "forgeagent:merge-block pr=25") {
				t.Fatalf("merge-block reply not deleted after merge: %+v", c)
			}
		}
		if len(g.deletedComments) != 1 || g.deletedComments[0] != firstReplyID {
			t.Fatalf("deleted comments = %v, want [%d]", g.deletedComments, firstReplyID)
		}
	})

	t.Run("auto-merge disabled keeps detail in processed reason", func(t *testing.T) {
		g, o, sup, store := newWorkflowFixture(t)
		sup.projects["demo"].Workflow.PR.AutoMerge = false
		pr := gitea.PullRequest{Title: "PR auto-merge off", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
		pr.Head.Ref = "feat/auto-off"
		pr.Head.SHA = "sha-auto-off"
		pr.Base.Ref = "main"
		g.seedPR(27, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}})
		g.status["sha-auto-off"] = "success"
		delivery := "skip-auto-off"
		if err := sup.handle(context.Background(), workflowEvent(event.DomainPR, "state", "opened", delivery, 27, "alice")); err != nil {
			t.Fatalf("handle: %v", err)
		}
		if len(g.merges) != 0 || len(o.prompts("ses_1")) != 0 || len(g.commentsFor(27)) != 0 {
			t.Fatalf("must stay silent: merges=%d prompts=%d comments=%d", len(g.merges), len(o.prompts("ses_1")), len(g.commentsFor(27)))
		}
		if got := processedReason(t, store, delivery); got != "workflow_handled: auto-merge disabled" {
			t.Fatalf("processed reason = %q", got)
		}
	})

	t.Run("checks not successful", func(t *testing.T) {
		g, o, sup, store := newWorkflowFixture(t)
		pr := gitea.PullRequest{Title: "PR failing checks", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
		pr.Head.Ref = "feat/checks-fail"
		pr.Head.SHA = "sha-checks-fail"
		pr.Base.Ref = "main"
		pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
		g.seedPR(26, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
		g.status["sha-checks-fail"] = "failure"
		g.addComment(26, "alice", "@agent 可合并")

		delivery := "skip-checks-fail"
		if err := sup.handle(context.Background(), workflowEvent(event.DomainPR, "comment", "created", delivery, 26, "alice")); err != nil {
			t.Fatalf("handle: %v", err)
		}
		if len(g.merges) != 0 || len(o.prompts("ses_1")) != 0 {
			t.Fatalf("must not merge or call model: merges=%d prompts=%d", len(g.merges), len(o.prompts("ses_1")))
		}
		reply := lastComment(t, g, 26)
		if reply.User.Login != "botuser" || !strings.Contains(reply.Body, "暂未合并 PR") ||
			!strings.Contains(reply.Body, "检查未通过") || !strings.Contains(reply.Body, "failure") {
			t.Fatalf("skip reply = %+v", reply)
		}
		if got := processedReason(t, store, delivery); got != "" {
			t.Fatalf("processed reason = %q, want empty after notice reply", got)
		}
	})
}

func TestWorkflowSemanticIssueAgentReplyOnlyModifyAndExactCommand(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	sup.projects["demo"].Workflow.SemanticIntentEnabled = true
	ctx := context.Background()
	g.seedIssue(40, gitea.Issue{Title: "Semantic design", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(40, "alice", "@agent 进入设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "sem-design-1", 40, "alice")); err != nil {
		t.Fatalf("design start: %v", err)
	}
	comments := g.commentsFor(40)
	if len(comments) != 2 || !hasLabel(g.issue(40).Labels, "status/needs-design-review") {
		t.Fatalf("after design start comments=%d labels=%v", len(comments), g.issue(40).Labels)
	}
	designBody := comments[1].Body

	// Non-exact semantic confirmation -> agent returns reply_only: no approval,
	// no design comment rewrite, no new design round.
	c := g.addComment(40, "alice", "@agent 开始开发吧")
	ev := workflowEvent(event.DomainIssue, "comment", "created", "sem-reply-1", 40, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("FORGEAGENT_ACTION=reply_only\n\n这条评论未精确匹配确认命令，请回复：`@agent 确定，进入开发`。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("semantic reply: %v", err)
	}
	comments = g.commentsFor(40)
	if len(comments) != 4 || comments[1].Body != designBody {
		t.Fatalf("reply_only must not rewrite design comment: count=%d design=%q", len(comments), comments[1].Body)
	}
	if last := comments[len(comments)-1]; last.User.Login != "botuser" || !strings.Contains(last.Body, "未精确匹配确认命令") {
		t.Fatalf("reply_only comment = %+v", last)
	}
	if hasLabel(g.issue(40).Labels, "status/design-approved") {
		t.Fatalf("reply_only must not approve design: labels=%v", g.issue(40).Labels)
	}
	rec, _, _ := store.Resource("gitea/demo/issue/40")
	if rec.DesignRound != 1 {
		t.Fatalf("reply_only changed design round: %+v", rec)
	}
	prompt2 := o.prompts("ses_1")[1]
	for _, want := range []string{
		"FORGEAGENT_ACTION=modify_design",
		"FORGEAGENT_ACTION=reply_only",
		"确定，进入开发",
		"read-only Gitea MCP",
		"Design content and implementation contract (mandatory)",
		"## 本版修订摘要（r2）",
		"上一版设计：r1（评论 #" + strconv.FormatInt(comments[1].ID, 10) + "）",
	} {
		if !strings.Contains(prompt2, want) {
			t.Fatalf("semantic prompt missing %q:\n%s", want, prompt2)
		}
	}

	// Concrete design modification -> agent returns modify_design: create a new
	// design round comment, still unapproved.
	c = g.addComment(40, "alice", "@agent 请补充回滚方案")
	ev = workflowEvent(event.DomainIssue, "comment", "created", "sem-modify-1", 40, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("FORGEAGENT_ACTION=modify_design\n\n# 设计说明（修订）\n\n补充回滚方案。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("semantic modify: %v", err)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/40")
	if rec.DesignRound != 2 || rec.DesignCommentID == 0 {
		t.Fatalf("modify_design state = %+v", rec)
	}
	if hasLabel(g.issue(40).Labels, "status/design-approved") || !hasLabel(g.issue(40).Labels, "status/needs-design-review") {
		t.Fatalf("modify_design labels = %v", g.issue(40).Labels)
	}
	last := g.commentsFor(40)[len(g.commentsFor(40))-1]
	if !strings.Contains(last.Body, "设计说明（修订）") || !strings.Contains(last.Body, "forgeagent:v1 delivery=sem-modify-1") {
		t.Fatalf("modify design comment = %+v", last)
	}

	// Exact confirmation still deterministically approves without a model call.
	beforePrompts := len(o.prompts("ses_1"))
	c = g.addComment(40, "alice", "@agent 确定，进入开发")
	ev = workflowEvent(event.DomainIssue, "comment", "created", "sem-exact-approve", 40, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("exact confirm: %v", err)
	}
	if len(o.prompts("ses_1")) != beforePrompts {
		t.Fatalf("exact confirmation must not call model: %d -> %d", beforePrompts, len(o.prompts("ses_1")))
	}
	if !hasLabel(g.issue(40).Labels, "status/design-approved") {
		t.Fatalf("exact confirmation not approved: %v", g.issue(40).Labels)
	}
}

func TestWorkflowSemanticIssueAgentCorrectsMalformedOutput(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	sup.projects["demo"].Workflow.SemanticIntentEnabled = true
	ctx := context.Background()
	g.seedIssue(41, gitea.Issue{Title: "Protocol correction", Body: "Design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(41, "alice", "@agent 进入设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "corr-1", 41, "alice")); err != nil {
		t.Fatalf("design start: %v", err)
	}
	c := g.addComment(41, "alice", "@agent 开始做吧")
	ev := workflowEvent(event.DomainIssue, "comment", "created", "corr-2", 41, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("plain text without action header", "FORGEAGENT_ACTION=reply_only\n\n请使用精确确认命令。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("semantic correction: %v", err)
	}
	prompts := o.prompts("ses_1")
	if len(prompts) != 3 || !strings.Contains(prompts[2], "FORGEAGENT_ACTION=modify_design") {
		t.Fatalf("expected correction prompt after malformed output, prompts=%d", len(prompts))
	}
	comments := g.commentsFor(41)
	if len(comments) != 4 || !strings.Contains(comments[len(comments)-1].Body, "请使用精确确认命令") {
		t.Fatalf("corrected reply comments = %#v", comments)
	}
	if hasLabel(g.issue(41).Labels, "status/design-approved") {
		t.Fatalf("malformed/corrected flow must not approve: %v", g.issue(41).Labels)
	}
}

func TestWorkflowIgnoredMentionRepliesWithReasonAndSuggestion(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()

	t.Run("closed issue", func(t *testing.T) {
		g.seedIssue(31, gitea.Issue{Title: "Closed issue", State: "closed", User: gitea.User{Login: "alice"}})
		c := g.addComment(31, "alice", "@agent 请继续处理")
		ev := workflowEvent(event.DomainIssue, "comment", "created", "ignored-closed", 31, "alice")
		ev.TriggerCommentID = c.ID
		if err := sup.handle(ctx, ev); err != nil {
			t.Fatalf("handle closed: %v", err)
		}
		comments := g.commentsFor(31)
		if len(comments) != 2 {
			t.Fatalf("closed issue comments = %d, want 2 (human + bot reply)", len(comments))
		}
		reply := comments[len(comments)-1]
		if reply.User.Login != "botuser" || !strings.Contains(reply.Body, "Issue 已关闭") ||
			!strings.Contains(reply.Body, "建议：") || !strings.Contains(reply.Body, "delivery=ignored-closed ") {
			t.Fatalf("closed issue ignored reply = %+v", reply)
		}
		if len(o.prompts("ses_1")) != 0 {
			t.Fatalf("ignored mention must not call model: %v", o.prompts("ses_1"))
		}
	})

	t.Run("non participant", func(t *testing.T) {
		g.seedIssue(32, gitea.Issue{Title: "Open issue", State: "open", User: gitea.User{Login: "alice"}})
		c := g.addComment(32, "bob", "@agent 请处理")
		ev := workflowEvent(event.DomainIssue, "comment", "created", "ignored-nonparticipant", 32, "bob")
		ev.TriggerCommentID = c.ID
		if err := sup.handle(ctx, ev); err != nil {
			t.Fatalf("handle nonparticipant: %v", err)
		}
		comments := g.commentsFor(32)
		if len(comments) != 2 {
			t.Fatalf("nonparticipant comments = %d, want 2", len(comments))
		}
		reply := comments[len(comments)-1]
		if reply.User.Login != "botuser" || !strings.Contains(reply.Body, "不是项目") ||
			!strings.Contains(reply.Body, "建议：") {
			t.Fatalf("nonparticipant ignored reply = %+v", reply)
		}
		lookup, ok := store.(interface {
			GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
		})
		if !ok {
			t.Fatal("store lacks GetProcessedDelivery")
		}
		rec, found, err := lookup.GetProcessedDelivery("demo:ignored-nonparticipant")
		if err != nil || !found || rec.Reason != "workflow_handled: actor is not a project participant" {
			t.Fatalf("processed reason = %+v found=%v err=%v", rec, found, err)
		}
	})

	t.Run("no mention stays silent", func(t *testing.T) {
		g.seedIssue(33, gitea.Issue{Title: "Closed no mention", State: "closed", User: gitea.User{Login: "alice"}})
		c := g.addComment(33, "alice", "请处理（没有提及机器人）")
		ev := workflowEvent(event.DomainIssue, "comment", "created", "ignored-no-mention", 33, "alice")
		ev.TriggerCommentID = c.ID
		if err := sup.handle(ctx, ev); err != nil {
			t.Fatalf("handle no mention: %v", err)
		}
		if got := len(g.commentsFor(33)); got != 1 {
			t.Fatalf("no-mention comments = %d, want 1 (no bot reply)", got)
		}
	})
}

func TestWorkflowSemanticPRAgentMergeHintAndExactCommand(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	sup.projects["demo"].Workflow.SemanticIntentEnabled = true
	ctx := context.Background()
	pr := gitea.PullRequest{
		Title: "PR semantic", State: "open", Mergeable: true,
		User: gitea.User{Login: "alice"}, CreatedAt: time.Now().UTC().Add(-time.Minute),
	}
	pr.Head.Ref = "feat/semantic-pr"
	pr.Head.SHA = "sem-pr-head"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(50, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["sem-pr-head"] = "success"

	c := g.addComment(50, "alice", "@agent 可以合了")
	ev := workflowEvent(event.DomainPR, "comment", "created", "pr-sem-hint", 50, "alice")
	ev.TriggerCommentID = c.ID
	o.queueReplies("这条评论没有匹配到精确的合并命令，因此未执行合并，也没有修改代码。请回复 @agent 可合并。")
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("semantic PR hint: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("semantic merge hint must not merge: %d", len(g.merges))
	}
	prompts := o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("semantic PR prompts = %d, want 1", len(prompts))
	}
	for _, want := range []string{
		"PR review intent handling (mandatory)", "可合并", "read-only Gitea MCP", "Do NOT modify any code",
		"PR review response traceability (mandatory)", "## 本轮评审处理摘要",
	} {
		if !strings.Contains(prompts[0], want) {
			t.Fatalf("PR semantic prompt missing %q:\n%s", want, prompts[0])
		}
	}
	comments := g.commentsFor(50)
	if last := comments[len(comments)-1]; last.User.Login != "botuser" || !strings.Contains(last.Body, "没有匹配到精确的合并命令") {
		t.Fatalf("semantic PR reply = %+v", last)
	}

	// Exact merge command still merges deterministically without a model call.
	c = g.addComment(50, "alice", "@agent 可合并")
	ev = workflowEvent(event.DomainPR, "comment", "created", "pr-exact-merge", 50, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("exact merge command: %v", err)
	}
	if len(g.merges) != 1 || g.mergedBody["head_commit_id"] != "sem-pr-head" {
		t.Fatalf("exact merge failed: merges=%d body=%#v", len(g.merges), g.mergedBody)
	}
	if len(o.prompts("ses_1")) != 1 {
		t.Fatalf("exact merge command must not invoke model: prompts=%d", len(o.prompts("ses_1")))
	}
}

func TestWorkflowPRMergeCommandRequiresPureCommand(t *testing.T) {
	for _, tc := range []struct {
		name    string
		comment string
	}{
		{"negative substring", "@agent 不可以合并"},
		{"command with extra request", "@agent 可以合并，但先解决冲突"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, o, sup, _ := newWorkflowFixture(t)
			sup.projects["demo"].Workflow.PR.MergeCommands = []string{"可合并", "可以合并"}
			ctx := context.Background()
			pr := gitea.PullRequest{
				Title: "PR pure command", State: "open", Mergeable: true,
				User: gitea.User{Login: "alice"}, CreatedAt: time.Now().UTC().Add(-time.Minute),
			}
			pr.Head.Ref = "feat/pure-command"
			pr.Head.SHA = "pure-command-head"
			pr.Base.Ref = "main"
			pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
			pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
			g.seedPR(51, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
			g.status["pure-command-head"] = "success"
			c := g.addComment(51, "alice", tc.comment)
			ev := workflowEvent(event.DomainPR, "comment", "created", "pure-cmd-"+strings.ReplaceAll(tc.name, " ", "-"), 51, "alice")
			ev.TriggerCommentID = c.ID
			o.queueReplies("这不是精确合并命令，未执行合并。")
			if err := sup.handle(ctx, ev); err != nil {
				t.Fatalf("comment handle: %v", err)
			}
			// A later status event re-evaluates reviewers; the non-pure comment
			// must not count as merge approval.
			if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "pure-cmd-status-"+strings.ReplaceAll(tc.name, " ", "-"), 51, "gitea-actions")); err != nil {
				t.Fatalf("status handle: %v", err)
			}
			if len(g.merges) != 0 {
				t.Fatalf("non-pure merge comment must not approve/merge: merges=%d", len(g.merges))
			}
		})
	}
}

func TestWorkflowStatusEventAutoMergesAfterCIFix(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{
		Title: "PR ci status", State: "open", Mergeable: true,
		User: gitea.User{Login: "alice"}, CreatedAt: time.Now().UTC().Add(-time.Minute),
	}
	pr.Head.Ref = "feat/ci-status"
	pr.Head.SHA = "ci-head-sha"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(28, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["ci-head-sha"] = "failure"
	g.addComment(28, "alice", "@agent 可合并")

	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "comment", "created", "ci-comment", 28, "alice")); err != nil {
		t.Fatalf("handle comment: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("must not merge while checks fail: merges=%d", len(g.merges))
	}

	// A system-driven status failure event from a non-participant CI sender is
	// re-evaluated deterministically and must still not merge.
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "failure", "ci-fail", 28, "gitea-actions")); err != nil {
		t.Fatalf("handle status failure: %v", err)
	}
	if len(g.merges) != 0 {
		t.Fatalf("merges after failure status = %d, want 0", len(g.merges))
	}

	// When CI turns green, the status success event triggers the guarded merge
	// without another human command and without invoking the model.
	g.status["ci-head-sha"] = "success"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", "ci-success", 28, "gitea-actions")); err != nil {
		t.Fatalf("handle status success: %v", err)
	}
	if len(g.merges) != 1 || g.mergedBody["head_commit_id"] != "ci-head-sha" {
		t.Fatalf("merges=%d body=%#v, want guarded merge on current head", len(g.merges), g.mergedBody)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("status events must not call model: %v", o.prompts("ses_1"))
	}
	for _, c := range g.commentsFor(28) {
		if strings.Contains(c.Body, "forgeagent:merge-block pr=28") {
			t.Fatalf("merge-block notice not cleaned up after merge: %+v", c)
		}
	}
}

func TestWorkflowStatusEventWaitsForPendingFeedback(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "PR pending feedback", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/pending"
	pr.Head.SHA = "pending-sha"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(29, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["pending-sha"] = "success"
	g.addReview(29, gitea.Review{State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "pending-sha"})
	g.addComment(29, "alice", "@agent 请先修改这个边界")

	delivery := "status-pending-feedback"
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "status", "success", delivery, 29, "gitea-actions")); err != nil {
		t.Fatalf("handle status: %v", err)
	}
	if len(g.merges) != 0 || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("status event must wait for feedback: merges=%d prompts=%d", len(g.merges), len(o.prompts("ses_1")))
	}
	rec, ok, _ := store.Resource("gitea/demo/pr/29")
	if !ok || rec.LastCommentID != 0 || rec.LastReviewID != 0 {
		t.Fatalf("status event must not consume feedback cursors: %+v ok=%v", rec, ok)
	}
	lookup, ok := store.(interface {
		GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
	})
	if !ok {
		t.Fatal("store lacks GetProcessedDelivery")
	}
	proc, found, err := lookup.GetProcessedDelivery("demo:" + delivery)
	if err != nil || !found || proc.Reason != "workflow_handled: new participant feedback pending" {
		t.Fatalf("processed = %+v found=%v err=%v", proc, found, err)
	}
}

func TestWorkflowHumanReviewMergeCommandComment(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "PR cmd", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}, CreatedAt: time.Now().UTC().Add(-time.Minute)}
	pr.Head.Ref = "feat/cmd"
	pr.Head.SHA = "cmdsha"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(23, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["cmdsha"] = "success"
	g.addComment(23, "alice", "可合并")

	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "comment", "created", "c1", 23, "alice")); err != nil {
		t.Fatalf("handle c1: %v", err)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("merge command must not invoke model: %d prompts", len(o.prompts("ses_1")))
	}
	if len(g.merges) != 1 || g.mergedBody["head_commit_id"] != "cmdsha" {
		t.Fatalf("expected merge after command: merges=%d body=%#v", len(g.merges), g.mergedBody)
	}
}

func TestWorkflowMergedPRMergeCommandDoesNotPostIgnoredReply(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "PR merged race", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}, CreatedAt: time.Now().UTC().Add(-time.Minute)}
	pr.Head.Ref = "feat/merged-race"
	pr.Head.SHA = "merged-race-sha"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(24, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["merged-race-sha"] = "success"
	cmd := g.addComment(24, "alice", "@agent 可合并")

	// A concurrent review_request event processes first and merges the PR
	// using the already-present pure merge command comment.
	reviewEv := workflowEvent(event.DomainPR, "review_request", "review_requested", "merged-race-review", 24, "alice")
	if err := sup.handle(ctx, reviewEv); err != nil {
		t.Fatalf("review_request merge: %v", err)
	}
	if len(g.merges) != 1 {
		t.Fatalf("expected review_request event to merge PR, merges=%d", len(g.merges))
	}

	// The comment.created event for the same merge command is delivered after
	// the merge. It must be treated as already satisfied, with no ignored reply.
	commentEv := workflowEvent(event.DomainPR, "comment", "created", "merged-race-comment", 24, "alice")
	commentEv.TriggerCommentID = cmd.ID
	if err := sup.handle(ctx, commentEv); err != nil {
		t.Fatalf("comment after merge: %v", err)
	}
	if comments := g.commentsFor(24); len(comments) != 1 {
		t.Fatalf("merged merge-command comment must not produce ignored reply: %+v", comments)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("merge command must not invoke model: %v", o.prompts("ses_1"))
	}
	if lookup, ok := store.(interface {
		GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
	}); ok {
		proc, found, err := lookup.GetProcessedDelivery("demo:merged-race-comment")
		if err != nil || !found || proc.Reason != "workflow_handled: merge command already satisfied (PR merged)" {
			t.Fatalf("processed comment delivery = %+v found=%v err=%v", proc, found, err)
		}
	}

	// A normal @bot follow-up on the already merged PR should still receive
	// the deterministic ignored/skip explanation.
	late := g.addComment(24, "alice", "@agent 再改一下")
	lateEv := workflowEvent(event.DomainPR, "comment", "created", "merged-race-late", 24, "alice")
	lateEv.TriggerCommentID = late.ID
	if err := sup.handle(ctx, lateEv); err != nil {
		t.Fatalf("late mention after merge: %v", err)
	}
	comments := g.commentsFor(24)
	if len(comments) != 3 {
		t.Fatalf("late ordinary mention should still get ignored reply, comments=%+v", comments)
	}
	last := comments[len(comments)-1]
	if last.User.Login != "botuser" || !strings.Contains(last.Body, "目标 PR 已合并或关闭") {
		t.Fatalf("late mention ignored reply = %+v", last)
	}
}

func TestWorkflowPostMergeCleanupDecision(t *testing.T) {
	g, _, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	project := sup.projects["demo"]
	project.Workflow.PR.PostMergePrompt = "Update roadmap completion status and run task decisions."

	pr := gitea.PullRequest{Title: "PR cleanup", Body: "Closes #10", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/cleanup"
	pr.Head.SHA = "clsha"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(24, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.seedIssue(10, gitea.Issue{Title: "Linked", State: "open", User: gitea.User{Login: "alice"}, Labels: []gitea.Label{{ID: 5, Name: "status/in-progress"}}})
	g.status["clsha"] = "success"
	g.addReview(24, gitea.Review{State: "APPROVED", User: gitea.User{Login: "alice"}, CommitID: "clsha"})
	b := workflowEvent(event.DomainPR, "review", "submitted", "pm1", 24, "alice")
	gc := sup.gitea["demo"]
	res, err := sup.fetchResource(ctx, gc, b)
	if err != nil {
		t.Fatalf("fetchResource: %v", err)
	}
	rec := state.ResourceState{}
	dec, err := sup.evaluateWorkflow(ctx, gc, project, b, res, &rec)
	if err != nil {
		t.Fatalf("evaluateWorkflow merge: %v", err)
	}
	if !dec.Triggered || dec.Action != "pr_post_merge_cleanup" {
		t.Fatalf("expected post-merge cleanup decision, got %+v", dec)
	}
	if !rec.PostMergePending || rec.PostMergeDone {
		t.Fatalf("post merge state = %+v", rec)
	}
	joined := strings.Join(dec.Instructions, "\n")
	if !strings.Contains(joined, "Update roadmap completion status") || !strings.Contains(joined, "#10") {
		t.Fatalf("cleanup instructions = %s", joined)
	}
	// Retry after a failed cleanup turn: PR is merged and pending flag drives
	// the cleanup decision again without re-merging.
	g.mu.Lock()
	for _, r := range g.prs[24].RequestedReviewers {
		_ = r
	}
	g.prs[24].Merged = true
	g.prs[24].State = "closed"
	g.mu.Unlock()
	b2 := workflowEvent(event.DomainPR, "review", "submitted", "pm2", 24, "alice")
	res2, err := sup.fetchResource(ctx, gc, b2)
	if err != nil {
		t.Fatalf("fetchResource retry: %v", err)
	}
	dec2, err := sup.evaluateWorkflow(ctx, gc, project, b2, res2, &rec)
	if err != nil {
		t.Fatalf("evaluateWorkflow cleanup retry: %v", err)
	}
	if !dec2.Triggered || dec2.Action != "pr_post_merge_cleanup" {
		t.Fatalf("expected cleanup retry decision, got %+v", dec2)
	}
}

func TestWorkflowReplayDesignConfirmationUsesTriggerComment(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(10, gitea.Issue{Title: "Replay approval", Body: "Need design", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(10, "alice", "@agent 进入设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "d1", 10, "alice")); err != nil {
		t.Fatalf("handle d1: %v", err)
	}
	rec, _, _ := store.Resource("gitea/demo/issue/10")
	designID := rec.DesignCommentID
	confirm := g.addComment(10, "alice", "@agent 确定，进入研发")
	// Simulate an older worker/replay where the confirmation comment advanced
	// the comment cursor without running deterministic approval.
	rec.LastCommentID = confirm.ID
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := store.PutResource("gitea/demo/issue/10", rec); err != nil {
		t.Fatal(err)
	}
	promptsBefore := len(o.prompts("ses_1"))
	replay := workflowEvent(event.DomainIssue, "comment", "created", "replay-confirm", 10, "alice")
	replay.Replay = true
	replay.ReplayOf = "d2"
	replay.TriggerCommentID = confirm.ID
	if err := sup.handle(ctx, replay); err != nil {
		t.Fatalf("handle replay confirmation: %v", err)
	}
	if len(o.prompts("ses_1")) != promptsBefore {
		t.Fatalf("replay confirmation must not call model: prompts=%d want %d", len(o.prompts("ses_1")), promptsBefore)
	}
	issue := g.issue(10)
	if !hasLabel(issue.Labels, "status/design-approved") || hasLabel(issue.Labels, "status/needs-design-review") {
		t.Fatalf("labels after replay confirmation = %v", issue.Labels)
	}
	rec, _, _ = store.Resource("gitea/demo/issue/10")
	if rec.DesignPhase != "approved" || rec.ApprovedBy != "alice" || rec.ApprovedCommentID != confirm.ID ||
		rec.ApprovedRound != 1 || rec.ApprovedDesignCommentID != designID {
		t.Fatalf("approval state after replay = %+v", rec)
	}
}

func TestWorkflowImplementationAutoClaimAndPublish(t *testing.T) {
	workflowJSON := `, "workflow": {
		"enabled": true, "participants_only": true,
		"design": {"prompt": "Follow workflow"},
		"implementation": {"enabled": true, "claim_label": "status/in-progress", "prompt": "Implement the approved design."},
		"pr": {"review_label": "status/needs-human-review", "auto_merge": true, "auto_merge_delay": "0s", "merge_method": "squash", "cleanup": true}
	}`
	f, _, bare := newPublishFixture(t, true, workflowJSON)
	ctx := context.Background()
	f.o.setOnPrompt(func(_ string, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "impl.txt"), []byte("implemented\n"), 0o644)
		}
	})
	f.g.seedIssue(30, gitea.Issue{
		Title: "Implement feature", Body: "Approved design", State: "open",
		User: gitea.User{Login: "alice"}, Assignees: []gitea.User{{Login: "alice"}},
		Labels: []gitea.Label{{ID: 3, Name: "status/design-approved"}},
	})
	f.g.addComment(30, gitea.Comment{ID: 1, Body: "design r1", User: gitea.User{Login: "botuser"}})
	if err := f.store.PutResource("gitea/demo/issue/30", state.ResourceState{
		DesignRound: 1, ApprovedRound: 1, ApprovedDesignCommentID: 1, ApprovedBy: "alice",
		DesignCommentID: 1, DesignPhase: "approved", LastCommentID: 1,
	}); err != nil {
		t.Fatal(err)
	}
	event := workflowEvent(event.DomainIssue, "assign", "assigned", "impl-1", 30, "alice")
	if err := f.sup.handle(ctx, event); err != nil {
		t.Fatalf("handle implementation start: %v", err)
	}
	issue := f.g.issue(30)
	if !hasLabel(issue.Labels, "status/in-progress") || !hasLabel(issue.Labels, "status/design-approved") {
		t.Fatalf("labels after auto claim = %v", issue.Labels)
	}
	comments := f.g.commentsFor(30)
	claimFound := false
	replyFound := false
	for _, c := range comments {
		if strings.Contains(c.Body, "<!-- forgeagent:claim issue=30 worker_id=worker-1 -->") {
			claimFound = strings.Contains(c.Body, "## AI 自动认领") && strings.Contains(c.Body, "@alice") &&
				strings.Contains(c.Body, "forgeagent/issue-30") && strings.Contains(c.Body, "预计交付")
		}
		if strings.Contains(c.Body, "<!-- forgeagent:v1 delivery=impl-1 ") {
			replyFound = strings.Contains(c.Body, "已推送分支 `forgeagent/issue-30`")
		}
	}
	if !claimFound || !replyFound {
		t.Fatalf("missing claim/reply comments: %+v", comments)
	}
	prs := f.g.openPullRequests()
	if len(prs) != 1 {
		t.Fatalf("open PRs = %d, want 1", len(prs))
	}
	pr := prs[0]
	if len(pr.Assignees) != 1 || pr.Assignees[0].Login != "alice" {
		t.Fatalf("PR assignee = %+v, want alice", pr.Assignees)
	}
	if !strings.Contains(pr.Body, "Closes #30") || !strings.Contains(pr.Body, "Approved design") {
		t.Fatalf("PR body = %s", pr.Body)
	}
	if commits := strings.TrimSpace(runTestGit(t, bare, "rev-list", "--count", "main..forgeagent/issue-30")); commits != "1" {
		t.Fatalf("pushed commits = %q, want 1", commits)
	}
	rec, _ := f.resource("gitea/demo/issue/30")
	if rec.ImplementationState != "pr_created" || rec.ImplementationOwner != "alice" ||
		rec.ImplementationWorkerID != "worker-1" || rec.ImplementationClaimID == 0 ||
		rec.ImplementationPRNumber == 0 || rec.ImplementationPRURL == "" {
		t.Fatalf("implementation state = %+v", rec)
	}
	// Duplicate event delivery must not create another claim comment or PR.
	if err := f.sup.handle(ctx, event); err != nil {
		t.Fatalf("duplicate handle: %v", err)
	}
	if len(f.g.commentsFor(30)) != len(comments) || len(f.g.openPullRequests()) != 1 {
		t.Fatalf("duplicate delivery changed comments/PRs: comments=%d prs=%d", len(f.g.commentsFor(30)), len(f.g.openPullRequests()))
	}
}

func TestWorkflowImplementationRequiresSingleAssignee(t *testing.T) {
	workflowJSON := `, "workflow": {
		"enabled": true, "participants_only": true,
		"design": {},
		"implementation": {"enabled": true}
	}`
	f, _, _ := newPublishFixture(t, true, workflowJSON)
	ctx := context.Background()
	f.g.seedIssue(31, gitea.Issue{
		Title: "Two owners", Body: "Ambiguous", State: "open",
		User: gitea.User{Login: "alice"}, Assignees: []gitea.User{{Login: "alice"}, {Login: "bob"}},
		Labels: []gitea.Label{{ID: 3, Name: "status/design-approved"}},
	})
	if err := f.sup.handle(ctx, workflowEvent(event.DomainIssue, "assign", "assigned", "impl-2", 31, "alice")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(f.o.prompts("ses_1")) != 0 {
		t.Fatalf("ambiguous assignees must not call model")
	}
	issue := f.g.issue(31)
	if hasLabel(issue.Labels, "status/in-progress") {
		t.Fatalf("ambiguous assignees must not claim in-progress: %v", issue.Labels)
	}
	if len(f.g.commentsFor(31)) != 0 {
		t.Fatalf("ambiguous assignees must not post claim/reply: %+v", f.g.commentsFor(31))
	}
}

func TestWorkflowPreassignedDesignApprovalAutoClaimsAndImplements(t *testing.T) {
	workflowJSON := `, "workflow": {
		"enabled": true, "participants_only": true,
		"design": {"prompt": "Follow workflow"},
		"implementation": {"enabled": true, "claim_label": "status/in-progress"},
		"pr": {"review_label": "status/needs-human-review", "auto_merge": true, "auto_merge_delay": "0s", "merge_method": "squash", "cleanup": true}
	}`
	f, _, bare := newPublishFixture(t, true, workflowJSON)
	ctx := context.Background()
	f.o.setOnPrompt(func(_ string, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "impl.txt"), []byte("implemented\n"), 0o644)
		}
	})
	f.g.seedIssue(32, gitea.Issue{
		Title: "Preassigned owner", Body: "Approved design", State: "open",
		User: gitea.User{Login: "alice"}, Assignees: []gitea.User{{Login: "alice"}},
		Labels: []gitea.Label{{ID: 2, Name: "status/needs-design-review"}},
	})
	f.g.addComment(32, gitea.Comment{ID: 1, Body: "## design r1", User: gitea.User{Login: "botuser"}})
	confirm := f.g.addHumanComment(32, "alice", "@agent 确定，进入研发")
	if err := f.store.PutResource("gitea/demo/issue/32", state.ResourceState{
		DesignRound: 1, DesignCommentID: 1, DesignPhase: "review", LastCommentID: 1, SessionID: "ses_1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "confirm-1", 32, "alice")); err != nil {
		t.Fatalf("handle confirmation with preassigned owner: %v", err)
	}
	issue := f.g.issue(32)
	if !hasLabel(issue.Labels, "status/design-approved") || hasLabel(issue.Labels, "status/needs-design-review") ||
		!hasLabel(issue.Labels, "status/in-progress") {
		t.Fatalf("labels after preassigned approval = %v", issue.Labels)
	}
	rec, _ := f.resource("gitea/demo/issue/32")
	if rec.ApprovedBy != "alice" || rec.ApprovedCommentID != confirm.ID || rec.ApprovedRound != 1 ||
		rec.ApprovedDesignCommentID != 1 || rec.DesignPhase != "approved" ||
		rec.ImplementationState != "pr_created" || rec.ImplementationOwner != "alice" {
		t.Fatalf("state after preassigned approval = %+v", rec)
	}
	if len(f.o.prompts("ses_1")) != 1 {
		t.Fatalf("only implementation turn should call model, prompts=%d", len(f.o.prompts("ses_1")))
	}
	comments := f.g.commentsFor(32)
	hasApproval, hasClaim := false, false
	for _, c := range comments {
		if strings.Contains(c.Body, "已同步 `status/design-approved`") {
			hasApproval = true
		}
		if strings.Contains(c.Body, "<!-- forgeagent:claim issue=32 worker_id=worker-1 -->") {
			hasClaim = true
		}
	}
	if !hasApproval || !hasClaim {
		t.Fatalf("missing approval/claim comments: %+v", comments)
	}
	if prs := f.g.openPullRequests(); len(prs) != 1 || len(prs[0].Assignees) != 1 || prs[0].Assignees[0].Login != "alice" {
		t.Fatalf("PR after preassigned approval = %+v", prs)
	}
	if commits := strings.TrimSpace(runTestGit(t, bare, "rev-list", "--count", "main..forgeagent/issue-32")); commits != "1" {
		t.Fatalf("pushed commits = %q, want 1", commits)
	}
}

func TestWorkflowImplementationResumesInterruptedClaim(t *testing.T) {
	workflowJSON := `, "workflow": {
		"enabled": true, "participants_only": true,
		"design": {"prompt": "Follow workflow"},
		"implementation": {"enabled": true, "claim_label": "status/in-progress"},
		"pr": {"review_label": "status/needs-human-review", "auto_merge": true, "auto_merge_delay": "0s", "merge_method": "squash", "cleanup": true}
	}`
	f, _, _ := newPublishFixture(t, true, workflowJSON)
	ctx := context.Background()
	f.o.setOnPrompt(func(_ string, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "resume.txt"), []byte("resumed\n"), 0o644)
		}
	})
	f.g.seedIssue(33, gitea.Issue{
		Title: "Resume interrupted implementation", Body: "Approved design", State: "open",
		User: gitea.User{Login: "alice"}, Assignees: []gitea.User{{Login: "alice"}},
		Labels: []gitea.Label{
			{ID: 3, Name: "status/design-approved"},
			{ID: 4, Name: "status/in-progress"},
		},
	})
	f.g.addComment(33, gitea.Comment{
		ID: 50, Body: "## AI 自动认领\n\n<!-- forgeagent:claim issue=33 worker_id=worker-1 -->",
		User: gitea.User{Login: "botuser"},
	})
	if err := f.store.PutResource("gitea/demo/issue/33", state.ResourceState{
		DesignRound: 1, ApprovedRound: 1, ApprovedDesignCommentID: 1, ApprovedBy: "alice",
		DesignCommentID: 1, DesignPhase: "approved", LastCommentID: 1,
		ImplementationState: "implementing", ImplementationOwner: "alice",
		ImplementationWorkerID: "worker-1", ImplementationDelivery: "old-delivery",
		ImplementationBranch: "forgeagent/issue-33", ImplementationClaimID: 50,
	}); err != nil {
		t.Fatal(err)
	}
	event := workflowEvent(event.DomainIssue, "assign", "assigned", "impl-resume", 33, "alice")
	if err := f.sup.handle(ctx, event); err != nil {
		t.Fatalf("resume handle: %v", err)
	}
	if len(f.g.openPullRequests()) != 1 {
		t.Fatalf("open PRs = %d, want 1 after resume", len(f.g.openPullRequests()))
	}
	claimCount := 0
	for _, c := range f.g.commentsFor(33) {
		if strings.Contains(c.Body, "<!-- forgeagent:claim issue=33 ") {
			claimCount++
		}
	}
	if claimCount != 1 {
		t.Fatalf("claim comment count = %d, want existing claim reused", claimCount)
	}
	rec, _ := f.resource("gitea/demo/issue/33")
	if rec.ImplementationState != "pr_created" || rec.ImplementationDelivery != "impl-resume" || rec.ImplementationPRNumber == 0 {
		t.Fatalf("state after resume = %+v", rec)
	}
}

func TestWorkflowDesignApprovalRequiresBotMention(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(40, gitea.Issue{
		Title: "Design me", Body: "Need design", State: "open", User: gitea.User{Login: "alice"},
		Assignees: []gitea.User{{Login: "alice"}},
		Labels:    []gitea.Label{{ID: 2, Name: "status/needs-design-review"}},
	})
	g.addComment(40, "botuser", "@agent design r1 <!-- forgeagent:v1 delivery=r1 msg=m worker_id=worker-1 -->")
	if err := store.PutResource("gitea/demo/issue/40", state.ResourceState{
		DesignRound: 1, DesignCommentID: 1, DesignPhase: "review", LastCommentID: 1, SessionID: "ses_1",
	}); err != nil {
		t.Fatal(err)
	}
	// Bare confirmation without addressing the bot must not approve or reply.
	g.addComment(40, "alice", "已确定，进入开发")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "bare-approve", 40, "alice")); err != nil {
		t.Fatalf("handle bare confirmation: %v", err)
	}
	if issue := g.issue(40); hasLabel(issue.Labels, "status/design-approved") || !hasLabel(issue.Labels, "status/needs-design-review") {
		t.Fatalf("bare confirmation changed labels: %v", issue.Labels)
	}
	if len(g.commentsFor(40)) != 2 || len(o.prompts("ses_1")) != 0 {
		t.Fatalf("bare confirmation should be ignored: comments=%d prompts=%d", len(g.commentsFor(40)), len(o.prompts("ses_1")))
	}
	// Explicit mention still triggers deterministic approval without a model turn.
	g.addComment(40, "alice", "@agent 已确定，进入开发")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "mention-approve", 40, "alice")); err != nil {
		t.Fatalf("handle mentioned confirmation: %v", err)
	}
	if issue := g.issue(40); !hasLabel(issue.Labels, "status/design-approved") || hasLabel(issue.Labels, "status/needs-design-review") {
		t.Fatalf("mentioned confirmation labels = %v", issue.Labels)
	}
	if len(o.prompts("ses_1")) != 0 {
		t.Fatalf("mentioned confirmation should not call model: prompts=%d", len(o.prompts("ses_1")))
	}
}

func TestMergeCommandWhitespaceNormalization(t *testing.T) {
	commands := []string{"  LGTM  ", "可以合并", "/merge"}
	for _, body := range []string{
		"  LGTM  ",
		"\t@opencode\n lgtm \u3000",
		"\u200b 可以合并 \ufeff",
		"@opencode   /MERGE  ",
	} {
		if !hasMergeCommand(body, commands) {
			t.Errorf("hasMergeCommand(%q) = false, want true", body)
		}
		trimmed := strings.TrimSpace(strings.ReplaceAll(body, "@opencode", ""))
		if trimmed == "" {
			continue
		}
	}
	if !mergeCommandOnly("  @opencode  LGTM  ", commands) {
		t.Fatal("mergeCommandOnly should ignore mention and surrounding whitespace")
	}
	if !mergeCommandOnly("\u3000可以合并。 ", commands) {
		t.Fatal("mergeCommandOnly should trim whitespace and punctuation")
	}
	if mergeCommandOnly("@opencode lgtm 但请先修改测试", commands) {
		t.Fatal("mergeCommandOnly must reject comments with review feedback")
	}
}

func TestWorkflowOnboardingEventCreatesIssuePR(t *testing.T) {
	workflowJSON := `, "workflow": {
		"enabled": true, "participants_only": true,
		"design": {},
		"implementation": {"enabled": true},
		"pr": {"review_label": "status/needs-human-review", "auto_merge": false}
	}`
	f, _, _ := newPublishFixture(t, true, workflowJSON)
	ctx := context.Background()
	f.o.setOnPrompt(func(_sessionID, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Existing rules\n\nTemplate merged\n"), 0o644)
			_ = os.MkdirAll(filepath.Join(dir, ".opencode", "skills", "forgeagent-workflow"), 0o755)
			_ = os.WriteFile(filepath.Join(dir, ".opencode", "skills", "forgeagent-workflow", "SKILL.md"), []byte("---\nname: forgeagent-workflow\n---\n"), 0o644)
		}
	})
	f.g.seedIssue(50, gitea.Issue{
		Title: "Onboarding", Body: "TEMPLATE BODY FOR ONBOARDING", State: "open",
		User: gitea.User{Login: "botuser"},
	})
	event := workflowEvent(event.DomainIssue, "onboarding", "start", "onboard-50", 50, "admin")
	if err := f.sup.handle(ctx, event); err != nil {
		t.Fatalf("handle onboarding: %v", err)
	}
	prs := f.g.openPullRequests()
	if len(prs) != 1 {
		t.Fatalf("open PRs = %d, want 1", len(prs))
	}
	if !strings.Contains(prs[0].Body, "Closes #50") {
		t.Fatalf("onboarding PR body missing Closes #50: %s", prs[0].Body)
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("onboarding prompts = %d, want 1", len(prompts))
	}
	if !strings.Contains(prompts[0], "ForgeAgent project onboarding integration") ||
		!strings.Contains(prompts[0], "TEMPLATE BODY FOR ONBOARDING") {
		t.Fatalf("onboarding prompt missing instructions/template:\n%s", prompts[0])
	}
}

func TestWorkflowProcessingPlaceholderEditedInPlace(t *testing.T) {
	t.Run("PR repair", func(t *testing.T) {
		g, o, sup, _ := newWorkflowFixture(t)
		ctx := context.Background()
		pr := gitea.PullRequest{
			Title: "PR placeholder", State: "open", Mergeable: true,
			User: gitea.User{Login: "alice"}, CreatedAt: time.Now().UTC().Add(-time.Minute),
		}
		pr.Head.Ref = "feat/placeholder"
		pr.Head.SHA = "placeholder-head"
		pr.Base.Ref = "main"
		pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
		pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
		g.seedPR(52, pr, gitea.Issue{State: "open", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
		g.status["placeholder-head"] = "success"
		c := g.addComment(52, "alice", "@agent 请解释这个改动")
		var during []gitea.Comment
		o.setOnPrompt(func(_, _ string) {
			during = g.commentsFor(52)
		})
		o.queueReplies("这是改动说明。")
		ev := workflowEvent(event.DomainPR, "comment", "created", "ph-pr-1", 52, "alice")
		ev.TriggerCommentID = c.ID
		if err := sup.handle(ctx, ev); err != nil {
			t.Fatalf("handle PR placeholder: %v", err)
		}
		placeholderID := int64(0)
		for _, cm := range during {
			if cm.User.Login == "botuser" && strings.Contains(cm.Body, "正在处理中") &&
				strings.Contains(cm.Body, "forgeagent:placeholder delivery=ph-pr-1") {
				placeholderID = cm.ID
				break
			}
		}
		if placeholderID == 0 {
			t.Fatalf("PR processing placeholder not present during model turn: %#v", during)
		}
		comments := g.commentsFor(52)
		if len(comments) != 2 {
			t.Fatalf("PR comments after reply = %d, want 2 (human + placeholder edited): %#v", len(comments), comments)
		}
		last := comments[len(comments)-1]
		if last.ID != placeholderID || last.User.Login != "botuser" ||
			!strings.Contains(last.Body, "这是改动说明") || strings.Contains(last.Body, "正在处理中") {
			t.Fatalf("PR placeholder not edited in place: %+v placeholderID=%d", last, placeholderID)
		}
	})

	t.Run("Issue generic reply", func(t *testing.T) {
		g, o, sup, _ := newWorkflowFixture(t)
		sup.projects["demo"].Workflow.Enabled = false
		ctx := context.Background()
		g.seedIssue(53, gitea.Issue{Title: "Placeholder issue", Body: "Explain bug", State: "open", User: gitea.User{Login: "alice"}})
		c := g.addComment(53, "alice", "@agent 请解释这个 Bug")
		var during []gitea.Comment
		o.setOnPrompt(func(_, _ string) {
			during = g.commentsFor(53)
		})
		o.queueReplies("这是问题解释。")
		ev := workflowEvent(event.DomainIssue, "comment", "created", "ph-issue-1", 53, "alice")
		ev.TriggerCommentID = c.ID
		if err := sup.handle(ctx, ev); err != nil {
			t.Fatalf("handle issue placeholder: %v", err)
		}
		placeholderID := int64(0)
		for _, cm := range during {
			if cm.User.Login == "botuser" && strings.Contains(cm.Body, "正在处理中") {
				placeholderID = cm.ID
				break
			}
		}
		if placeholderID == 0 {
			t.Fatalf("Issue processing placeholder not present during model turn: %#v", during)
		}
		comments := g.commentsFor(53)
		if len(comments) != 2 || comments[1].ID != placeholderID || !strings.Contains(comments[1].Body, "这是问题解释") {
			t.Fatalf("Issue placeholder not edited in place: %#v placeholderID=%d", comments, placeholderID)
		}
	})

	t.Run("Issue semantic design agent", func(t *testing.T) {
		g, o, sup, _ := newWorkflowFixture(t)
		sup.projects["demo"].Workflow.SemanticIntentEnabled = true
		ctx := context.Background()
		g.seedIssue(54, gitea.Issue{Title: "Semantic placeholder", Body: "Design", State: "open", User: gitea.User{Login: "alice"}})
		g.addComment(54, "alice", "@agent 进入设计")
		if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "ph-des-1", 54, "alice")); err != nil {
			t.Fatalf("design start: %v", err)
		}
		c := g.addComment(54, "alice", "@agent 请补充回滚方案")
		var during []gitea.Comment
		o.setOnPrompt(func(_, _ string) {
			during = g.commentsFor(54)
		})
		o.queueReplies("FORGEAGENT_ACTION=modify_design\n\n# 修订设计\n\n补充回滚。")
		ev := workflowEvent(event.DomainIssue, "comment", "created", "ph-des-2", 54, "alice")
		ev.TriggerCommentID = c.ID
		if err := sup.handle(ctx, ev); err != nil {
			t.Fatalf("semantic modify placeholder: %v", err)
		}
		phID := int64(0)
		for _, cm := range during {
			if cm.User.Login == "botuser" && strings.Contains(cm.Body, "正在处理中") &&
				strings.Contains(cm.Body, "forgeagent:placeholder delivery=ph-des-2") {
				phID = cm.ID
				break
			}
		}
		if phID == 0 {
			t.Fatalf("semantic design processing placeholder not present during model turn: %#v", during)
		}
		comments := g.commentsFor(54)
		last := comments[len(comments)-1]
		if last.ID != phID || !strings.Contains(last.Body, "修订设计") || strings.Contains(last.Body, "正在处理中") {
			t.Fatalf("semantic placeholder not edited into design comment: last=%+v phID=%d", last, phID)
		}
	})
}
