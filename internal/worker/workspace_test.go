package worker

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceDirectoryResolution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspaces")
	w := newWorkspaceManager(root, nil)

	dir, err := w.directory(&ProjectConfig{ID: "demo"})
	if err != nil || dir != filepath.Join(root, "demo") {
		t.Fatalf("default dir = %q, %v", dir, err)
	}
	dir, err = w.directory(&ProjectConfig{ID: "demo", Workdir: "team/repo"})
	if err != nil || dir != filepath.Join(root, "team", "repo") {
		t.Fatalf("relative dir = %q, %v", dir, err)
	}
	abs := filepath.Join(t.TempDir(), "existing")
	dir, err = w.directory(&ProjectConfig{ID: "demo", Workdir: abs})
	if err != nil || dir != abs {
		t.Fatalf("absolute dir = %q, %v", dir, err)
	}

	disabled := newWorkspaceManager("", nil)
	if dir, err := disabled.directory(&ProjectConfig{ID: "demo"}); err != nil || dir != "" {
		t.Fatalf("disabled dir = %q, %v", dir, err)
	}
	if _, err := disabled.directory(&ProjectConfig{ID: "demo", Workdir: "rel"}); err == nil {
		t.Fatal("expected relative workdir without workspace_root to fail")
	}
	if dir, err := disabled.directory(&ProjectConfig{ID: "demo", Workdir: abs}); err != nil || dir != abs {
		t.Fatalf("absolute dir without workspace_root = %q, %v", dir, err)
	}
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func fileURL(p string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String()
}

func TestWorkspaceCloneAndRefreshWithRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	tmp := t.TempDir()
	remoteRoot := filepath.Join(tmp, "remote")
	bare := filepath.Join(remoteRoot, "owner", "repo.git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, tmp, "init", "--bare", "--initial-branch=main", bare)

	work := filepath.Join(tmp, "seed")
	runTestGit(t, tmp, "init", "--initial-branch=main", work)
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, work, "add", "README.md")
	runTestGit(t, work, "commit", "-m", "first")
	runTestGit(t, work, "push", bare, "main")

	root := filepath.Join(tmp, "workspaces")
	m := newWorkspaceManager(root, t.Logf)
	p := &ProjectConfig{
		ID: "demo", GiteaURL: fileURL(remoteRoot), Repo: "owner/repo",
		BotUsername: "botuser", BotToken: "secret-token-value", Workdir: "custom",
	}
	ctx := context.Background()
	dir, err := m.Refresh(ctx, p)
	if err != nil {
		t.Fatalf("Refresh clone: %v", err)
	}
	if want := filepath.Join(root, "custom"); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
	data, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil || strings.TrimSpace(string(data)) != "first" {
		t.Fatalf("cloned file = %q, %v", data, err)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "secret-token-value") || strings.Contains(string(cfg), "Authorization") {
		t.Fatalf("credential leaked into .git/config:\n%s", cfg)
	}

	// A second push is picked up by Refresh (fetch), while Ensure reuses the
	// prepared checkout without fetching.
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, work, "commit", "-am", "second")
	runTestGit(t, work, "push", bare, "main")
	if _, err := m.Refresh(ctx, p); err != nil {
		t.Fatalf("Refresh fetch: %v", err)
	}
	if got := runTestGit(t, dir, "log", "-1", "--format=%s", "origin/main"); got != "second" {
		t.Fatalf("origin/main subject = %q, want second", got)
	}

	// A non-git directory is never overwritten.
	badRoot := filepath.Join(tmp, "bad")
	badDir := filepath.Join(badRoot, "demo")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := newWorkspaceManager(badRoot, nil)
	if _, err := bad.Refresh(ctx, &ProjectConfig{ID: "demo", GiteaURL: fileURL(remoteRoot), Repo: "owner/repo", BotToken: "t"}); err == nil || !strings.Contains(err.Error(), "not a git checkout") {
		t.Fatalf("non-git dir error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(badDir, "keep.txt")); err != nil {
		t.Fatalf("non-git directory content was modified: %v", err)
	}
}

func TestRedactGitOutput(t *testing.T) {
	out := redactGitOutput("fatal: auth failed for token tok-123 header "+"dXNlcjp0b2s=", "tok-123", "dXNlcjp0b2s=")
	if strings.Contains(out, "tok-123") || strings.Contains(out, "dXNlcjp0b2s=") {
		t.Fatalf("secrets not redacted: %q", out)
	}
}
