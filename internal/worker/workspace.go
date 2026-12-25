package worker

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const gitCommandTimeout = 5 * time.Minute

// workspaceManager prepares one git checkout per project for OpenCode
// sessions. Missing checkouts are cloned, existing checkouts are fetched. The
// Gitea credential is passed to git through environment configuration (never
// the remote URL or argv) and is redacted from errors and logs.
type workspaceManager struct {
	root string
	logf func(string, ...any)

	mu       sync.Mutex
	projects map[string]*workspaceState
	// wtMu serializes git worktree mutations on shared base repositories.
	wtMu sync.Mutex
}

type workspaceState struct {
	mu    sync.Mutex
	dir   string
	ready bool
}

func newWorkspaceManager(root string, logf func(string, ...any)) *workspaceManager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &workspaceManager{
		root:     strings.TrimSpace(root),
		logf:     logf,
		projects: map[string]*workspaceState{},
	}
}

func (w *workspaceManager) stateFor(projectID string) *workspaceState {
	w.mu.Lock()
	defer w.mu.Unlock()
	st := w.projects[projectID]
	if st == nil {
		st = &workspaceState{}
		w.projects[projectID] = st
	}
	return st
}

// resolveWorkspaceDirectory resolves the checkout directory for a project. It
// returns "" when workspace management is disabled for that project.
func resolveWorkspaceDirectory(p *ProjectConfig, root string) (string, error) {
	workdir := strings.TrimSpace(p.Workdir)
	if workdir != "" && filepath.IsAbs(workdir) {
		return filepath.Clean(workdir), nil
	}
	if strings.TrimSpace(root) == "" {
		if workdir != "" {
			return "", fmt.Errorf("project %q sets relative workdir %q but workspace_root is empty", p.ID, workdir)
		}
		return "", nil
	}
	if workdir == "" {
		workdir = p.ID
	}
	return filepath.Join(root, workdir), nil
}

// directory resolves the checkout directory for a project. It returns "" when
// workspace management is disabled for that project.
func (w *workspaceManager) directory(p *ProjectConfig) (string, error) {
	return resolveWorkspaceDirectory(p, w.root)
}

// Ensure returns the project's workspace directory, cloning or fetching it on
// first use. Subsequent calls reuse the already prepared checkout.
func (w *workspaceManager) Ensure(ctx context.Context, p *ProjectConfig) (string, error) {
	return w.ensure(ctx, p, false)
}

// Refresh forces a fetch (or clone) even if the checkout was already prepared
// during this process; it is used for startup and config hot-reload.
func (w *workspaceManager) Refresh(ctx context.Context, p *ProjectConfig) (string, error) {
	return w.ensure(ctx, p, true)
}

func (w *workspaceManager) ensure(ctx context.Context, p *ProjectConfig, refresh bool) (string, error) {
	dir, err := w.directory(p)
	if err != nil || dir == "" {
		return dir, err
	}
	st := w.stateFor(p.ID)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.ready && st.dir == dir && !refresh {
		return dir, nil
	}
	if refresh {
		st.ready = false
	}
	if err := w.prepare(ctx, p, dir); err != nil {
		st.dir = dir
		st.ready = false
		return "", err
	}
	st.dir = dir
	st.ready = true
	return dir, nil
}

func (w *workspaceManager) prepare(ctx context.Context, p *ProjectConfig, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		if _, err := w.git(ctx, dir, p, "fetch", "--prune", "origin"); err != nil {
			return fmt.Errorf("workspace fetch %s: %w", dir, err)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect workspace %s: %w", dir, err)
	}

	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) > 0 {
		return fmt.Errorf("workspace directory %s exists but is not a git checkout", dir)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect workspace %s: %w", dir, err)
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create workspace parent %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".clone-")
	if err != nil {
		return fmt.Errorf("create clone temp dir in %s: %w", parent, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmp)
		}
	}()
	if _, err := w.git(ctx, "", p, "clone", "--quiet", workspaceCloneURL(p), tmp); err != nil {
		return fmt.Errorf("workspace clone %s: %w", dir, err)
	}
	// A previous failed run may have left an empty directory behind; git could
	// not clone into it atomically, so remove it before activating the checkout.
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("activate workspace %s: %w", dir, err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return fmt.Errorf("activate workspace %s: %w", dir, err)
	}
	cleanup = false
	return nil
}

// EnsureWorktree prepares an isolated per-resource git worktree on branch and
// returns its absolute directory. A new branch forks from origin/<baseRef>
// unless a local branch or origin/<branch> already exists (for example an open
// pull request that receives follow-up commits). An existing worktree is
// reused as-is so retries keep working on the same modified files.
func (w *workspaceManager) EnsureWorktree(ctx context.Context, p *ProjectConfig, baseDir, branch, baseRef string) (string, error) {
	baseDir = strings.TrimSpace(baseDir)
	branch = strings.TrimSpace(branch)
	baseRef = strings.TrimSpace(baseRef)
	if baseDir == "" {
		return "", errors.New("workspace base directory is empty")
	}
	if branch == "" {
		return "", errors.New("worktree branch is empty")
	}
	if baseRef == "" {
		return "", errors.New("worktree base branch is empty")
	}
	root := w.root
	if root == "" {
		root = filepath.Dir(baseDir)
	}
	wtDir := filepath.Join(root, ".worktrees", p.ID, worktreeDirName(branch))
	w.wtMu.Lock()
	defer w.wtMu.Unlock()
	if _, err := os.Stat(wtDir); err == nil {
		if _, err := os.Stat(filepath.Join(wtDir, ".git")); err != nil {
			return "", fmt.Errorf("worktree path %s exists but is not a git worktree", wtDir)
		}
		return wtDir, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		return "", fmt.Errorf("create worktree parent %s: %w", filepath.Dir(wtDir), err)
	}
	localBranches, err := w.listRefs(ctx, baseDir, p, "refs/heads/")
	if err != nil {
		return "", err
	}
	remoteBranches, err := w.listRefs(ctx, baseDir, p, "refs/remotes/origin/")
	if err != nil {
		return "", err
	}
	var args []string
	switch {
	case localBranches[branch]:
		args = []string{"worktree", "add", wtDir, branch}
	case remoteBranches["origin/"+branch]:
		args = []string{"worktree", "add", "--track", "-b", branch, wtDir, "origin/" + branch}
	default:
		baseRemote := "origin/" + baseRef
		if !remoteBranches[baseRemote] {
			if _, err := w.git(ctx, baseDir, p, "fetch", "origin", baseRef); err != nil {
				return "", fmt.Errorf("fetch base branch %s: %w", baseRef, err)
			}
			if _, err := w.git(ctx, baseDir, p, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+baseRef); err != nil {
				return "", fmt.Errorf("base branch %s not found in origin: %w", baseRef, err)
			}
		}
		args = []string{"worktree", "add", "-b", branch, wtDir, baseRemote}
	}
	if _, err := w.git(ctx, baseDir, p, args...); err != nil {
		return "", fmt.Errorf("prepare worktree %s for branch %s: %w", wtDir, branch, err)
	}
	return wtDir, nil
}

func worktreeDirName(branch string) string {
	return strings.NewReplacer("/", "__", "\\", "_", ":", "_", " ", "_").Replace(branch)
}

func (w *workspaceManager) listRefs(ctx context.Context, dir string, p *ProjectConfig, prefix string) (map[string]bool, error) {
	out, err := w.git(ctx, dir, p, "for-each-ref", "--format=%(refname:short)", prefix)
	if err != nil {
		return nil, fmt.Errorf("list refs %s: %w", prefix, err)
	}
	refs := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			refs[line] = true
		}
	}
	return refs, nil
}

func workspaceCloneURL(p *ProjectConfig) string {
	base := strings.TrimRight(strings.TrimSpace(p.GiteaURL), "/")
	repo := strings.Trim(strings.TrimSpace(p.Repo), "/")
	return base + "/" + repo + ".git"
}

// git runs one git command with non-interactive settings and, when a token is
// available, an Authorization header supplied via GIT_CONFIG_* environment
// variables. Output is redacted before being included in errors.
func (w *workspaceManager) git(ctx context.Context, dir string, p *ProjectConfig, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()
	cmdArgs := args
	if dir != "" {
		cmdArgs = append([]string{"-C", dir}, args...)
	}
	cmd := exec.CommandContext(cmdCtx, "git", cmdArgs...)
	authorName := strings.TrimSpace(p.BotUsername)
	if authorName == "" {
		authorName = "forgeagent"
	}
	authorEmail := gitIdentityEmail(p, authorName)
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"GIT_AUTHOR_NAME="+authorName,
		"GIT_AUTHOR_EMAIL="+authorEmail,
		"GIT_COMMITTER_NAME="+authorName,
		"GIT_COMMITTER_EMAIL="+authorEmail,
	)
	token := workerGiteaToken(p)
	auth := ""
	if token != "" {
		user := strings.TrimSpace(p.BotUsername)
		if user == "" {
			user = "forgeagent"
		}
		auth = base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
		env = append(env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+auth,
		)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		text = redactGitOutput(text, token, auth)
		if text == "" {
			return "", err
		}
		if len(text) > 4000 {
			text = text[:4000] + "...(truncated)"
		}
		return "", fmt.Errorf("%v: %s", err, text)
	}
	return text, nil
}

func gitIdentityEmail(p *ProjectConfig, name string) string {
	host := "forgeagent.local"
	if u, err := url.Parse(strings.TrimSpace(p.GiteaURL)); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	return name + "@users.noreply." + host
}

func redactGitOutput(s, token, basicAuth string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, "***")
	}
	if basicAuth != "" {
		s = strings.ReplaceAll(s, basicAuth, "***")
	}
	return s
}
