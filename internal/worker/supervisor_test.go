package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/scheduler"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- fake Gitea ----

type fakeGitea struct {
	mu                 sync.Mutex
	server             *httptest.Server
	repo               string
	token              string
	botLogin           string
	issues             map[int]*gitea.Issue
	prs                map[int]*gitea.PullRequest
	openPulls          []*gitea.PullRequest
	comments           map[int][]gitea.Comment
	diffs              map[int]string
	nextCommentID      int64
	nextPR             int
	failNextCreate     int
	createAttempts     int
	failNextEdit       int
	notFoundNextEdit   int
	commentEdits       []int64
	pullCreateAttempts int
	failNextPRCreate   int
	repoLabels         []gitea.Label
}

func newFakeGitea(t *testing.T, repo, token, botLogin string) *fakeGitea {
	t.Helper()
	f := &fakeGitea{
		repo: repo, token: token, botLogin: botLogin, nextPR: 100,
		issues: map[int]*gitea.Issue{}, prs: map[int]*gitea.PullRequest{},
		comments: map[int][]gitea.Comment{}, diffs: map[int]string{},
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

func (f *fakeGitea) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "token "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	prefix := "/api/v1/repos/" + f.repo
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
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		writeTestJSON(w, http.StatusOK, map[string]any{
			"id": 1, "full_name": f.repo, "default_branch": "main", "html_url": "https://git.example/" + f.repo,
		})

	case len(parts) == 1 && parts[0] == "pulls" && r.Method == http.MethodGet:
		list := make([]gitea.PullRequest, 0, len(f.openPulls))
		for _, p := range f.openPulls {
			list = append(list, *p)
		}
		writeTestJSON(w, http.StatusOK, list)

	case len(parts) == 1 && parts[0] == "pulls" && r.Method == http.MethodPost:
		f.pullCreateAttempts++
		if f.failNextPRCreate > 0 {
			f.failNextPRCreate--
			http.Error(w, "injected PR create failure", http.StatusInternalServerError)
			return
		}
		var in struct {
			Title     string   `json:"title"`
			Body      string   `json:"body"`
			Head      string   `json:"head"`
			Base      string   `json:"base"`
			Assignees []string `json:"assignees"`
			Reviewers []string `json:"reviewers"`
			Labels    []string `json:"labels"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		for _, p := range f.openPulls {
			if p.Head.Ref == in.Head && p.Base.Ref == in.Base {
				http.Error(w, "pull request already exists", http.StatusConflict)
				return
			}
		}
		f.nextPR++
		pr := &gitea.PullRequest{
			Number: f.nextPR, Title: in.Title, Body: in.Body, State: "open",
			HTMLURL: fmt.Sprintf("https://git.example/%s/pulls/%d", f.repo, f.nextPR),
		}
		pr.Head.Ref = in.Head
		pr.Base.Ref = in.Base
		for _, a := range in.Assignees {
			pr.Assignees = append(pr.Assignees, gitea.User{Login: a})
		}
		for _, rv := range in.Reviewers {
			pr.RequestedReviewers = append(pr.RequestedReviewers, gitea.User{Login: rv})
		}
		for _, l := range in.Labels {
			pr.Labels = append(pr.Labels, gitea.Label{Name: l})
		}
		f.openPulls = append(f.openPulls, pr)
		f.prs[pr.Number] = pr
		writeTestJSON(w, http.StatusCreated, pr)

	case len(parts) == 1 && parts[0] == "labels" && r.Method == http.MethodGet:
		writeTestJSON(w, http.StatusOK, f.repoLabels)

	case len(parts) == 2 && parts[0] == "issues" && r.Method == http.MethodGet:
		n, _ := strconv.Atoi(parts[1])
		issue, ok := f.issues[n]
		if !ok {
			http.Error(w, "issue not found", http.StatusNotFound)
			return
		}
		writeTestJSON(w, http.StatusOK, issue)

	case len(parts) == 2 && parts[0] == "issues" && r.Method == http.MethodPatch:
		n, _ := strconv.Atoi(parts[1])
		issue, ok := f.issues[n]
		if !ok {
			http.Error(w, "issue not found", http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stateStr, ok := body["state"].(string); ok {
			issue.State = stateStr
		}
		if raw, ok := body["assignees"].([]any); ok {
			issue.Assignees = nil
			for _, v := range raw {
				if login, ok := v.(string); ok {
					issue.Assignees = append(issue.Assignees, gitea.User{Login: login})
				}
			}
		}
		writeTestJSON(w, http.StatusOK, issue)

	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "labels" && r.Method == http.MethodPost:
		n, _ := strconv.Atoi(parts[1])
		issue := f.issues[n]
		if issue == nil {
			http.Error(w, "issue not found", http.StatusNotFound)
			return
		}
		var in struct {
			Labels []int64 `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		for _, id := range in.Labels {
			for _, l := range f.repoLabels {
				if l.ID == id && !hasLabel(issue.Labels, l.Name) {
					issue.Labels = append(issue.Labels, l)
				}
			}
		}
		writeTestJSON(w, http.StatusOK, issue.Labels)

	case len(parts) == 4 && parts[0] == "issues" && parts[2] == "labels" && r.Method == http.MethodDelete:
		n, _ := strconv.Atoi(parts[1])
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		issue := f.issues[n]
		if issue == nil {
			http.Error(w, "issue not found", http.StatusNotFound)
			return
		}
		var kept []gitea.Label
		for _, l := range issue.Labels {
			if l.ID != id {
				kept = append(kept, l)
			}
		}
		issue.Labels = kept
		w.WriteHeader(http.StatusNoContent)

	case len(parts) == 3 && parts[0] == "issues" && parts[1] == "comments" && r.Method == http.MethodPatch:
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		if f.failNextEdit > 0 {
			f.failNextEdit--
			http.Error(w, "injected edit failure", http.StatusInternalServerError)
			return
		}
		if f.notFoundNextEdit > 0 {
			f.notFoundNextEdit--
			http.Error(w, "comment not found", http.StatusNotFound)
			return
		}
		var in struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		for n, list := range f.comments {
			for i := range list {
				if list[i].ID == id {
					list[i].Body = in.Body
					f.comments[n] = list
					f.commentEdits = append(f.commentEdits, id)
					writeTestJSON(w, http.StatusOK, list[i])
					return
				}
			}
		}
		http.Error(w, "comment not found", http.StatusNotFound)

	case len(parts) == 3 && parts[0] == "issues" && parts[2] == "comments":
		n, _ := strconv.Atoi(parts[1])
		if _, ok := f.issues[n]; !ok {
			http.Error(w, "issue not found", http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if p := r.URL.Query().Get("page"); p != "" && p != "1" {
				writeTestJSON(w, http.StatusOK, []gitea.Comment{})
				return
			}
			list := append([]gitea.Comment{}, f.comments[n]...)
			if list == nil {
				list = []gitea.Comment{}
			}
			writeTestJSON(w, http.StatusOK, list)
		case http.MethodPost:
			f.createAttempts++
			if f.failNextCreate > 0 {
				f.failNextCreate--
				http.Error(w, "injected comment failure", http.StatusInternalServerError)
				return
			}
			var in struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			f.nextCommentID++
			c := gitea.Comment{ID: f.nextCommentID, Body: in.Body, User: gitea.User{Login: f.botLogin}, CreatedAt: time.Now().UTC()}
			f.comments[n] = append(f.comments[n], c)
			writeTestJSON(w, http.StatusCreated, c)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}

	case len(parts) == 2 && parts[0] == "pulls" && r.Method == http.MethodGet:
		raw := parts[1]
		if strings.HasSuffix(raw, ".diff") {
			n, _ := strconv.Atoi(strings.TrimSuffix(raw, ".diff"))
			if d, ok := f.diffs[n]; ok {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = w.Write([]byte(d))
				return
			}
			http.Error(w, "diff not found", http.StatusNotFound)
			return
		}
		n, _ := strconv.Atoi(raw)
		pr, ok := f.prs[n]
		if !ok {
			http.Error(w, "pull request not found", http.StatusNotFound)
			return
		}
		writeTestJSON(w, http.StatusOK, pr)

	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitea) seedIssue(number int, issue gitea.Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	issue.Number = number
	cp := issue
	f.issues[number] = &cp
}

func (f *fakeGitea) issue(number int) gitea.Issue {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.issues[number]; i != nil {
		return *i
	}
	return gitea.Issue{}
}

func (f *fakeGitea) seedPR(number int, pr gitea.PullRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr.Number = number
	cp := pr
	f.prs[number] = &cp
}

func (f *fakeGitea) seedDiff(number int, diff string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diffs[number] = diff
}

func (f *fakeGitea) addComment(number int, c gitea.Comment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments[number] = append(f.comments[number], c)
	if c.ID > f.nextCommentID {
		f.nextCommentID = c.ID
	}
}

// addHumanComment appends a comment with the next auto-increment ID, like the
// real Gitea server does.
func (f *fakeGitea) addHumanComment(number int, login, body string) gitea.Comment {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCommentID++
	c := gitea.Comment{ID: f.nextCommentID, Body: body, User: gitea.User{Login: login}, CreatedAt: time.Now().UTC()}
	f.comments[number] = append(f.comments[number], c)
	return c
}

func (f *fakeGitea) setLabels(number int, names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	issue := f.issues[number]
	if issue == nil {
		return
	}
	issue.Labels = nil
	for i, n := range names {
		issue.Labels = append(issue.Labels, gitea.Label{ID: int64(i + 1), Name: n})
	}
}

func (f *fakeGitea) failNextCreates(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNextCreate = n
}

func (f *fakeGitea) failNextEdits(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNextEdit = n
}

func (f *fakeGitea) notFoundNextEdits(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notFoundNextEdit = n
}

func (f *fakeGitea) deleteComment(number int, id int64) {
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

func (f *fakeGitea) editsFor(id int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, edited := range f.commentEdits {
		if edited == id {
			n++
		}
	}
	return n
}

func (f *fakeGitea) failNextPRCreates(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNextPRCreate = n
}

func (f *fakeGitea) openPullRequests() []gitea.PullRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]gitea.PullRequest, 0, len(f.openPulls))
	for _, p := range f.openPulls {
		out = append(out, *p)
	}
	return out
}

func (f *fakeGitea) pullAttempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pullCreateAttempts
}

func (f *fakeGitea) commentsFor(number int) []gitea.Comment {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]gitea.Comment{}, f.comments[number]...)
	// Return in ascending ID order like the real API client does.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1].ID > out[j].ID; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

// ---- fake OpenCode ----

type fakeOCSession struct {
	prompts      []string
	messageIDs   []string
	answers      []string
	workspaceDir string
}

type fakeOpenCode struct {
	mu          sync.Mutex
	server      *httptest.Server
	password    string
	sessions    map[string]*fakeOCSession
	nextSession int
	creations   []map[string]any
	nextReplies []string
	missing     map[string]bool
	onPrompt    func(sessionID, workspaceDir string)
}

func newFakeOpenCode(t *testing.T, password string) *fakeOpenCode {
	t.Helper()
	f := &fakeOpenCode{password: password, sessions: map[string]*fakeOCSession{}, missing: map[string]bool{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOpenCode) serve(w http.ResponseWriter, r *http.Request) {
	user, pass, ok := r.BasicAuth()
	if !ok || user != "opencode" || pass != f.password {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")

	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case len(parts) == 2 && parts[0] == "api" && parts[1] == "session" && r.Method == http.MethodPost:
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		f.nextSession++
		id := fmt.Sprintf("ses_%d", f.nextSession)
		sess := &fakeOCSession{}
		if loc, _ := in["location"].(map[string]any); loc != nil {
			sess.workspaceDir, _ = loc["directory"].(string)
		}
		f.sessions[id] = sess
		f.creations = append(f.creations, in)
		writeTestJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id}})

	case len(parts) == 4 && parts[0] == "api" && parts[1] == "session" && parts[3] == "prompt" && r.Method == http.MethodPost:
		id := parts[2]
		sess := f.sessions[id]
		if f.missing[id] || sess == nil {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		var in struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		sess.prompts = append(sess.prompts, in.Text)
		sess.messageIDs = append(sess.messageIDs, in.ID)
		if f.onPrompt != nil {
			f.onPrompt(id, sess.workspaceDir)
		}
		answer := fmt.Sprintf("assistant reply #%d", len(sess.prompts))
		if len(f.nextReplies) > 0 {
			answer = f.nextReplies[0]
			f.nextReplies = f.nextReplies[1:]
		}
		sess.answers = append(sess.answers, answer)
		writeTestJSON(w, http.StatusOK, map[string]any{"data": map[string]any{}})

	case len(parts) == 5 && parts[0] == "api" && parts[1] == "experimental" && parts[2] == "session" && parts[4] == "wait" && r.Method == http.MethodPost:
		id := parts[3]
		if f.missing[id] || f.sessions[id] == nil {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		writeTestJSON(w, http.StatusOK, map[string]any{"data": map[string]any{}})

	case len(parts) == 4 && parts[0] == "api" && parts[1] == "session" && parts[3] == "message" && r.Method == http.MethodGet:
		id := parts[2]
		sess := f.sessions[id]
		if f.missing[id] || sess == nil {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		data := make([]map[string]any, 0, len(sess.prompts))
		for i := len(sess.prompts) - 1; i >= 0; i-- {
			answer := sess.answers[i]
			data = append(data, map[string]any{
				"id":   fmt.Sprintf("m%d", i+1),
				"type": "assistant",
				"content": []map[string]string{
					{"type": "text", "text": answer},
				},
			})
		}
		writeTestJSON(w, http.StatusOK, map[string]any{"data": data})

	default:
		http.NotFound(w, r)
	}
}

func (f *fakeOpenCode) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

func (f *fakeOpenCode) creationRequests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.creations...)
}

func (f *fakeOpenCode) prompts(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.sessions[id]; s != nil {
		return append([]string(nil), s.prompts...)
	}
	return nil
}

func (f *fakeOpenCode) promptIDs(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.sessions[id]; s != nil {
		return append([]string(nil), s.messageIDs...)
	}
	return nil
}

func (f *fakeOpenCode) markMissing(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missing[id] = true
}

func (f *fakeOpenCode) queueReplies(replies ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextReplies = append(f.nextReplies, replies...)
}

func (f *fakeOpenCode) setOnPrompt(fn func(sessionID, workspaceDir string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onPrompt = fn
}

// ---- fixture ----

type fixture struct {
	t         *testing.T
	g         *fakeGitea
	o         *fakeOpenCode
	store     state.Store
	sup       *Supervisor
	statePath string
}

func (f *fixture) processed(id string) bool {
	f.t.Helper()
	ok, err := f.store.IsProcessed(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func (f *fixture) pending() []state.PendingEvent {
	f.t.Helper()
	list, err := f.store.PendingAll()
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func (f *fixture) pendingCount() int { return len(f.pending()) }

func (f *fixture) resource(key string) (state.ResourceState, bool) {
	f.t.Helper()
	rec, ok, err := f.store.Resource(key)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec, ok
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWithTokens(t, "gitea-token", "")
}

func newFixtureWithTokens(t *testing.T, operatorToken, botToken string) *fixture {
	t.Helper()
	expectedToken := operatorToken
	if botToken != "" {
		expectedToken = botToken
	}
	g := newFakeGitea(t, "o/r", expectedToken, "botuser")
	o := newFakeOpenCode(t, "oc-password")
	statePath := filepath.Join(t.TempDir(), "state", "worker-state.json")
	raw := fmt.Sprintf(`{
		"worker_id": "worker-1",
		"nats_url": "nats://127.0.0.1:4222",
		"state_file": %q,
		"opencode": {"url": %q, "password": "oc-password", "agent": "general", "wait_timeout": "5s"},
		"retry": {"max_attempts": 2, "backoff": "1ms"},
		"guardrails": {"disable": true},
		"projects": [{
			"id": "demo", "name": "Demo", "gitea_url": %q, "repo": "o/r",
			"token": %q, "bot_token": %q, "bot_username": "botuser", "agent": "",
			"triggers": {
				"mention_names": ["@agent"], "slash_commands": ["/agent"],
				"labels": ["ai-assist"], "label_prompts": {"ai-assist": "Assist with this issue."},
				"on_assign": true, "on_review_request": true
			}
		}]
	}`, statePath, o.server.URL, g.server.URL, operatorToken, botToken)
	cfg, err := ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if cfg.StateFile != statePath {
		t.Fatalf("state file = %q, want %q", cfg.StateFile, statePath)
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
	return &fixture{t: t, g: g, o: o, store: store, sup: sup, statePath: statePath}
}

func issueCommentEvent(delivery string, number int) event.Event {
	b := eventEvent(event.DomainIssue, "comment", "created")
	b.Delivery = delivery
	b.Number = number
	return b
}

func TestSupervisorIssueFlow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{Title: "Fix the widget", Body: "The widget fails on startup.", State: "open"})
	f.g.addComment(7, humanComment(1, "hello there"))
	f.g.addComment(7, humanComment(2, "@agent please explain the bug"))

	// 1. Mention triggers a new independent OpenCode session and a Gitea reply.
	if err := f.sup.handle(ctx, issueCommentEvent("d-1", 7)); err != nil {
		t.Fatalf("handle d-1: %v", err)
	}
	rec, ok := f.resource("gitea/demo/issue/7")
	if !ok || rec.SessionID != "ses_1" || rec.LastCommentID != 2 || rec.Deliveries != 1 {
		t.Fatalf("state after d-1: %+v ok=%v", rec, ok)
	}
	if !f.processed("demo:d-1") || f.pendingCount() != 0 {
		t.Fatalf("after d-1: processed=%v pending=%d", f.processed("demo:d-1"), f.pendingCount())
	}
	// Resource/session mapping is persisted and survives a worker restart.
	fsReloaded, err := state.Load(f.statePath)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := state.NewFileStore(fsReloaded)
	rrec, ok, err := reloaded.Resource("gitea/demo/issue/7")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || rrec.SessionID != "ses_1" || rrec.LastCommentID != 2 {
		t.Fatalf("reloaded state = %+v ok=%v", rrec, ok)
	}
	if f.o.sessionCount() != 1 {
		t.Fatalf("sessions = %d, want 1", f.o.sessionCount())
	}
	creations := f.o.creationRequests()
	if len(creations) != 1 {
		t.Fatalf("creation requests = %d", len(creations))
	}
	title, _ := creations[0]["title"].(string)
	if !strings.Contains(title, "Fix the widget") || !strings.Contains(title, "issue #7") {
		t.Fatalf("session title = %q", title)
	}
	if creations[0]["agent"] != "general" {
		t.Fatalf("session agent = %v", creations[0]["agent"])
	}
	perms, _ := creations[0]["permissions"].([]any)
	if len(perms) != 1 {
		t.Fatalf("permissions = %v", creations[0]["permissions"])
	}
	if pm, _ := perms[0].(map[string]any); pm["effect"] != "deny" {
		t.Fatalf("default permission should deny tools: %v", perms[0])
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	for _, want := range []string{
		"Fix the widget", "The widget fails on startup.", "@agent please explain the bug",
		"Current description:", "Your Gitea bot identity is @botuser",
	} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("prompt missing %q\n%s", want, prompts[0])
		}
	}
	comments := f.g.commentsFor(7)
	if len(comments) != 3 {
		t.Fatalf("gitea comments = %d, want 3", len(comments))
	}
	reply := comments[len(comments)-1]
	if reply.User.Login != "botuser" || !strings.Contains(reply.Body, "assistant reply #1") {
		t.Fatalf("unexpected reply: %+v", reply)
	}
	msgID := opencode.MessageIDForSession("gitea/demo/issue/7", "d-1", "ses_1")
	if !strings.Contains(reply.Body, "<!-- forgeagent:v1 delivery=d-1 msg="+msgID+" worker_id=worker-1 -->") {
		t.Fatalf("reply missing hidden marker: %q", reply.Body)
	}
	if !strings.HasPrefix(reply.Body, "> 🤖 虚拟员工：`worker-1`\n\n") {
		t.Fatalf("reply missing virtual employee attribution: %q", reply.Body)
	}

	// 2. New human comment without mention: not triggered, nothing posted,
	// cursor is not advanced.
	f.g.addHumanComment(7, "bob", "just chatting about stuff")
	if err := f.sup.handle(ctx, issueCommentEvent("d-2", 7)); err != nil {
		t.Fatalf("handle d-2: %v", err)
	}
	if got := len(f.g.commentsFor(7)); got != 4 {
		t.Fatalf("comments after untriggered event = %d, want 4", got)
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("prompts after untriggered event = %d, want 1", got)
	}
	rec, _ = f.resource("gitea/demo/issue/7")
	if rec.LastCommentID != 2 || rec.Deliveries != 1 {
		t.Fatalf("state after d-2 = %+v", rec)
	}
	if !f.processed("demo:d-2") || f.pendingCount() != 0 {
		t.Fatalf("after d-2: processed=%v pending=%d", f.processed("demo:d-2"), f.pendingCount())
	}

	// 3. A later mention reuses the same session, includes the unprocessed
	// human comments incrementally, and posts a second reply.
	f.g.addHumanComment(7, "bob", "@agent now take the next step")
	if err := f.sup.handle(ctx, issueCommentEvent("d-3", 7)); err != nil {
		t.Fatalf("handle d-3: %v", err)
	}
	if f.o.sessionCount() != 1 {
		t.Fatalf("sessions after d-3 = %d, want 1 (reuse)", f.o.sessionCount())
	}
	prompts = f.o.prompts("ses_1")
	if len(prompts) != 2 {
		t.Fatalf("prompts after d-3 = %d, want 2", len(prompts))
	}
	for _, want := range []string{"already have the earlier conversation", "just chatting about stuff", "@agent now take the next step"} {
		if !strings.Contains(prompts[1], want) {
			t.Errorf("incremental prompt missing %q\n%s", want, prompts[1])
		}
	}
	if strings.Contains(prompts[1], "The widget fails on startup.") {
		t.Errorf("incremental prompt should not repeat the description:\n%s", prompts[1])
	}
	comments = f.g.commentsFor(7)
	if len(comments) != 6 {
		t.Fatalf("comments after d-3 = %d, want 6", len(comments))
	}
	last := comments[len(comments)-1]
	if !strings.Contains(last.Body, "assistant reply #2") || !strings.Contains(last.Body, "<!-- forgeagent:v1 delivery=d-3 msg=") {
		t.Fatalf("second reply = %q", last.Body)
	}
	rec, _ = f.resource("gitea/demo/issue/7")
	if rec.LastCommentID != 5 || rec.Deliveries != 2 {
		t.Fatalf("state after d-3 = %+v", rec)
	}

	// 4. The bot's own comment event (newest comment is the bot reply) does
	// not trigger a loop.
	if err := f.sup.handle(ctx, issueCommentEvent("d-4", 7)); err != nil {
		t.Fatalf("handle d-4: %v", err)
	}
	if got := len(f.g.commentsFor(7)); got != 6 {
		t.Fatalf("comments after bot event = %d, want 6", got)
	}
	if got := len(f.o.prompts("ses_1")); got != 2 {
		t.Fatalf("prompts after bot event = %d, want 2", got)
	}
	rec, _ = f.resource("gitea/demo/issue/7")
	if rec.LastCommentID != 5 || rec.Deliveries != 2 {
		t.Fatalf("state after d-4 = %+v", rec)
	}
	if !f.processed("demo:d-4") || f.pendingCount() != 0 {
		t.Fatalf("after d-4: processed=%v pending=%d", f.processed("demo:d-4"), f.pendingCount())
	}

	// 5. Slash command triggers too.
	f.g.addHumanComment(7, "bob", "/agent summarize the changes")
	if err := f.sup.handle(ctx, issueCommentEvent("d-5", 7)); err != nil {
		t.Fatalf("handle d-5: %v", err)
	}
	if got := len(f.o.prompts("ses_1")); got != 3 {
		t.Fatalf("prompts after d-5 = %d, want 3", got)
	}
	if got := len(f.g.commentsFor(7)); got != 8 {
		t.Fatalf("comments after d-5 = %d, want 8", got)
	}
	rec, _ = f.resource("gitea/demo/issue/7")
	if rec.LastCommentID != 7 || rec.Deliveries != 3 {
		t.Fatalf("state after d-5 = %+v", rec)
	}
}

func TestSupervisorLabelTriggerAndDrops(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(8, gitea.Issue{
		Title: "Label task", Body: "Task body", State: "open",
		Labels: []gitea.Label{{ID: 1, Name: "ai-assist"}},
	})
	labelEvent := event.Event{
		Schema: event.SchemaV1, Delivery: "l-1", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainIssue, Number: 8,
		Kind: "label", Action: "label_updated", Actor: "alice",
	}
	if err := f.sup.handle(ctx, labelEvent); err != nil {
		t.Fatalf("handle label event: %v", err)
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 1 || !strings.Contains(prompts[0], "Assist with this issue.") {
		t.Fatalf("label prompt = %v", prompts)
	}
	comments := f.g.commentsFor(8)
	if len(comments) != 1 || comments[0].User.Login != "botuser" {
		t.Fatalf("label reply comments = %+v", comments)
	}

	// Removing the label and re-sending a label event no longer matches.
	f.g.setLabels(8)
	labelEvent.Delivery = "l-2"
	if err := f.sup.handle(ctx, labelEvent); err != nil {
		t.Fatalf("handle label removed event: %v", err)
	}
	if f.o.sessionCount() != 1 || len(f.o.prompts("ses_1")) != 1 || len(f.g.commentsFor(8)) != 1 {
		t.Fatalf("label_updated without matching label should not trigger")
	}
	if !f.processed("demo:l-2") || f.pendingCount() != 0 {
		t.Fatalf("after l-2: processed=%v pending=%d", f.processed("demo:l-2"), f.pendingCount())
	}

	// Unknown resource (404) is dropped cleanly without leaving pending state.
	if err := f.sup.handle(ctx, issueCommentEvent("nf-1", 404)); err != nil {
		t.Fatalf("handle missing issue: %v", err)
	}
	if !f.processed("demo:nf-1") || f.pendingCount() != 0 {
		t.Fatalf("after nf-1: processed=%v pending=%d", f.processed("demo:nf-1"), f.pendingCount())
	}
}

func TestSupervisorProjectPausedSkipsModel(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.sup.mu.Lock()
	f.sup.projects["demo"].Paused = true
	f.sup.mu.Unlock()
	f.g.seedIssue(32, gitea.Issue{Title: "Paused", Body: "Body", State: "open"})
	f.g.addHumanComment(32, "alice", "@agent should not run")
	before := len(f.g.commentsFor(32))
	if err := f.sup.handle(ctx, issueCommentEvent("paused-1", 32)); err != nil {
		t.Fatalf("paused handle: %v", err)
	}
	if len(f.o.prompts("ses_1")) != 0 {
		t.Fatal("paused project must not call OpenCode")
	}
	if len(f.g.commentsFor(32)) != before {
		t.Fatal("paused project must not post a comment")
	}
	if !f.processed("demo:paused-1") || f.pendingCount() != 0 {
		t.Fatalf("paused delivery should settle safely: processed=%v pending=%d", f.processed("demo:paused-1"), f.pendingCount())
	}
	if lookup, ok := f.store.(interface {
		GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
	}); ok {
		if rec, found, err := lookup.GetProcessedDelivery("demo:paused-1"); err != nil || !found || rec.Reason != "project_paused" {
			t.Fatalf("paused processed reason = %+v found=%v err=%v", rec, found, err)
		}
	}
}

func TestSupervisorGuardrailsBlockRapidRepeatedTriggers(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.sup.guard = newGuardrails(guardrailsSettings{
		maxConcurrent: 1, minTriggerInterval: time.Hour, maxPerMinute: 10,
		maxPerDay: 10, maxFailures: 5, cooldown: time.Minute,
	}, f.sup.now)
	f.g.seedIssue(30, gitea.Issue{Title: "Guard", Body: "Body", State: "open"})
	f.g.addHumanComment(30, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("guard-1", 30)); err != nil {
		t.Fatalf("first handle: %v", err)
	}
	f.g.addHumanComment(30, "bob", "@agent second")
	err := f.sup.handle(ctx, issueCommentEvent("guard-2", 30))
	if err == nil || !strings.Contains(err.Error(), "guardrails blocked") {
		t.Fatalf("second handle error = %v, want guardrails blocked", err)
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("blocked trigger should not call OpenCode; prompts=%d", got)
	}
	if f.processed("demo:guard-2") {
		t.Fatal("blocked delivery must not be marked processed/successful")
	}
}

func TestSupervisorManualReplayForcesTurn(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{Title: "Replay task", Body: "Body", State: "open"})
	f.g.addHumanComment(7, "alice", "@agent explain the issue")
	if err := f.sup.handle(ctx, issueCommentEvent("d-1", 7)); err != nil {
		t.Fatalf("handle d-1: %v", err)
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("prompts after d-1 = %d, want 1", got)
	}

	// A normal new delivery with no unseen human comment is still a no-op.
	if err := f.sup.handle(ctx, issueCommentEvent("d-2", 7)); err != nil {
		t.Fatalf("handle d-2: %v", err)
	}
	if got := len(f.o.prompts("ses_1")); got != 1 {
		t.Fatalf("prompts after no-op delivery = %d, want 1", got)
	}

	// A manual replay forces a turn on the same session even though no new
	// comments exist, and posts a fresh reply under the replay delivery.
	replay := issueCommentEvent("replay-1", 7)
	replay.Replay = true
	if err := f.sup.handle(ctx, replay); err != nil {
		t.Fatalf("handle replay: %v", err)
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 2 {
		t.Fatalf("prompts after replay = %d, want 2", len(prompts))
	}
	if !strings.Contains(prompts[1], "manual replay") || !strings.Contains(prompts[1], "manual_replay") {
		t.Fatalf("replay prompt missing instructions:\n%s", prompts[1])
	}
	comments := f.g.commentsFor(7)
	if len(comments) != 3 {
		t.Fatalf("comments after replay = %d, want 3", len(comments))
	}
	last := comments[len(comments)-1]
	if last.User.Login != "botuser" || !strings.Contains(last.Body, "<!-- forgeagent:v1 delivery=replay-1 msg=") {
		t.Fatalf("replay reply = %+v", last)
	}
	rec, _ := f.resource("gitea/demo/issue/7")
	if rec.SessionID != "ses_1" || rec.Deliveries != 2 || rec.LastCommentID != 2 {
		t.Fatalf("state after replay = %+v", rec)
	}
	if !f.processed("demo:replay-1") || f.pendingCount() != 0 {
		t.Fatalf("after replay: processed=%v pending=%d", f.processed("demo:replay-1"), f.pendingCount())
	}
}

func TestSupervisorManualReplayEditsOriginalReplyComment(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(15, gitea.Issue{Title: "Replay edit", Body: "Body", State: "open"})
	human := f.g.addHumanComment(15, "alice", "@agent explain the issue")
	if err := f.sup.handle(ctx, issueCommentEvent("d-1", 15)); err != nil {
		t.Fatalf("handle d-1: %v", err)
	}
	comments := f.g.commentsFor(15)
	if len(comments) != 2 {
		t.Fatalf("comments after d-1 = %d, want 2", len(comments))
	}
	original := comments[1]

	replay := issueCommentEvent("replay-edit-1", 15)
	replay.Replay = true
	replay.ReplayOf = "d-1"
	replay.ReplyCommentID = original.ID
	if err := f.sup.handle(ctx, replay); err != nil {
		t.Fatalf("handle replay-edit-1: %v", err)
	}
	comments = f.g.commentsFor(15)
	if len(comments) != 2 {
		t.Fatalf("replay must edit the original reply, comments = %d", len(comments))
	}
	if comments[1].ID != original.ID {
		t.Fatalf("replay changed comment identity: got %d want %d", comments[1].ID, original.ID)
	}
	if !strings.Contains(comments[1].Body, "assistant reply #2") ||
		!strings.Contains(comments[1].Body, "<!-- forgeagent:v1 delivery=replay-edit-1 ") ||
		!strings.Contains(comments[1].Body, "replay_of=d-1") {
		t.Fatalf("edited replay reply = %q", comments[1].Body)
	}
	if edits := f.g.editsFor(original.ID); edits != 2 {
		// one edit for the initial placeholder -> reply, one for the replay.
		t.Fatalf("edits for original = %d, want 2", edits)
	}
	rec, _ := f.resource("gitea/demo/issue/15")
	if rec.Checkpoint == nil || rec.Checkpoint.LastReplyID != original.ID {
		t.Fatalf("checkpoint after replay = %+v", rec.Checkpoint)
	}

	// A second replay of the original delivery (looked up via the replay_of
	// marker, without an explicit comment ID) still edits the same comment.
	replay2 := issueCommentEvent("replay-edit-2", 15)
	replay2.Replay = true
	replay2.ReplayOf = "d-1"
	if err := f.sup.handle(ctx, replay2); err != nil {
		t.Fatalf("handle replay-edit-2: %v", err)
	}
	comments = f.g.commentsFor(15)
	if len(comments) != 2 || comments[1].ID != original.ID ||
		!strings.Contains(comments[1].Body, "assistant reply #3") ||
		!strings.Contains(comments[1].Body, "delivery=replay-edit-2") ||
		!strings.Contains(comments[1].Body, "replay_of=d-1") {
		t.Fatalf("second replay comments = %+v", comments)
	}
	if edits := f.g.editsFor(original.ID); edits != 3 {
		t.Fatalf("edits after second replay = %d, want 3", edits)
	}

	// A target ID that no longer exists falls back to creating a new comment.
	f.g.deleteComment(15, original.ID)
	replay3 := issueCommentEvent("replay-edit-3", 15)
	replay3.Replay = true
	replay3.ReplayOf = "d-1"
	replay3.ReplyCommentID = original.ID
	if err := f.sup.handle(ctx, replay3); err != nil {
		t.Fatalf("handle replay-edit-3: %v", err)
	}
	comments = f.g.commentsFor(15)
	if len(comments) != 2 {
		t.Fatalf("missing target fallback should create one comment, got %d", len(comments))
	}
	recreated := comments[len(comments)-1]
	if recreated.ID == original.ID || !strings.Contains(recreated.Body, "assistant reply #4") ||
		!strings.Contains(recreated.Body, "delivery=replay-edit-3") ||
		!strings.Contains(recreated.Body, "replay_of=d-1") {
		t.Fatalf("recreated reply = %+v", recreated)
	}

	// A human target is never edited, even if it quotes a forgeagent marker.
	humanWithMarker := f.g.addHumanComment(15, "alice", human.Body+"\n\n<!-- forgeagent:v1 delivery=x msg=y worker_id=worker-1 -->")
	beforeHuman := humanWithMarker.Body
	replay4 := issueCommentEvent("replay-edit-4", 15)
	replay4.Replay = true
	replay4.ReplayOf = "d-1"
	replay4.ReplyCommentID = humanWithMarker.ID
	if err := f.sup.handle(ctx, replay4); err != nil {
		t.Fatalf("handle replay-edit-4: %v", err)
	}
	comments = f.g.commentsFor(15)
	if f.g.editsFor(humanWithMarker.ID) != 0 {
		t.Fatalf("human comment %d must never be edited", humanWithMarker.ID)
	}
	for _, c := range comments {
		if c.ID == humanWithMarker.ID && c.Body != beforeHuman {
			t.Fatalf("human comment body changed: %q", c.Body)
		}
	}
	if len(comments) != 4 {
		t.Fatalf("invalid target fallback comments = %d, want 4", len(comments))
	}

	// Edit failures do not append a duplicate and can be retried safely.
	validTarget := comments[len(comments)-1]
	f.g.failNextEdits(1)
	replay5 := issueCommentEvent("replay-edit-5", 15)
	replay5.Replay = true
	replay5.ReplayOf = "replay-edit-4"
	replay5.ReplyCommentID = validTarget.ID
	beforeCount := len(f.g.commentsFor(15))
	err := f.sup.handle(ctx, replay5)
	if err == nil || !strings.Contains(err.Error(), "edit gitea comment") {
		t.Fatalf("handle replay-edit-5 error = %v, want edit failure", err)
	}
	if f.processed("demo:replay-edit-5") {
		t.Fatal("failed edit must not be marked processed")
	}
	if got := len(f.g.commentsFor(15)); got != beforeCount {
		t.Fatalf("failed edit created duplicate comment: %d -> %d", beforeCount, got)
	}
	if err := f.sup.handle(ctx, replay5); err != nil {
		t.Fatalf("retry replay-edit-5: %v", err)
	}
	if got := len(f.g.commentsFor(15)); got != beforeCount {
		t.Fatalf("retried edit created duplicate comment: %d -> %d", beforeCount, got)
	}
	if f.g.editsFor(validTarget.ID) != 1 {
		t.Fatalf("valid target edits = %d, want 1", f.g.editsFor(validTarget.ID))
	}

	// A race where the target disappeared between fetch and edit (404) also
	// falls back to creating a new reply instead of failing or overwriting.
	beforeCount = len(f.g.commentsFor(15))
	f.g.notFoundNextEdits(1)
	replay6 := issueCommentEvent("replay-edit-6", 15)
	replay6.Replay = true
	replay6.ReplayOf = "replay-edit-5"
	replay6.ReplyCommentID = validTarget.ID
	if err := f.sup.handle(ctx, replay6); err != nil {
		t.Fatalf("handle replay-edit-6: %v", err)
	}
	comments = f.g.commentsFor(15)
	if len(comments) != beforeCount+1 {
		t.Fatalf("404 fallback comments = %d, want %d", len(comments), beforeCount+1)
	}
	created := comments[len(comments)-1]
	if created.User.Login != "botuser" || !strings.Contains(created.Body, "delivery=replay-edit-6") ||
		!strings.Contains(created.Body, "replay_of=replay-edit-5") {
		t.Fatalf("404 fallback reply = %+v", created)
	}
}

func TestSupervisorRecordsWorkerAttributionOnProcessedDelivery(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(16, gitea.Issue{Title: "Attribution", Body: "Body", State: "open"})
	f.g.addHumanComment(16, "alice", "@agent explain")
	if err := f.sup.handle(ctx, issueCommentEvent("d-attr-1", 16)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	lookup, ok := f.store.(interface {
		GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
	})
	if !ok {
		t.Fatal("store does not expose processed delivery attribution")
	}
	rec, found, err := lookup.GetProcessedDelivery("demo:d-attr-1")
	if err != nil || !found {
		t.Fatalf("GetProcessedDelivery = %+v found=%v err=%v", rec, found, err)
	}
	if rec.WorkerID != "worker-1" {
		t.Fatalf("processed worker attribution = %q, want worker-1", rec.WorkerID)
	}
}

func TestSupervisorRetryAfterPostFailure(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(9, gitea.Issue{Title: "Retry task", Body: "Body", State: "open"})
	f.g.addComment(9, humanComment(1, "@agent do the thing"))
	f.g.failNextEdits(1)

	b := issueCommentEvent("r-1", 9)
	err := f.sup.handle(ctx, b)
	if err == nil || !strings.Contains(err.Error(), "edit processing placeholder comment") {
		t.Fatalf("handle error = %v, want reply edit failure", err)
	}
	if f.processed("demo:r-1") {
		t.Fatal("failed delivery must not be marked processed")
	}
	if got := f.pendingCount(); got != 1 {
		t.Fatalf("pending = %d, want 1", got)
	}
	rec, _ := f.resource("gitea/demo/issue/9")
	if rec.SessionID != "ses_1" || rec.LastCommentID != 0 || rec.Deliveries != 0 {
		t.Fatalf("state after failure = %+v", rec)
	}
	if comments := f.g.commentsFor(9); len(comments) != 2 || !strings.Contains(comments[1].Body, "处理失败") {
		t.Fatalf("comments after failure = %+v, want failed placeholder", comments)
	}

	// A restarted worker replays the durable pending event.
	pending := f.pending()
	if len(pending) != 1 || pending[0].Event.Delivery != "r-1" {
		t.Fatalf("pending events = %+v", pending)
	}
	if err := f.sup.handle(ctx, pending[0].Event); err != nil {
		t.Fatalf("retry handle: %v", err)
	}
	if !f.processed("demo:r-1") || f.pendingCount() != 0 {
		t.Fatalf("after retry: processed=%v pending=%d", f.processed("demo:r-1"), f.pendingCount())
	}
	comments := f.g.commentsFor(9)
	if len(comments) != 2 || comments[1].User.Login != "botuser" {
		t.Fatalf("comments after retry = %+v", comments)
	}
	rec, _ = f.resource("gitea/demo/issue/9")
	if rec.SessionID != "ses_1" || rec.LastCommentID != comments[1].ID || rec.Deliveries != 1 {
		t.Fatalf("state after retry = %+v", rec)
	}
	if f.o.sessionCount() != 1 {
		t.Fatalf("sessions = %d, want 1", f.o.sessionCount())
	}
	ids := f.o.promptIDs("ses_1")
	if len(ids) != 2 || ids[0] != ids[1] || ids[0] != opencode.MessageIDForSession("gitea/demo/issue/9", "r-1", "ses_1") {
		t.Fatalf("retry must reuse stable message id: %v", ids)
	}

	// Replaying an already-processed delivery is a no-op.
	if err := f.sup.handle(ctx, b); err != nil {
		t.Fatalf("replay handle: %v", err)
	}
	if got := len(f.g.commentsFor(9)); got != 2 {
		t.Fatalf("comments after replay = %d, want 2", got)
	}
	if got := len(f.o.prompts("ses_1")); got != 2 {
		t.Fatalf("prompts after replay = %d, want 2", got)
	}
}

func TestSupervisorSessionLostRecreatedFresh(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(10, gitea.Issue{Title: "Lost session", Body: "Recover context from Gitea.", State: "open"})
	f.g.addComment(10, humanComment(1, "@agent summarize"))
	if err := f.store.PutResource("gitea/demo/issue/10", state.ResourceState{
		SessionID: "ses_gone", CreatedAt: "2026-12-25T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	f.o.markMissing("ses_gone")

	if err := f.sup.handle(ctx, issueCommentEvent("lost-1", 10)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if f.o.sessionCount() != 1 {
		t.Fatalf("sessions = %d, want 1 recreated session", f.o.sessionCount())
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	for _, want := range []string{"Current description:", "Recover context from Gitea.", "@agent summarize"} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("recreated session prompt should be fresh, missing %q\n%s", want, prompts[0])
		}
	}
	rec, _ := f.resource("gitea/demo/issue/10")
	if rec.SessionID != "ses_1" || rec.LastCommentID != 1 || rec.Deliveries != 1 {
		t.Fatalf("state after recovery = %+v", rec)
	}
	if got := len(f.g.commentsFor(10)); got != 2 {
		t.Fatalf("comments = %d, want 2", got)
	}
}

func TestSupervisorPRReviewRequestWithDiff(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(8, gitea.Issue{Title: "Improve docs", Body: "PR body text", State: "open"})
	f.g.seedPR(8, gitea.PullRequest{
		Title: "Improve docs", Body: "PR body text", State: "open",
		RequestedReviewers: []gitea.User{{Login: "botuser"}},
	})
	f.g.seedDiff(8, "diff --git a/README.md b/README.md\n+hello world")

	b := event.Event{
		Schema: event.SchemaV1, Delivery: "pr-1", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: event.DomainPR, Number: 8,
		Kind: "review_request", Action: "review_requested", Actor: "alice",
	}
	if err := f.sup.handle(ctx, b); err != nil {
		t.Fatalf("handle pr event: %v", err)
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 1 {
		t.Fatalf("prompts = %d, want 1", len(prompts))
	}
	for _, want := range []string{"pull request #8: Improve docs", "review was requested from you", "diff --git a/README.md b/README.md", "+hello world"} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("pr prompt missing %q\n%s", want, prompts[0])
		}
	}
	rec, ok := f.resource("gitea/demo/pr/8")
	if !ok || rec.SessionID != "ses_1" || rec.Deliveries != 1 {
		t.Fatalf("pr state = %+v ok=%v", rec, ok)
	}
	if got := len(f.g.commentsFor(8)); got != 1 {
		t.Fatalf("pr comments = %d, want 1", got)
	}
}

func TestSupervisorDropsMismatchedRepo(t *testing.T) {
	f := newFixture(t)
	b := issueCommentEvent("m-1", 7)
	b.Repo = "other/repo"
	if err := f.sup.handle(context.Background(), b); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if !f.processed("demo:m-1") || f.pendingCount() != 0 || f.o.sessionCount() != 0 {
		t.Fatalf("mismatched repo should be dropped cleanly")
	}
}

func TestSupervisorReconcileRecoversMissedComment(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(11, gitea.Issue{Title: "Reconcile me", Body: "Body", State: "open"})
	f.g.addHumanComment(11, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("rec-1", 11)); err != nil {
		t.Fatalf("handle rec-1: %v", err)
	}
	if got := len(f.g.commentsFor(11)); got != 2 {
		t.Fatalf("comments after rec-1 = %d, want 2", got)
	}

	// A second mention arrives, but its webhook event is lost.
	f.g.addHumanComment(11, "bob", "@agent second missed event")

	runCtx, cancel := context.WithCancel(ctx)
	events := make(chan event.Event, 4)
	f.sup.sched = scheduler.NewScheduler(runCtx, func(_ context.Context, b event.Event) error {
		events <- b
		return nil
	}, t.Logf, 1, 0)
	f.sup.reconcileOnce(ctx)

	var rb event.Event
	select {
	case rb = <-events:
	case <-time.After(2 * time.Second):
		cancel()
		f.sup.sched.Wait()
		t.Fatal("reconcile did not submit a event for the missed mention")
	}
	cancel()
	f.sup.sched.Wait()

	if rb.Kind != "reconcile" || rb.Action != "swept" || rb.Domain != event.DomainIssue || rb.Number != 11 || rb.Project != "demo" {
		t.Fatalf("reconcile event = %+v", rb)
	}
	if !strings.HasPrefix(rb.Delivery, "reconcile-") {
		t.Fatalf("reconcile delivery = %q", rb.Delivery)
	}
	if err := rb.Validate(); err != nil {
		t.Fatalf("reconcile event invalid: %v", err)
	}

	// Processing the synthetic event reuses the session and advances the cursor.
	if err := f.sup.handle(ctx, rb); err != nil {
		t.Fatalf("handle reconcile event: %v", err)
	}
	if f.o.sessionCount() != 1 {
		t.Fatalf("sessions = %d, want 1 (reuse)", f.o.sessionCount())
	}
	comments := f.g.commentsFor(11)
	if len(comments) != 4 {
		t.Fatalf("comments after reconcile = %d, want 4", len(comments))
	}
	last := comments[len(comments)-1]
	if last.User.Login != "botuser" || !strings.Contains(last.Body, "assistant reply #2") || !strings.Contains(last.Body, "forgeagent:v1 delivery="+rb.Delivery) {
		t.Fatalf("reconcile reply = %+v", last)
	}
	rec, _ := f.resource("gitea/demo/issue/11")
	if rec.Deliveries != 2 || rec.LastCommentID != 3 || rec.SessionID != "ses_1" {
		t.Fatalf("state after reconcile = %+v", rec)
	}

	// A follow-up sweep with no new human comments submits nothing.
	f.sup.sched = scheduler.NewScheduler(runCtx2(t), func(_ context.Context, b event.Event) error {
		events <- b
		return nil
	}, t.Logf, 1, 0)
	f.sup.reconcileOnce(ctx)
	select {
	case b := <-events:
		t.Fatalf("unexpected reconcile event: %+v", b)
	default:
	}
	if s := f.sup.snapshotSummary(); s.LastReconcileSubmitted != 0 || s.LastReconcileChecked != 1 || s.LastReconcileAt == "" {
		t.Fatalf("reconcile summary = %+v", s)
	}
}

func runCtx2(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

func TestSupervisorApplyProjects(t *testing.T) {
	f := newFixture(t)
	projects := []settings.Project{
		{
			ID: "demo", GiteaURL: f.g.server.URL, Repo: "o/r", BotUsername: "botuser", Token: "gitea-token",
			Triggers: settings.Triggers{MentionNames: []string{"@Agent"}},
		},
		{
			ID: "other", GiteaURL: f.g.server.URL, Repo: "o/r2", BotUsername: "botuser", Token: "gitea-token",
			Triggers: settings.Triggers{Labels: []string{"AI"}},
		},
	}
	if err := f.sup.ApplyProjects(projects); err != nil {
		t.Fatalf("apply projects: %v", err)
	}
	ids := f.sup.projectIDs()
	if len(ids) != 2 || ids[0] != "demo" || ids[1] != "other" {
		t.Fatalf("project ids = %v", ids)
	}
	p, gc := f.sup.project("other")
	if p == nil || gc == nil || p.Repo != "o/r2" || p.Triggers.Labels[0] != "AI" {
		t.Fatalf("project other = %+v client=%v", p, gc)
	}

	// An invalid update must not clobber the active project set.
	if err := f.sup.ApplyProjects([]settings.Project{{ID: "Bad ID", GiteaURL: f.g.server.URL, Repo: "o/r", Token: "t"}}); err == nil {
		t.Fatal("expected validation error")
	}
	if ids := f.sup.projectIDs(); len(ids) != 2 {
		t.Fatalf("project ids after rejected update = %v", ids)
	}

	// Removing a project drops it from the active map.
	if err := f.sup.ApplyProjects([]settings.Project{projects[1]}); err != nil {
		t.Fatalf("apply removal: %v", err)
	}
	if p, _ := f.sup.project("demo"); p != nil {
		t.Fatal("demo should have been removed")
	}
	if p, _ := f.sup.project("other"); p == nil {
		t.Fatal("other should remain")
	}
}

func TestSupervisorRejectsToolCallLeakAndRequestsPlainReply(t *testing.T) {
	f := newFixture(t)
	leak := "<\uFF5CDSML\uFF5C calls>\n<\uFF5CDSML\uFF5C invoke name=\"bash\">\n<\uFF5CDSML\uFF5C parameter name=\"command\" string=\"true\">ls -la</\uFF5CDSML\uFF5C parameter>\n</\uFF5CDSML\uFF5C invoke>\n</\uFF5CDSML\uFF5C calls>"
	f.o.queueReplies(leak, "这是基于现有 Issue 上下文的正常中文回复。")
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{Title: "Task review", Body: "Check the task plan.", State: "open"})
	f.g.addHumanComment(7, "alice", "@agent 检查下任务是否合理")
	if err := f.sup.handle(ctx, issueCommentEvent("leak-1", 7)); err != nil {
		t.Fatalf("handle with leaked first reply: %v", err)
	}
	comments := f.g.commentsFor(7)
	if len(comments) != 2 {
		t.Fatalf("gitea comments = %d, want 2", len(comments))
	}
	reply := comments[len(comments)-1]
	if strings.Contains(reply.Body, "DSML") || strings.Contains(reply.Body, "invoke") {
		t.Fatalf("raw tool-call markup posted to Gitea: %q", reply.Body)
	}
	if !strings.Contains(reply.Body, "正常中文回复") {
		t.Fatalf("corrected reply not posted: %q", reply.Body)
	}
	prompts := f.o.prompts("ses_1")
	if len(prompts) != 2 || !strings.Contains(prompts[1], "tool-call markup") {
		t.Fatalf("expected one corrective prompt, prompts=%d", len(prompts))
	}
	ids := f.o.promptIDs("ses_1")
	if len(ids) != 2 || ids[0] == ids[1] || !strings.HasSuffix(ids[1], "-fix1") {
		t.Fatalf("prompt ids = %v", ids)
	}
}

func TestSupervisorDoesNotPostWhenToolCallLeakPersists(t *testing.T) {
	f := newFixture(t)
	leak := "<\uFF5CDSML\uFF5C calls>\n<\uFF5CDSML\uFF5C invoke name=\"bash\">ls</\uFF5CDSML\uFF5C invoke>\n</\uFF5CDSML\uFF5C calls>"
	f.o.queueReplies(leak, leak, leak)
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{Title: "Task review", Body: "Check the task plan.", State: "open"})
	f.g.addHumanComment(7, "alice", "@agent 检查下任务是否合理")
	err := f.sup.handle(ctx, issueCommentEvent("leak-2", 7))
	if err == nil || !strings.Contains(err.Error(), "raw tool-call markup") {
		t.Fatalf("handle with persistent leak = %v, want tool-call error", err)
	}
	comments := f.g.commentsFor(7)
	if len(comments) != 2 || !strings.Contains(comments[1].Body, "处理失败") ||
		strings.Contains(comments[1].Body, "DSML") || strings.Contains(comments[1].Body, "invoke") {
		t.Fatalf("leaked reply was posted or placeholder not marked failed: %+v", comments)
	}
	if len(f.o.prompts("ses_1")) != 3 {
		t.Fatalf("expected initial + 2 corrective prompts, got %d", len(f.o.prompts("ses_1")))
	}
}

func TestSupervisorUsesDedicatedBotTokenForBackendOperations(t *testing.T) {
	// The fake Gitea server only accepts the bot token; the operator token in
	// the project config would fail authentication if used by the worker.
	f := newFixtureWithTokens(t, "operator-only-token", "bot-account-token")
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{Title: "Bot token", Body: "Worker must act as the bot account.", State: "open"})
	f.g.addHumanComment(7, "alice", "@agent confirm")
	if err := f.sup.handle(ctx, issueCommentEvent("bot-token-1", 7)); err != nil {
		t.Fatalf("handle with bot token: %v", err)
	}
	comments := f.g.commentsFor(7)
	if len(comments) != 2 || comments[len(comments)-1].User.Login != "botuser" {
		t.Fatalf("bot reply missing: %+v", comments)
	}
}

func TestSupervisorReconcileSkipsWhenPending(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(12, gitea.Issue{Title: "Reconcile pending", Body: "Body", State: "open"})
	f.g.addHumanComment(12, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("rec-p-1", 12)); err != nil {
		t.Fatalf("handle initial: %v", err)
	}
	// A missed human comment exists, but the normal event is still pending in
	// the shared outbox (e.g. another worker is processing it). Reconcile must
	// not synthesize a duplicate event.
	f.g.addHumanComment(12, "bob", "@agent missed but pending")
	if _, err := f.store.AddPending(issueCommentEvent("rec-p-2", 12)); err != nil {
		t.Fatalf("AddPending: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	events := make(chan event.Event, 2)
	f.sup.sched = scheduler.NewScheduler(runCtx, func(_ context.Context, b event.Event) error {
		events <- b
		return nil
	}, t.Logf, 1, 0)
	f.sup.reconcileOnce(ctx)
	select {
	case ev := <-events:
		cancel()
		f.sup.sched.Wait()
		t.Fatalf("reconcile submitted duplicate event while pending: %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
	cancel()
	f.sup.sched.Wait()
}

func TestSupervisorHeartbeatSummary(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{Title: "Summary", Body: "Body", State: "open"})
	f.g.addHumanComment(7, "alice", "@agent ping")
	if err := f.sup.handle(ctx, issueCommentEvent("sum-1", 7)); err != nil {
		t.Fatal(err)
	}
	sum := f.sup.snapshotSummary()
	if len(sum.Sessions) != 1 || sum.Sessions[0].Key != "gitea/demo/issue/7" ||
		sum.Sessions[0].SessionID != "ses_1" || sum.Sessions[0].Deliveries != 1 ||
		sum.Sessions[0].Domain != "issue" || sum.Sessions[0].Number != 7 {
		t.Fatalf("summary sessions = %+v", sum.Sessions)
	}
	if sum.PendingTotal != 0 {
		t.Fatalf("summary pending = %+v", sum.Pending)
	}
	if sum.Processing == nil || *sum.Processing != 0 || len(sum.ProcessingKeys) != 0 {
		t.Fatalf("summary processing = %v keys=%v", sum.Processing, sum.ProcessingKeys)
	}
	if _, err := f.store.AddPending(issueCommentEvent("sum-2", 7)); err != nil {
		t.Fatal(err)
	}
	sum = f.sup.snapshotSummary()
	if sum.PendingTotal != 1 || len(sum.Pending) != 1 || sum.Pending[0].Key != "gitea/demo/issue/7" || sum.Pending[0].Count != 1 {
		t.Fatalf("summary pending after AddPending = %+v", sum.Pending)
	}
	// While a resource key is executing on this worker, the summary reports
	// only this worker's active count/keys (not the shared pending outbox).
	activeStarted := make(chan struct{})
	releaseActive := make(chan struct{})
	activeSup := scheduler.NewScheduler(ctx, func(_ context.Context, _ event.Event) error {
		select {
		case <-activeStarted:
		default:
			close(activeStarted)
		}
		<-releaseActive
		return nil
	}, nil, 1, 0)
	f.sup.sched = activeSup
	activeSup.Submit(issueCommentEvent("active-1", 7))
	<-activeStarted
	sum = f.sup.snapshotSummary()
	if sum.Processing == nil || *sum.Processing != 1 || len(sum.ProcessingKeys) != 1 || sum.ProcessingKeys[0] != "gitea/demo/issue/7" {
		t.Fatalf("summary while active = %v keys=%v", sum.Processing, sum.ProcessingKeys)
	}
	close(releaseActive)
	activeSup.Wait()
	sum = f.sup.snapshotSummary()
	if sum.Processing == nil || *sum.Processing != 0 || len(sum.ProcessingKeys) != 0 {
		t.Fatalf("summary after active drain = %v keys=%v", sum.Processing, sum.ProcessingKeys)
	}
}

func newWorkspaceFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	g := newFakeGitea(t, "o/r", "gitea-token", "botuser")
	o := newFakeOpenCode(t, "oc-password")

	seed := filepath.Join(t.TempDir(), "seed")
	bare := filepath.Join(t.TempDir(), "remote.git")
	runTestGit(t, t.TempDir(), "init", "--bare", "--initial-branch=main", bare)
	runTestGit(t, t.TempDir(), "init", "--initial-branch=main", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seed, "add", "README.md")
	runTestGit(t, seed, "commit", "-m", "seed")
	runTestGit(t, seed, "push", bare, "main")

	root := filepath.Join(t.TempDir(), "workspaces")
	dir := filepath.Join(root, "demo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, root, "clone", "--quiet", bare, dir)

	statePath := filepath.Join(t.TempDir(), "state", "worker-state.json")
	raw := fmt.Sprintf(`{
		"nats_url": "nats://127.0.0.1:4222",
		"state_file": %q,
		"workspace_root": %q,
		"opencode": {"url": %q, "password": "oc-password", "agent": "general", "wait_timeout": "5s"},
		"retry": {"max_attempts": 2, "backoff": "1ms"},
		"guardrails": {"disable": true},
		"projects": [{
			"id": "demo", "name": "Demo", "gitea_url": %q, "repo": "o/r",
			"token": "gitea-token", "bot_username": "botuser", "workdir": "",
			"triggers": {"mention_names": ["@agent"]}
		}]
	}`, statePath, root, o.server.URL, g.server.URL)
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
	return &fixture{t: t, g: g, o: o, store: store, sup: sup, statePath: statePath}, dir
}

func TestSupervisorWorkspaceSessionAndPolicyChange(t *testing.T) {
	f, dir := newWorkspaceFixture(t)
	ctx := context.Background()
	f.g.seedIssue(21, gitea.Issue{Title: "Workspace task", Body: "Inspect README.md.", State: "open"})
	f.g.addHumanComment(21, "alice", "@agent what does the readme say?")
	if err := f.sup.handle(ctx, issueCommentEvent("ws-1", 21)); err != nil {
		t.Fatalf("handle ws-1: %v", err)
	}
	creations := f.o.creationRequests()
	if len(creations) != 1 {
		t.Fatalf("creations = %d", len(creations))
	}
	loc, _ := creations[0]["location"].(map[string]any)
	if loc == nil || filepath.Clean(fmt.Sprint(loc["directory"])) != filepath.Clean(dir) {
		t.Fatalf("session location = %v, want %s", creations[0]["location"], dir)
	}
	perms, _ := creations[0]["permissions"].([]any)
	wantActions := []string{"*", "read", "glob", "grep", "external_directory"}
	wantEffects := []string{"deny", "allow", "allow", "allow", "deny"}
	if len(perms) != len(wantActions) {
		t.Fatalf("default workspace profile permissions = %v", creations[0]["permissions"])
	}
	for i, raw := range perms {
		m, _ := raw.(map[string]any)
		if m["action"] != wantActions[i] || m["effect"] != wantEffects[i] {
			t.Fatalf("permission[%d] = %v, want %s %s", i, m, wantActions[i], wantEffects[i])
		}
	}
	prompt := f.o.prompts("ses_1")[0]
	if !strings.Contains(prompt, dir) || !strings.Contains(prompt, "Repository workspace") {
		t.Fatalf("prompt missing workspace path:\n%s", prompt)
	}
	if strings.Contains(prompt, "Do not use tools") {
		t.Fatalf("workspace prompt still forbids tools:\n%s", prompt)
	}
	// The git token must never appear in the session prompt or creation metadata.
	creationJSON, _ := json.Marshal(creations[0])
	if strings.Contains(prompt, "gitea-token") || strings.Contains(string(creationJSON), "gitea-token") {
		t.Fatalf("credential leaked into session request/prompt: %s", creationJSON)
	}
	rec, _ := f.resource("gitea/demo/issue/21")
	if rec.SessionPolicy == "" {
		t.Fatal("session policy fingerprint was not persisted")
	}

	// Changing the tool profile and explicit rules must recreate the session
	// with the new policy on the next trigger (config hot reload).
	p := f.sup.cfg.Projects[0]
	p.ToolProfile = settings.ToolProfileReadWrite
	p.Permissions = []settings.PermissionRule{
		{Action: "shell", Resource: "git status *", Effect: "allow"},
		{Action: "read", Resource: "*.env", Effect: "deny"},
	}
	if err := f.sup.ApplyProjects([]settings.Project{p}); err != nil {
		t.Fatalf("ApplyProjects: %v", err)
	}
	f.g.addHumanComment(21, "alice", "@agent please update it")
	if err := f.sup.handle(ctx, issueCommentEvent("ws-2", 21)); err != nil {
		t.Fatalf("handle ws-2: %v", err)
	}
	if f.o.sessionCount() != 2 {
		t.Fatalf("sessions = %d, want 2 after policy change", f.o.sessionCount())
	}
	creations = f.o.creationRequests()
	loc2, _ := creations[1]["location"].(map[string]any)
	if loc2 == nil || filepath.Clean(fmt.Sprint(loc2["directory"])) != filepath.Clean(dir) {
		t.Fatalf("recreated session location = %v", creations[1]["location"])
	}
	perms2, _ := creations[1]["permissions"].([]any)
	hasRule := func(action, resource, effect string) bool {
		for _, raw := range perms2 {
			if m, _ := raw.(map[string]any); m["action"] == action && m["resource"] == resource && m["effect"] == effect {
				return true
			}
		}
		return false
	}
	for _, want := range [][3]string{
		{"*", "*", "deny"},
		{"edit", "*", "allow"},
		{"shell", "git status *", "allow"},
		{"read", "*.env", "deny"},
		{"external_directory", "*", "deny"},
	} {
		if !hasRule(want[0], want[1], want[2]) {
			t.Fatalf("recreated session missing rule %v in %v", want, perms2)
		}
	}
	if len(perms2) != 8 {
		t.Fatalf("read_write session permissions count = %d, want 8: %v", len(perms2), perms2)
	}
	rec, _ = f.resource("gitea/demo/issue/21")
	if rec.SessionID != "ses_2" || rec.Deliveries != 2 {
		t.Fatalf("state after policy change = %+v", rec)
	}
}

func TestSupervisorAgentRoleMapsProjectPolicyAndPublish(t *testing.T) {
	f := newFixture(t)
	project := f.sup.cfg.Projects[0]
	project.Workdir = t.TempDir()
	project.ToolProfile = settings.ToolProfileReadWrite
	project.Permissions = []settings.PermissionRule{
		{Action: "edit", Resource: "*", Effect: "allow"},
		{Action: "read", Resource: "*.env", Effect: "deny"},
	}
	project.Publish = settings.PublishConfig{Enabled: true, BranchPrefix: "bot/"}
	doc := settings.Document{
		Projects: []settings.Project{project},
		Workers: map[string]settings.WorkerSettings{
			f.sup.cfg.WorkerID: {Projects: []string{"demo"}, Role: settings.AgentRoleViewer},
		},
	}
	if err := f.sup.ApplyPlatform(doc); err != nil {
		t.Fatalf("ApplyPlatform viewer: %v", err)
	}
	viewer, _ := f.sup.project("demo")
	if viewer == nil || viewer.ToolProfile != settings.ToolProfileReadOnly || viewer.Publish.Enabled {
		t.Fatalf("viewer project = %+v", viewer)
	}
	for _, pair := range permissionPairs(f.sup.sessionPermissions(viewer, "/ws")) {
		if pair[0] == "edit" && pair[2] == "allow" {
			t.Fatalf("viewer session allowed edit: %+v", f.sup.sessionPermissions(viewer, "/ws"))
		}
	}
	if len(viewer.Permissions) != 1 || viewer.Permissions[0].Effect != "deny" {
		t.Fatalf("viewer permissions = %+v", viewer.Permissions)
	}

	doc.Workers[f.sup.cfg.WorkerID] = settings.WorkerSettings{Projects: []string{"demo"}, Role: settings.AgentRoleCommitter}
	if err := f.sup.ApplyPlatform(doc); err != nil {
		t.Fatalf("ApplyPlatform committer: %v", err)
	}
	committer, _ := f.sup.project("demo")
	if committer == nil || committer.ToolProfile != settings.ToolProfileReadWrite || !committer.Publish.Enabled || committer.Publish.BranchPrefix != "bot/" {
		t.Fatalf("committer project = %+v", committer)
	}
	foundEdit := false
	for _, pair := range permissionPairs(f.sup.sessionPermissions(committer, "/ws")) {
		if pair[0] == "edit" && pair[2] == "allow" {
			foundEdit = true
		}
	}
	if !foundEdit {
		t.Fatalf("committer session lacks edit permission: %+v", f.sup.sessionPermissions(committer, "/ws"))
	}
}

func permissionPairs(rules []opencode.PermissionRule) [][3]string {
	out := make([][3]string, 0, len(rules))
	for _, r := range rules {
		out = append(out, [3]string{r.Action, r.Resource, r.Effect})
	}
	return out
}

func TestSessionPermissionsProfilesAndSandbox(t *testing.T) {
	sup := &Supervisor{cfg: &Config{}}
	// Default without a workspace: deny_all.
	if got := permissionPairs(sup.sessionPermissions(&ProjectConfig{ID: "demo"}, "")); len(got) != 1 || got[0] != [3]string{"*", "*", "deny"} {
		t.Fatalf("default no-workspace permissions = %+v", got)
	}
	// Default with a workspace: read_only profile (read/glob/grep only) + sandbox.
	wantReadOnly := [][3]string{
		{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"}, {"grep", "*", "allow"}, {"external_directory", "*", "deny"},
	}
	got := permissionPairs(sup.sessionPermissions(&ProjectConfig{ID: "demo"}, "/ws"))
	if fmt.Sprint(got) != fmt.Sprint(wantReadOnly) {
		t.Fatalf("default workspace permissions = %v, want %v", got, wantReadOnly)
	}

	// Global read_write profile plus a shell allowlist; project without a
	// policy inherits it.
	sup.cfg.OpenCode.ToolProfile = settings.ToolProfileReadWrite
	sup.cfg.OpenCode.Permissions = []settings.PermissionRule{{Action: "shell", Resource: "git diff *", Effect: "allow"}}
	got = permissionPairs(sup.sessionPermissions(&ProjectConfig{ID: "demo"}, "/ws"))
	wantReadWrite := [][3]string{
		{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"}, {"grep", "*", "allow"}, {"edit", "*", "allow"},
		{"shell", "git diff *", "allow"}, {"external_directory", "*", "deny"},
	}
	if fmt.Sprint(got) != fmt.Sprint(wantReadWrite) {
		t.Fatalf("global read_write permissions = %v, want %v", got, wantReadWrite)
	}

	// Project policy overrides the worker policy as a unit; explicit
	// external_directory rules act as a whitelist and are not overridden.
	project := &ProjectConfig{ID: "demo", ToolProfile: settings.ToolProfileReadWrite, Permissions: []settings.PermissionRule{
		{Action: "external_directory", Resource: "/data/*", Effect: "allow"},
	}}
	got = permissionPairs(sup.sessionPermissions(project, "/ws"))
	wantProject := [][3]string{
		{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"}, {"grep", "*", "allow"}, {"edit", "*", "allow"},
		{"external_directory", "/data/*", "allow"},
	}
	if fmt.Sprint(got) != fmt.Sprint(wantProject) {
		t.Fatalf("project override permissions = %v, want %v", got, wantProject)
	}

	// Explicit legacy rules always sit on an explicit deny-all base, so they
	// cannot accidentally inherit OpenCode's allow-all defaults.
	legacy := &ProjectConfig{ID: "demo", Permissions: []settings.PermissionRule{{Action: "edit", Resource: "*", Effect: "allow"}}}
	got = permissionPairs(sup.sessionPermissions(legacy, "/ws"))
	wantLegacy := [][3]string{{"*", "*", "deny"}, {"edit", "*", "allow"}, {"external_directory", "*", "deny"}}
	if fmt.Sprint(got) != fmt.Sprint(wantLegacy) {
		t.Fatalf("legacy explicit permissions = %v, want %v", got, wantLegacy)
	}

	// Without a workspace directory no extra sandbox rule is injected.
	got = permissionPairs(sup.sessionPermissions(&ProjectConfig{ID: "demo", Permissions: []settings.PermissionRule{{Action: "read", Resource: "*", Effect: "allow"}}}, ""))
	wantNoWS := [][3]string{{"*", "*", "deny"}, {"read", "*", "allow"}}
	if fmt.Sprint(got) != fmt.Sprint(wantNoWS) {
		t.Fatalf("no-workspace explicit permissions = %v, want %v", got, wantNoWS)
	}
}

func TestSupervisorEmptyReplyFailsWithoutPostingComment(t *testing.T) {
	f := newFixture(t)
	f.o.queueReplies("   ")
	ctx := context.Background()
	f.g.seedIssue(31, gitea.Issue{Title: "Empty reply", Body: "Body", State: "open"})
	f.g.addHumanComment(31, "alice", "@agent ping")
	err := f.sup.handle(ctx, issueCommentEvent("empty-1", 31))
	if err == nil {
		t.Fatal("expected an error for an empty assistant reply")
	}
	comments := f.g.commentsFor(31)
	if len(comments) != 2 || !strings.Contains(comments[1].Body, "处理失败") {
		t.Fatalf("empty reply must only leave a failed placeholder, got: %+v", comments)
	}
	if f.processed("demo:empty-1") || f.pendingCount() != 1 {
		t.Fatalf("failed empty reply should remain pending: processed=%v pending=%d", f.processed("demo:empty-1"), f.pendingCount())
	}
}

func TestSupervisorModelSelectionRecreatesSession(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	base := f.sup.cfg.Projects[0]
	base.Model = "agnes/model-a"
	if err := f.sup.ApplyProjects([]settings.Project{base}); err != nil {
		t.Fatalf("ApplyProjects model-a: %v", err)
	}
	f.g.seedIssue(41, gitea.Issue{Title: "Model task", Body: "body", State: "open"})
	f.g.addHumanComment(41, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("model-1", 41)); err != nil {
		t.Fatalf("handle model-1: %v", err)
	}
	creations := f.o.creationRequests()
	if len(creations) != 1 {
		t.Fatalf("creations = %d", len(creations))
	}
	m, _ := creations[0]["model"].(map[string]any)
	if m["providerID"] != "agnes" || m["id"] != "model-a" {
		t.Fatalf("session model = %v", creations[0]["model"])
	}

	base.Model = "agnes/model-b"
	if err := f.sup.ApplyProjects([]settings.Project{base}); err != nil {
		t.Fatalf("ApplyProjects model-b: %v", err)
	}
	f.g.addHumanComment(41, "alice", "@agent second")
	if err := f.sup.handle(ctx, issueCommentEvent("model-2", 41)); err != nil {
		t.Fatalf("handle model-2: %v", err)
	}
	if f.o.sessionCount() != 2 {
		t.Fatalf("sessions = %d, want 2 after model change", f.o.sessionCount())
	}
	creations = f.o.creationRequests()
	m2, _ := creations[1]["model"].(map[string]any)
	if m2["providerID"] != "agnes" || m2["id"] != "model-b" {
		t.Fatalf("recreated session model = %v", creations[1]["model"])
	}
	rec, _ := f.resource("gitea/demo/issue/41")
	if rec.SessionID != "ses_2" {
		t.Fatalf("state after model change = %+v", rec)
	}
}

func TestSupervisorWorkerSettingsScopeAndDefaultModel(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	triggers := settings.Triggers{MentionNames: []string{"@agent"}}
	projects := []settings.Project{
		{ID: "demo", GiteaURL: f.g.server.URL, Repo: "o/r", Token: "gitea-token", Triggers: triggers},
		{ID: "shared", GiteaURL: f.g.server.URL, Repo: "o/r", Token: "gitea-token", Triggers: triggers},
		{ID: "mine", GiteaURL: f.g.server.URL, Repo: "o/r", Token: "gitea-token", Triggers: triggers},
	}
	doc := settings.Document{
		Projects: projects,
		Workers: map[string]settings.WorkerSettings{
			f.sup.cfg.WorkerID: {Projects: []string{"mine", "shared"}, Model: "agnes/worker-default"},
		},
	}
	if err := f.sup.ApplyPlatform(doc); err != nil {
		t.Fatalf("ApplyPlatform: %v", err)
	}
	ids := f.sup.projectIDs()
	if len(ids) != 2 || ids[0] != "mine" || ids[1] != "shared" {
		t.Fatalf("managed project ids = %v, want [mine shared]", ids)
	}
	if p, _ := f.sup.project("demo"); p != nil {
		t.Fatal("project outside worker settings should not be managed")
	}

	// Sessions use the worker online default model when the project has no override.
	f.g.seedIssue(51, gitea.Issue{Title: "Scope task", Body: "body", State: "open"})
	f.g.addHumanComment(51, "alice", "@agent first")
	b := issueCommentEvent("scope-1", 51)
	b.Project = "mine"
	if err := f.sup.handle(ctx, b); err != nil {
		t.Fatalf("handle scope-1: %v", err)
	}
	creations := f.o.creationRequests()
	if len(creations) != 1 {
		t.Fatalf("creations = %d", len(creations))
	}
	m, _ := creations[0]["model"].(map[string]any)
	if m["providerID"] != "agnes" || m["id"] != "worker-default" {
		t.Fatalf("worker default model = %v, want agnes/worker-default", creations[0]["model"])
	}

	// A project-level model overrides the worker default and recreates the session.
	projects[2].Model = "Workers/project-model"
	doc.Projects = projects
	if err := f.sup.ApplyPlatform(doc); err != nil {
		t.Fatalf("ApplyPlatform project model: %v", err)
	}
	f.g.addHumanComment(51, "alice", "@agent second")
	b2 := issueCommentEvent("scope-2", 51)
	b2.Project = "mine"
	if err := f.sup.handle(ctx, b2); err != nil {
		t.Fatalf("handle scope-2: %v", err)
	}
	creations = f.o.creationRequests()
	if len(creations) != 2 {
		t.Fatalf("creations after project model override = %d, want 2", len(creations))
	}
	m2, _ := creations[1]["model"].(map[string]any)
	if m2["providerID"] != "Workers" || m2["id"] != "project-model" {
		t.Fatalf("project model override = %v", creations[1]["model"])
	}

	// Removing the worker record restores the default "all projects" scope.
	doc.Workers = nil
	doc.Projects = []settings.Project{projects[0]}
	if err := f.sup.ApplyPlatform(doc); err != nil {
		t.Fatalf("ApplyPlatform no settings: %v", err)
	}
	if ids := f.sup.projectIDs(); len(ids) != 1 || ids[0] != "demo" {
		t.Fatalf("managed project ids without worker settings = %v, want [demo]", ids)
	}
}

func TestSupervisorMarkProcessedRecordsCoalescedReason(t *testing.T) {
	f := newFixture(t)
	b := issueCommentEvent("coalesced-1", 1)
	if err := f.sup.markProcessed(f.sup.processedID(b), "coalesced"); err != nil {
		t.Fatalf("markProcessed: %v", err)
	}
	lookup, ok := f.store.(interface {
		GetProcessedDelivery(string) (state.ProcessedDelivery, bool, error)
	})
	if !ok {
		t.Fatal("store lacks GetProcessedDelivery")
	}
	rec, found, err := lookup.GetProcessedDelivery("demo:coalesced-1")
	if err != nil || !found || rec.WorkerID != "worker-1" || rec.Reason != "coalesced" {
		t.Fatalf("processed marker = %+v found=%v err=%v", rec, found, err)
	}
}
