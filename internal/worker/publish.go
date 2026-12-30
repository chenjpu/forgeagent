package worker

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
)

// publishContext describes the per-resource worktree/branch prepared for an
// optional commit + push + pull-request workflow.
type publishContext struct {
	Worktree   string
	Branch     string
	BaseBranch string
	// Closeout marks a post-merge docs cleanup PR: it is opened without the
	// human-review label/reviewers so it can follow the auto-merge path.
	Closeout bool
	// CloseIssue makes the PR body use Closes #N even when no explicit owner
	// is set (for example AI project onboarding PRs).
	CloseIssue bool
	// Owner is the explicitly assigned Issue owner for AI-claimed
	// implementation PRs; it becomes the PR assignee.
	Owner string
	// DesignRound/DesignCommentID link the approved design in the PR body.
	DesignRound     int
	DesignCommentID int64
}

type publishResult struct {
	Branch             string
	PullRequestURL     string
	PullRequestNumber  int
	Committed          bool
	Pushed             bool
	PullRequestCreated bool
}

// prepareSessionWorkspace resolves the directory an OpenCode session runs in.
// With publish disabled this is the shared project workspace checkout. With
// publish enabled each resource gets an isolated git worktree on a
// deterministic branch, so concurrent issues/PRs never edit the same files.
func (s *Supervisor) prepareSessionWorkspace(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, wf *workflowDecision) (string, *publishContext, error) {
	baseDir, err := s.workspace.Ensure(ctx, project)
	if err != nil {
		return "", nil, fmt.Errorf("prepare project workspace: %w", err)
	}
	closeout := wf != nil && wf.Action == "pr_post_merge_cleanup"
	if !project.Publish.Enabled {
		if closeout {
			return "", nil, errors.New("post_merge_prompt requires publish.enabled")
		}
		return baseDir, nil, nil
	}
	if baseDir == "" {
		return "", nil, fmt.Errorf("project %q: publish.enabled requires a workspace checkout", project.ID)
	}
	if closeout {
		baseBranch := strings.TrimSpace(project.Publish.BaseBranch)
		if baseBranch == "" {
			repo, err := gc.GetRepository(ctx)
			if err != nil {
				return "", nil, fmt.Errorf("fetch repository info: %w", err)
			}
			baseBranch = strings.TrimSpace(repo.DefaultBranch)
			if baseBranch == "" {
				return "", nil, errors.New("repository has no default branch")
			}
		}
		prefix := strings.TrimSpace(project.Publish.BranchPrefix)
		if prefix == "" {
			prefix = settings.DefaultBranchPrefix
		}
		branch := prefix + "closeout-" + strconv.Itoa(b.Number)
		dir, err := s.workspace.EnsureWorktree(ctx, project, baseDir, branch, baseBranch)
		if err != nil {
			return "", nil, fmt.Errorf("prepare cleanup worktree: %w", err)
		}
		return dir, &publishContext{Worktree: dir, Branch: branch, BaseBranch: baseBranch, Closeout: true}, nil
	}
	baseBranch := strings.TrimSpace(project.Publish.BaseBranch)
	workflowPR := workflowEnabled(project) && b.Domain == event.DomainPR && res.pr != nil && strings.TrimSpace(res.pr.Head.Ref) != ""
	if workflowPR {
		// Workflow PR repair edits the existing PR head branch in place; the
		// worktree tracks origin/<head.ref> and publish reuses the current PR.
		baseBranch = strings.TrimSpace(res.pr.Base.Ref)
		if baseBranch == "" {
			baseBranch = strings.TrimSpace(res.pr.Head.Ref)
		}
	} else if baseBranch == "" {
		if b.Domain == event.DomainPR && res.pr != nil && strings.TrimSpace(res.pr.Head.Ref) != "" {
			baseBranch = strings.TrimSpace(res.pr.Head.Ref)
		} else {
			repo, err := gc.GetRepository(ctx)
			if err != nil {
				return "", nil, fmt.Errorf("fetch repository info: %w", err)
			}
			baseBranch = strings.TrimSpace(repo.DefaultBranch)
			if baseBranch == "" {
				return "", nil, errors.New("repository has no default branch")
			}
		}
	}
	prefix := strings.TrimSpace(project.Publish.BranchPrefix)
	if prefix == "" {
		prefix = settings.DefaultBranchPrefix
	}
	branch := implementationBranchName(project, b)
	if workflowPR {
		branch = strings.TrimSpace(res.pr.Head.Ref)
	}
	dir, err := s.workspace.EnsureWorktree(ctx, project, baseDir, branch, baseBranch)
	if err != nil {
		return "", nil, fmt.Errorf("prepare resource worktree: %w", err)
	}
	pc := &publishContext{Worktree: dir, Branch: branch, BaseBranch: baseBranch}
	if wf != nil && wf.Action == "issue_implement" {
		pc.Owner = strings.TrimSpace(wf.ImplementationOwner)
		pc.DesignRound = wf.Round
		pc.DesignCommentID = wf.DesignCommentID
	}
	if wf != nil && wf.Action == "issue_onboarding" {
		pc.CloseIssue = true
	}
	return dir, pc, nil
}

// publishChanges commits workspace modifications, pushes the resource branch
// and finds or creates the pull request. Every step is idempotent: a retry
// reuses the clean worktree / existing branch / existing open PR instead of
// duplicating commits or PRs.
func (s *Supervisor) publishChanges(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, pc *publishContext, reply string) (publishResult, error) {
	status, err := s.workspace.git(ctx, pc.Worktree, project, "status", "--porcelain")
	if err != nil {
		return publishResult{}, fmt.Errorf("workspace status: %w", err)
	}
	committed := false
	if strings.TrimSpace(status) != "" {
		if _, err := s.workspace.git(ctx, pc.Worktree, project, "add", "-A"); err != nil {
			return publishResult{}, fmt.Errorf("git add: %w", err)
		}
		if _, err := s.workspace.git(ctx, pc.Worktree, project, "commit", "-m", publishCommitMessage(b, res, s.cfg.WorkerID)); err != nil {
			return publishResult{}, fmt.Errorf("git commit: %w", err)
		}
		committed = true
	}
	remoteRefs, err := s.workspace.listRefs(ctx, pc.Worktree, project, "refs/remotes/origin/")
	if err != nil {
		return publishResult{}, fmt.Errorf("list remote refs: %w", err)
	}
	remoteBranch := "origin/" + pc.Branch
	compareRef := "origin/" + pc.BaseBranch
	if remoteRefs[remoteBranch] {
		compareRef = remoteBranch
	} else if !remoteRefs[compareRef] {
		if _, err := s.workspace.git(ctx, pc.Worktree, project, "fetch", "origin", pc.BaseBranch); err != nil {
			return publishResult{}, fmt.Errorf("fetch base branch %s: %w", pc.BaseBranch, err)
		}
	}
	out, err := s.workspace.git(ctx, pc.Worktree, project, "rev-list", "--count", compareRef+"..HEAD")
	if err != nil {
		return publishResult{}, fmt.Errorf("count commits ahead of %s: %w", compareRef, err)
	}
	ahead, _ := strconv.Atoi(strings.TrimSpace(out))
	pushed := false
	if ahead > 0 {
		if _, err := s.workspace.git(ctx, pc.Worktree, project, "push", "-u", "origin", pc.Branch); err != nil {
			return publishResult{}, fmt.Errorf("push branch %s: %w", pc.Branch, err)
		}
		pushed = true
	}
	if !pushed && !remoteRefs[remoteBranch] {
		// No local modifications and no previously published branch: nothing to do.
		return publishResult{}, nil
	}
	pr, created, err := s.ensurePullRequest(ctx, gc, project, b, res, pc, reply)
	if err != nil {
		return publishResult{}, err
	}
	return publishResult{
		Branch: pc.Branch, PullRequestURL: pr.HTMLURL, PullRequestNumber: pr.Number,
		Committed: committed, Pushed: pushed, PullRequestCreated: created,
	}, nil
}

// ensurePullRequest returns the existing open PR for the resource branch or
// creates one. A create error is followed by one re-lookup so concurrent or
// repeated deliveries converge on the same PR.
func (s *Supervisor) ensurePullRequest(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, pc *publishContext, reply string) (*gitea.PullRequest, bool, error) {
	existing, err := gc.FindOpenPullRequest(ctx, pc.Branch, pc.BaseBranch)
	if err != nil {
		return nil, false, fmt.Errorf("find open pull request: %w", err)
	}
	if existing != nil {
		if existing.HTMLURL == "" && existing.Number > 0 {
			existing.HTMLURL = fmt.Sprintf("%s/%s/pulls/%d", strings.TrimRight(project.GiteaURL, "/"), strings.Trim(project.Repo, "/"), existing.Number)
		}
		return existing, false, nil
	}
	opts := gitea.PullRequestOptions{
		Title: publishPRTitle(b, res, s.cfg.WorkerID),
		Body:  publishPRBody(b, res, pc, reply, s.cfg.WorkerID, s.agentRole()),
		Head:  pc.Branch, Base: pc.BaseBranch,
	}
	if pc.Owner != "" {
		// AI-claimed Issue implementation assigns the explicitly selected
		// owner to the PR, overriding generic workflow PR defaults.
		opts.Assignees = []string{pc.Owner}
	}
	if !pc.Closeout && project.Workflow != nil && project.Workflow.Enabled && project.Workflow.PR != nil {
		cfg := project.Workflow.PR
		if pc.Owner == "" {
			opts.Assignees = append([]string(nil), cfg.DefaultAssignees...)
		}
		opts.Reviewers = append([]string(nil), cfg.DefaultReviewers...)
		if cfg.LabelNewPR && strings.TrimSpace(cfg.ReviewLabel) != "" {
			opts.Labels = []string{cfg.ReviewLabel}
		}
	}
	pr, err := gc.CreatePullRequestWithOptions(ctx, opts)
	if err != nil {
		if again, ferr := gc.FindOpenPullRequest(ctx, pc.Branch, pc.BaseBranch); ferr == nil && again != nil {
			if again.HTMLURL == "" && again.Number > 0 {
				again.HTMLURL = fmt.Sprintf("%s/%s/pulls/%d", strings.TrimRight(project.GiteaURL, "/"), strings.Trim(project.Repo, "/"), again.Number)
			}
			return again, false, nil
		}
		return nil, false, fmt.Errorf("create pull request: %w", err)
	}
	return pr, true, nil
}

func resourceTitle(b event.Event, res *resourceData) string {
	title := ""
	if res.issue != nil {
		title = strings.TrimSpace(res.issue.Title)
	}
	if title == "" && res.pr != nil {
		title = strings.TrimSpace(res.pr.Title)
	}
	if title == "" {
		title = fmt.Sprintf("changes for %s #%d", domainWord(b.Domain), b.Number)
	}
	return title
}

func publishPRTitle(b event.Event, res *resourceData, workerID string) string {
	title := "forgeagent: " + truncateRunes(resourceTitle(b, res), 110)
	if id := attributionWorkerID(workerID); id != "" {
		title += " [" + id + "]"
	}
	return title
}

func publishPRBody(b event.Event, res *resourceData, pc *publishContext, reply, workerID, role string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Automated change by ForgeAgent for %s #%d.\n\n", domainWord(b.Domain), b.Number)
	fmt.Fprintf(&sb, "- Branch: `%s` → `%s`\n", pc.Branch, pc.BaseBranch)
	fmt.Fprintf(&sb, "- Virtual employee: `%s`", attributionWorkerID(workerID))
	if r := attributionRole(role); r != "" {
		fmt.Fprintf(&sb, " (%s)", r)
	}
	sb.WriteString("\n")
	if pc.Owner != "" {
		fmt.Fprintf(&sb, "- Assignee: @%s\n", pc.Owner)
	}
	if pc.DesignCommentID > 0 || pc.DesignRound > 0 {
		fmt.Fprintf(&sb, "- Approved design: r%d (comment #%d)\n", pc.DesignRound, pc.DesignCommentID)
	}
	fmt.Fprintf(&sb, "- Source: %s\n", b.URL)
	fmt.Fprintf(&sb, "- Event delivery: `%s`\n", b.Delivery)
	if summary := strings.TrimSpace(excerpt(stripHiddenMarkers(reply), 2000)); summary != "" {
		sb.WriteString("\n### Agent summary\n\n")
		sb.WriteString(summary)
		sb.WriteString("\n")
	}
	if (pc.Owner != "" || pc.CloseIssue) && b.Domain == event.DomainIssue {
		fmt.Fprintf(&sb, "\nCloses #%d\n", b.Number)
	} else {
		fmt.Fprintf(&sb, "\nRefs #%d\n", b.Number)
	}
	return sb.String()
}

func publishCommitMessage(b event.Event, res *resourceData, workerID string) string {
	subject := fmt.Sprintf("forgeagent: update %s #%d", domainWord(b.Domain), b.Number)
	if title := truncateRunes(resourceTitle(b, res), 72); title != "" && !strings.HasPrefix(title, "changes for ") {
		subject += " - " + title
	}
	agentLine := ""
	if id := attributionWorkerID(workerID); id != "" {
		agentLine = fmt.Sprintf("Virtual-Employee: %s\n", id)
	}
	return fmt.Sprintf("%s\n\nSource: %s\nDelivery: %s\n%s", subject, b.URL, b.Delivery, agentLine)
}

// publishReplySuffix appends a short human-readable publish outcome to the
// Gitea comment so reviewers can find the branch/PR.
func publishReplySuffix(res publishResult) string {
	if res.PullRequestURL == "" {
		return ""
	}
	return fmt.Sprintf("\n\n[ForgeAgent] 已推送分支 `%s`，PR：%s", res.Branch, res.PullRequestURL)
}
