package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/chenjpu/forgeagent/internal/settings"
)

func guideTestProject(giteaURL string) settings.Project {
	return settings.Project{
		ID: "demo", Name: "Demo Project", GiteaURL: giteaURL, Repo: "o/r",
		Token: "operator-secret-xyz", BotToken: "bot-secret-abc", WebhookSecret: "hook-secret-def",
		BotUsername: "opencode",
		Triggers: settings.Triggers{
			MentionNames:  []string{"@agent"},
			SlashCommands: []string{"/agent"},
			Labels:        []string{"ai-assist", "needs-ai"},
			LabelPrompts:  map[string]string{"ai-assist": "secret prompt should not render"},
			OnAssign:      true,
		},
		Publish: settings.PublishConfig{Enabled: true, BranchPrefix: "bot/"},
		Workflow: &settings.WorkflowConfig{
			Enabled: true,
			Design: &settings.DesignWorkflowConfig{
				InProgressLabel: "wf/designing",
				ReviewLabel:     "wf/design-review",
				ApprovedLabel:   "wf/design-approved",
				StartCommands:   []string{"start-design-x", "开始设计-x"},
				ConfirmCommands: []string{"confirm-design-x", "确认设计-x"},
				Prompt:          "secret design prompt should not render",
			},
			Implementation: &settings.ImplementationWorkflowConfig{
				Enabled: true, ClaimLabel: "wf/implementing",
			},
			PR: &settings.PRWorkflowConfig{
				ReviewLabel:      "wf/human-review",
				AutoMerge:        true,
				AutoMergeDelay:   "2m",
				MergeMethod:      "squash",
				MergeCommands:    []string{"lgtm", "/ship"},
				DefaultReviewers: []string{"alice"},
				HighRiskPaths:    []string{"internal/auth/", "migrations/"},
				Cleanup:          true,
			},
		},
	}
}

func TestBuildWorkflowGuideIssueBody(t *testing.T) {
	p := guideTestProject("https://git.example")
	title, body, err := buildWorkflowGuideIssueBody(p, nil)
	if err != nil {
		t.Fatalf("build guide: %v", err)
	}
	if title != "[ForgeAgent] 研发流程与指令指南（demo）" {
		t.Fatalf("title = %q", title)
	}
	for _, want := range []string{
		"<!-- forgeagent:workflow-guide project=demo template=v2-",
		"Demo Project", "@opencode", "@agent", "/agent", "ai-assist", "needs-ai",
		"`start-design-x`", "`开始设计-x`", "`confirm-design-x`", "`确认设计-x`",
		"`wf/designing`", "`wf/design-review`", "`wf/design-approved`",
		"`wf/implementing`", "`wf/human-review`", "`lgtm`", "`/ship`",
		"`internal/auth/`", "`migrations/`", "`alice`", "`bot/`",
		"自动合并", "冷静期 `2m`", "squash", "已启用",
		"**图例：👤 需要人参与 · 🤖 ForgeAgent 自动完成**",
		"阶段 1 · Issue 设计", "阶段 2 · 实现与 PR", "阶段 3 · 评审、合并与收尾",
		"👤 ③ 设计审核", "👤 ⑥ 代码审核", "明确指定审核人", "CI 检测通过",
		"CI --> H", "否：无评审标签且非高风险",
		"合并条件均满足", "classDef human", "classDef bot", "pr.default_reviewers",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("guide body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "{{") || strings.Contains(body, "}}") {
		t.Fatalf("guide body contains unrendered placeholder:\n%s", body)
	}
	for _, secret := range []string{
		"operator-secret-xyz", "bot-secret-abc", "hook-secret-def",
		"secret prompt should not render", "secret design prompt should not render",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("guide body leaked %q:\n%s", secret, body)
		}
	}
}

func TestBuildWorkflowGuideIssueBodyUsesConfiguredTemplate(t *testing.T) {
	p := guideTestProject("https://git.example")
	custom := "# 自定义指南 {{.project_id}}\n\n{{.start_commands}}\n\n{{.confirm_commands}}\n"
	tpl := &settings.WorkflowKitTemplatesConfig{WorkflowGuideMD: custom}
	if err := validateWorkflowKitTemplatesConfig(tpl); err != nil {
		t.Fatalf("validate guide template: %v", err)
	}
	_, body, err := buildWorkflowGuideIssueBody(p, tpl)
	if err != nil {
		t.Fatalf("build custom guide: %v", err)
	}
	version := effectiveWorkflowGuideTemplateVersion(custom)
	for _, want := range []string{
		"<!-- forgeagent:workflow-guide project=demo template=" + version + " -->",
		"# 自定义指南 demo",
		"`start-design-x`", "`confirm-design-x`",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("custom guide missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "{{") || strings.Contains(body, "}}") {
		t.Fatalf("custom guide has unrendered placeholder:\n%s", body)
	}
	bad := &settings.WorkflowKitTemplatesConfig{WorkflowGuideMD: "{{.missing_field}}"}
	if err := validateWorkflowKitTemplatesConfig(bad); err == nil {
		t.Fatal("invalid guide template should fail validation")
	}
}

func TestWorkflowGuideMarkerPrefixMatchesPriorTemplateVersions(t *testing.T) {
	prefix := workflowGuideMarkerPrefix("demo")
	for _, body := range []string{
		"<!-- forgeagent:workflow-guide project=demo template=v1 -->\n",
		"<!-- forgeagent:workflow-guide project=demo template=v2 -->\n",
	} {
		if !strings.Contains(body, prefix) {
			t.Fatalf("prefix %q should match %q", prefix, body)
		}
	}
	for _, body := range []string{
		"<!-- forgeagent:workflow-guide project=demo2 template=v2 -->\n",
		"<!-- forgeagent:workflow-guide project=other template=v2 -->\n",
	} {
		if strings.Contains(body, prefix) {
			t.Fatalf("prefix %q must not match %q", prefix, body)
		}
	}
}

type guideFakeGitea struct {
	mu          sync.Mutex
	nextNumber  int
	issues      map[int]*giteaIssueJSON
	createCount int
	editCount   int
	pinCount    int
	lockCount   int
	pinAllowed  bool
	lockFail    bool
}

type giteaIssueJSON struct {
	ID       int64  `json:"id"`
	Number   int    `json:"number"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	State    string `json:"state"`
	HTMLURL  string `json:"html_url"`
	PinOrder int64  `json:"pin_order"`
	IsLocked bool   `json:"is_locked"`
}

func newGuideFakeGitea(t *testing.T) (*guideFakeGitea, *httptest.Server) {
	t.Helper()
	f := &guideFakeGitea{nextNumber: 77, issues: map[int]*giteaIssueJSON{}, pinAllowed: true}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues":
			out := make([]*giteaIssueJSON, 0, len(f.issues))
			for _, issue := range f.issues {
				if issue.State == "closed" {
					continue
				}
				out = append(out, issue)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/o/r/issues":
			var in struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.createCount++
			n := f.nextNumber
			f.nextNumber++
			issue := &giteaIssueJSON{
				ID: int64(n), Number: n, Title: in.Title, Body: in.Body, State: "open",
				HTMLURL: "https://git.example/o/r/issues/" + itoa(n),
			}
			f.issues[n] = issue
			_ = json.NewEncoder(w).Encode(issue)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/repos/o/r/issues/"):
			var in struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			n := pathIssueNumber(r.URL.Path)
			if issue := f.issues[n]; issue != nil {
				f.editCount++
				issue.Body = in.Body
				_ = json.NewEncoder(w).Encode(issue)
				return
			}
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/issues/pinned":
			out := make([]*giteaIssueJSON, 0)
			for _, issue := range f.issues {
				if issue.PinOrder > 0 {
					out = append(out, issue)
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/o/r/new_pin_allowed":
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": f.pinAllowed, "pull_requests": false})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pin"):
			n := pathIssueNumber(strings.TrimSuffix(r.URL.Path, "/pin"))
			if issue := f.issues[n]; issue != nil {
				f.pinCount++
				issue.PinOrder = 1
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.NotFound(w, r)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/lock"):
			n := pathIssueNumber(strings.TrimSuffix(r.URL.Path, "/lock"))
			issue := f.issues[n]
			if issue == nil {
				http.NotFound(w, r)
				return
			}
			var in struct {
				LockReason string `json:"lock_reason"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if f.lockFail {
				http.Error(w, "lock failed", http.StatusInternalServerError)
				return
			}
			if in.LockReason != "resolved" {
				http.Error(w, "bad lock reason", http.StatusBadRequest)
				return
			}
			f.lockCount++
			issue.IsLocked = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func pathIssueNumber(path string) int {
	idx := strings.Index(path, "/issues/")
	if idx < 0 {
		return 0
	}
	rest := path[idx+len("/issues/"):]
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rest = rest[:slash]
	}
	n := 0
	if rest == "" {
		return 0
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func TestSyncWorkflowGuideIssueCreatesUpdatesAndPins(t *testing.T) {
	fake, giteaSrv := newGuideFakeGitea(t)
	p := guideTestProject(giteaSrv.URL)
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{p}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	auth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")

	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/SyncWorkflowGuideIssue", auth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SyncWorkflowGuideIssue = %d %s", resp.StatusCode, body)
	}
	var out struct {
		ProjectID   string `json:"projectId"`
		IssueNumber int    `json:"issueNumber"`
		IssueURL    string `json:"issueUrl"`
		Created     bool   `json:"created"`
		Updated     bool   `json:"updated"`
		Pinned      bool   `json:"pinned"`
		Locked      bool   `json:"locked"`
		Warning     string `json:"warning"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.ProjectID != "demo" || out.IssueNumber != 77 || !out.Created || out.Updated || !out.Pinned || !out.Locked ||
		out.Warning != "" || !strings.Contains(out.IssueURL, "/issues/77") {
		t.Fatalf("first sync response = %+v body=%s", out, body)
	}
	fake.mu.Lock()
	issue := fake.issues[77]
	if fake.createCount != 1 || fake.pinCount != 1 || fake.lockCount != 1 || issue == nil || !issue.IsLocked ||
		!strings.Contains(issue.Body, "<!-- forgeagent:workflow-guide project=demo template=v2-") ||
		!strings.Contains(issue.Body, "`start-design-x`") {
		fake.mu.Unlock()
		t.Fatalf("created issue = %+v fake=%+v", issue, fake)
	}
	fake.mu.Unlock()

	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/SyncWorkflowGuideIssue", auth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second sync = %d %s", resp.StatusCode, body)
	}
	out.Created, out.Updated, out.Pinned, out.Locked, out.Warning = false, false, false, false, ""
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Created || out.Updated || !out.Pinned || !out.Locked {
		t.Fatalf("second sync should be idempotent: %+v body=%s", out, body)
	}
	fake.mu.Lock()
	if fake.createCount != 1 || fake.editCount != 0 || fake.pinCount != 1 || fake.lockCount != 1 {
		fake.mu.Unlock()
		t.Fatalf("unexpected calls after idempotent sync: %+v", fake)
	}
	fake.mu.Unlock()

	mem.mu.Lock()
	mem.doc.Projects[0].Workflow.Design.StartCommands = []string{"start-design-y"}
	mem.mu.Unlock()
	resp, body = rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/SyncWorkflowGuideIssue", auth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("third sync = %d %s", resp.StatusCode, body)
	}
	out.Created, out.Updated, out.Pinned, out.Locked, out.Warning = false, false, false, false, ""
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Created || !out.Updated || !out.Pinned || !out.Locked {
		t.Fatalf("third sync should update existing issue: %+v body=%s", out, body)
	}
	fake.mu.Lock()
	if fake.createCount != 1 || fake.editCount != 1 || fake.lockCount != 1 || !fake.issues[77].IsLocked ||
		!strings.Contains(fake.issues[77].Body, "`start-design-y`") {
		fake.mu.Unlock()
		t.Fatalf("issue not updated in place: %+v", fake)
	}
	fake.mu.Unlock()
}

func TestSyncWorkflowGuideIssuePinNotAllowedDegradesWithWarning(t *testing.T) {
	fake, giteaSrv := newGuideFakeGitea(t)
	fake.pinAllowed = false
	p := guideTestProject(giteaSrv.URL)
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{p}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	auth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/SyncWorkflowGuideIssue", auth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SyncWorkflowGuideIssue = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), `"pinned":true`) || strings.Contains(string(body), `"locked":false`) ||
		!strings.Contains(string(body), "does not allow new issue pins") {
		t.Fatalf("expected unpinned warning with locked issue, got %s", body)
	}
	fake.mu.Lock()
	if fake.createCount != 1 || fake.pinCount != 0 || fake.lockCount != 1 {
		fake.mu.Unlock()
		t.Fatalf("unexpected fake counts: %+v", fake)
	}
	fake.mu.Unlock()
}

func TestSyncWorkflowGuideIssueLockFailureDegradesWithWarning(t *testing.T) {
	fake, giteaSrv := newGuideFakeGitea(t)
	fake.lockFail = true
	p := guideTestProject(giteaSrv.URL)
	mem := newMemBackend()
	mem.doc = settings.Document{Revision: 1, Projects: []settings.Project{p}}
	cfg, err := ParseConfig([]byte(`{"admin_user":"admin","admin_password":"test-password","nats_url":"nats://nats.example:4222"}`))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg, mem, &fakePublisher{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	auth := "Bearer " + loginTestUser(t, ts.URL, "admin", "test-password")
	resp, body := rpcCall(t, ts.URL, "/forgeagent.v1.ProjectService/SyncWorkflowGuideIssue", auth, map[string]any{"projectId": "demo"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SyncWorkflowGuideIssue = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), `"locked":true`) || !strings.Contains(string(body), "locking failed") {
		t.Fatalf("expected lock warning, got %s", body)
	}
	if !strings.Contains(string(body), `"pinned":true`) {
		t.Fatalf("lock failure must not block pinning: %s", body)
	}
	fake.mu.Lock()
	if fake.createCount != 1 || fake.pinCount != 1 || fake.lockCount != 0 {
		fake.mu.Unlock()
		t.Fatalf("unexpected fake counts: %+v", fake)
	}
	fake.mu.Unlock()
}
