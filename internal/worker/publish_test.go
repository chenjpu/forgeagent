package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/state"
)

// newPublishFixture builds a worker fixture with a real local bare "remote"
// (so git push/fetch work without network) and the fake Gitea REST API for
// repository metadata and pull request endpoints.
func newPublishFixture(t *testing.T, publishEnabled bool, extraProjectJSON string) (*fixture, string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	g := newFakeGitea(t, "o/r", "gitea-token", "botuser")
	o := newFakeOpenCode(t, "oc-password")

	bare := filepath.Join(t.TempDir(), "remote.git")
	seed := filepath.Join(t.TempDir(), "seed")
	runTestGit(t, t.TempDir(), "init", "--bare", "--initial-branch=main", bare)
	runTestGit(t, t.TempDir(), "init", "--initial-branch=main", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seed, "add", "README.md")
	runTestGit(t, seed, "commit", "-m", "seed")
	runTestGit(t, seed, "push", bare, "main")

	root := filepath.Join(t.TempDir(), "workspaces")
	base := filepath.Join(root, "demo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, root, "clone", "--quiet", bare, base)

	statePath := filepath.Join(t.TempDir(), "state", "worker-state.json")
	raw := fmt.Sprintf(`{
		"worker_id": "worker-1",
		"nats_url": "nats://127.0.0.1:4222",
		"state_file": %q,
		"workspace_root": %q,
		"opencode": {"url": %q, "password": "oc-password", "agent": "general", "wait_timeout": "5s"},
		"retry": {"max_attempts": 2, "backoff": "1ms"},
		"guardrails": {"disable": true},
		"projects": [{
			"id": "demo", "name": "Demo", "gitea_url": %q, "repo": "o/r",
			"token": "gitea-token", "bot_username": "botuser", "workdir": "",
			"tool_profile": "read_write",
			"publish": {"enabled": %t, "branch_prefix": "forgeagent/"},
			"triggers": {"mention_names": ["@agent"], "on_review_request": true}%s
		}]
	}`, statePath, root, o.server.URL, g.server.URL, publishEnabled, extraProjectJSON)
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
	return &fixture{t: t, g: g, o: o, store: store, sup: sup, statePath: statePath}, root, bare
}

func TestSupervisorPublishDisabledDoesNotPush(t *testing.T) {
	f, root, bare := newPublishFixture(t, false, "")
	ctx := context.Background()
	f.o.setOnPrompt(func(_ string, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "change.txt"), []byte("edited\n"), 0o644)
		}
	})
	f.g.seedIssue(11, gitea.Issue{Title: "Improve docs", Body: "Please update docs.", State: "open"})
	f.g.addHumanComment(11, "alice", "@agent update README")
	if err := f.sup.handle(ctx, issueCommentEvent("pub-off-1", 11)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if branches := runTestGit(t, bare, "branch", "--list", "forgeagent/issue-11"); strings.TrimSpace(branches) != "" {
		t.Fatalf("publish disabled but branch was pushed: %q", branches)
	}
	if f.g.pullAttempts() != 0 || len(f.g.openPullRequests()) != 0 {
		t.Fatalf("publish disabled but PR API was called: attempts=%d", f.g.pullAttempts())
	}
	comments := f.g.commentsFor(11)
	if len(comments) != 2 {
		t.Fatalf("comments = %d, want 2", len(comments))
	}
	if strings.Contains(comments[1].Body, "[ForgeAgent] 已推送分支") {
		t.Fatalf("publish disabled but reply mentions a branch: %q", comments[1].Body)
	}
	// The edit stays in the shared workspace, uncommitted.
	if _, err := os.Stat(filepath.Join(root, "demo", "change.txt")); err != nil {
		t.Fatalf("expected uncommitted edit in base workspace: %v", err)
	}
}

func TestSupervisorPublishFlowIdempotentRetryAndFollowUp(t *testing.T) {
	f, root, bare := newPublishFixture(t, true, "")
	ctx := context.Background()
	f.o.setOnPrompt(func(_ string, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "fix.txt"), []byte("fixed\n"), 0o644)
		}
	})
	f.g.seedIssue(21, gitea.Issue{Title: "Fix widget", Body: "The widget is broken.", State: "open"})
	f.g.addHumanComment(21, "alice", "@agent please fix it")

	// First attempt: push succeeds, PR creation fails -> pending kept and the
	// processing placeholder is edited to a failure notice (no reply/publish suffix).
	f.g.failNextPRCreates(1)
	if err := f.sup.handle(ctx, issueCommentEvent("pub-1", 21)); err == nil {
		t.Fatal("expected error when PR creation fails")
	}
	if comments := f.g.commentsFor(21); len(comments) != 2 ||
		!strings.Contains(comments[1].Body, "处理失败") || strings.Contains(comments[1].Body, "已推送分支") {
		t.Fatalf("failed publish placeholder state: %+v", comments)
	}
	if f.processed("demo:pub-1") || f.pendingCount() != 1 {
		t.Fatalf("failed publish should stay pending: processed=%v pending=%d", f.processed("demo:pub-1"), f.pendingCount())
	}
	if commits := strings.TrimSpace(runTestGit(t, bare, "rev-list", "--count", "main..forgeagent/issue-21")); commits != "1" {
		t.Fatalf("pushed branch commits = %q, want 1", commits)
	}

	// Retry the same delivery: the existing commit/branch is reused and the PR
	// is created once; no duplicate commit or comment.
	if err := f.sup.handle(ctx, issueCommentEvent("pub-1", 21)); err != nil {
		t.Fatalf("retry handle: %v", err)
	}
	if commits := strings.TrimSpace(runTestGit(t, bare, "rev-list", "--count", "main..forgeagent/issue-21")); commits != "1" {
		t.Fatalf("commits after retry = %q, want 1", commits)
	}
	if got := runTestGit(t, bare, "log", "-1", "--format=%B%n%an", "forgeagent/issue-21"); !strings.Contains(got, "forgeagent: update issue #21 - Fix widget") || !strings.Contains(got, "Virtual-Employee: worker-1") || !strings.Contains(got, "botuser") {
		t.Fatalf("unexpected commit metadata: %q", got)
	}
	prs := f.g.openPullRequests()
	if len(prs) != 1 {
		t.Fatalf("open PRs = %d, want 1", len(prs))
	}
	pr := prs[0]
	if pr.Head.Ref != "forgeagent/issue-21" || pr.Base.Ref != "main" {
		t.Fatalf("PR head/base = %s -> %s", pr.Head.Ref, pr.Base.Ref)
	}
	if !strings.HasPrefix(pr.Title, "forgeagent: Fix widget") || !strings.Contains(pr.Title, "[worker-1]") ||
		!strings.Contains(pr.Body, "Refs #21") || !strings.Contains(pr.Body, "Event delivery: `pub-1`") ||
		!strings.Contains(pr.Body, "Virtual employee: `worker-1`") {
		t.Fatalf("unexpected PR title/body: %q\n%s", pr.Title, pr.Body)
	}
	if strings.Contains(pr.Body, "gitea-token") {
		t.Fatalf("PR body leaked token: %s", pr.Body)
	}
	comments := f.g.commentsFor(21)
	if len(comments) != 2 {
		t.Fatalf("comments = %d, want 2", len(comments))
	}
	reply := comments[1].Body
	if !strings.Contains(reply, "[ForgeAgent] 已推送分支 `forgeagent/issue-21`") || !strings.Contains(reply, "/pulls/101") {
		t.Fatalf("reply missing publish suffix: %q", reply)
	}
	if !strings.HasPrefix(reply, "> 🤖 虚拟员工：`worker-1`\n\n") || !strings.Contains(reply, "worker_id=worker-1 -->") {
		t.Fatalf("reply missing virtual employee attribution: %q", reply)
	}
	rec, _ := f.resource("gitea/demo/issue/21")
	if rec.Branch != "forgeagent/issue-21" || rec.PullRequestURL == "" || !f.processed("demo:pub-1") || f.pendingCount() != 0 {
		t.Fatalf("state after publish = %+v processed=%v pending=%d", rec, f.processed("demo:pub-1"), f.pendingCount())
	}
	// The worktree is clean after the commit and the base config never holds
	// the credential.
	wtDir := filepath.Join(root, ".worktrees", "demo", "forgeagent__issue-21")
	if status := strings.TrimSpace(runTestGit(t, wtDir, "status", "--porcelain")); status != "" {
		t.Fatalf("worktree not clean after publish: %q", status)
	}
	cfgData, err := os.ReadFile(filepath.Join(root, "demo", ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgData), "gitea-token") || strings.Contains(string(cfgData), "Authorization") {
		t.Fatalf("credential leaked into .git/config:\n%s", cfgData)
	}

	// A follow-up turn adds a commit to the same branch and reuses the open PR.
	attemptsBefore := f.g.pullAttempts()
	f.o.setOnPrompt(func(_ string, dir string) {
		if dir != "" {
			_ = os.WriteFile(filepath.Join(dir, "fix2.txt"), []byte("more\n"), 0o644)
		}
	})
	f.g.addHumanComment(21, "alice", "@agent please tweak it")
	if err := f.sup.handle(ctx, issueCommentEvent("pub-2", 21)); err != nil {
		t.Fatalf("follow-up handle: %v", err)
	}
	if commits := strings.TrimSpace(runTestGit(t, bare, "rev-list", "--count", "main..forgeagent/issue-21")); commits != "2" {
		t.Fatalf("commits after follow-up = %q, want 2", commits)
	}
	if f.g.pullAttempts() != attemptsBefore {
		t.Fatalf("follow-up should reuse the existing PR (create attempts %d -> %d)", attemptsBefore, f.g.pullAttempts())
	}
	if len(f.g.openPullRequests()) != 1 {
		t.Fatalf("open PRs after follow-up = %d, want 1", len(f.g.openPullRequests()))
	}
	comments = f.g.commentsFor(21)
	if len(comments) != 4 || !strings.Contains(comments[3].Body, "/pulls/101") {
		t.Fatalf("follow-up reply = %+v", comments)
	}
}

func TestSupervisorPublishNoChangesSkipsPR(t *testing.T) {
	f, _, bare := newPublishFixture(t, true, "")
	ctx := context.Background()
	// Agent makes no edits.
	f.g.seedIssue(22, gitea.Issue{Title: "Just answer", Body: "Explain the code.", State: "open"})
	f.g.addHumanComment(22, "alice", "@agent explain")
	if err := f.sup.handle(ctx, issueCommentEvent("pub-noop-1", 22)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if branches := strings.TrimSpace(runTestGit(t, bare, "branch", "--list", "forgeagent/issue-22")); branches != "" {
		t.Fatalf("unexpected branch pushed: %q", branches)
	}
	if f.g.pullAttempts() != 0 || len(f.g.openPullRequests()) != 0 {
		t.Fatalf("no changes should not call PR API: attempts=%d", f.g.pullAttempts())
	}
	comments := f.g.commentsFor(22)
	if len(comments) != 2 || strings.Contains(comments[1].Body, "[ForgeAgent] 已推送分支") {
		t.Fatalf("unexpected reply: %+v", comments)
	}
}

func TestSupervisorPublishPRFollowUpTargetsHeadBranch(t *testing.T) {
	f, root, bare := newPublishFixture(t, true, "")
	ctx := context.Background()
	// Create a feature branch in the local bare remote and clone it into the
	// base workspace on next fetch.
	seed := filepath.Join(t.TempDir(), "seed-feature")
	runTestGit(t, t.TempDir(), "clone", "--quiet", bare, seed)
	runTestGit(t, seed, "checkout", "-b", "feature/foo")
	if err := os.WriteFile(filepath.Join(seed, "feature.txt"), []byte("from feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seed, "add", "feature.txt")
	runTestGit(t, seed, "commit", "-m", "feature work")
	runTestGit(t, seed, "push", "origin", "feature/foo")
	// Refresh the base workspace so origin/feature/foo exists locally.
	if _, err := f.sup.workspace.Refresh(ctx, &f.sup.cfg.Projects[0]); err != nil {
		t.Fatalf("refresh base workspace: %v", err)
	}

	f.o.setOnPrompt(func(_ string, dir string) {
		if _, err := os.Stat(filepath.Join(dir, "feature.txt")); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "feature-fix.txt"), []byte("fix\n"), 0o644)
		}
	})
	f.g.seedIssue(8, gitea.Issue{Title: "Improve feature", Body: "PR body", State: "open"})
	f.g.seedPR(8, gitea.PullRequest{
		Number: 8, Title: "Improve feature", State: "open",
		RequestedReviewers: []gitea.User{{Login: "botuser"}},
	})
	pr := f.g.prs[8]
	pr.Head.Ref = "feature/foo"
	pr.Base.Ref = "main"
	b := eventEvent(event.DomainPR, "review_request", "review_requested")
	b.Number = 8
	b.Delivery = "pub-pr-1"
	b.Actor = "alice"
	if err := f.sup.handle(ctx, b); err != nil {
		t.Fatalf("handle PR review request: %v", err)
	}
	wtDir := filepath.Join(root, ".worktrees", "demo", "forgeagent__pr-8")
	if _, err := os.Stat(filepath.Join(wtDir, "feature.txt")); err != nil {
		t.Fatalf("worktree should be based on PR head branch: %v", err)
	}
	prs := f.g.openPullRequests()
	if len(prs) != 1 {
		t.Fatalf("open PRs = %d, want 1", len(prs))
	}
	if prs[0].Head.Ref != "forgeagent/pr-8" || prs[0].Base.Ref != "feature/foo" {
		t.Fatalf("follow-up PR head/base = %s -> %s, want forgeagent/pr-8 -> feature/foo", prs[0].Head.Ref, prs[0].Base.Ref)
	}
	if branches := strings.TrimSpace(runTestGit(t, bare, "branch", "--list", "forgeagent/pr-8")); branches == "" {
		t.Fatal("follow-up branch was not pushed to remote")
	}
	comments := f.g.commentsFor(8)
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "/pulls/101") {
		t.Fatalf("PR follow-up reply = %+v", comments)
	}
}
