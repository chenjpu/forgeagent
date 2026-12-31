package control

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
)

const (
	workflowGuideTemplateVersion = "v2"
	workflowGuideLockReason      = "resolved"
)

func workflowGuideMarker(projectID, templateVersion string) string {
	return fmt.Sprintf("%sproject=%s template=%s -->", settings.WorkflowGuideMarkerPrefix, projectID, templateVersion)
}

// workflowGuideMarkerPrefix matches guide issues across template versions so
// upgrading the template reuses the existing issue instead of creating a
// duplicate.
func workflowGuideMarkerPrefix(projectID string) string {
	return fmt.Sprintf("%sproject=%s ", settings.WorkflowGuideMarkerPrefix, projectID)
}

func workflowGuideTitle(projectID string) string {
	return "[ForgeAgent] 研发流程与指令指南（" + strings.TrimSpace(projectID) + "）"
}

func workflowGuideEffectiveWorkflow(p settings.Project) *settings.WorkflowConfig {
	if p.Workflow == nil {
		return nil
	}
	out, err := settings.NormalizeWorkflowConfig(p.Workflow)
	if err != nil {
		return p.Workflow
	}
	return out
}

// SyncWorkflowGuideIssue creates or updates the pinned workflow guide Issue
// from the project's effective ForgeAgent configuration.
func (h *connectService) SyncWorkflowGuideIssue(ctx context.Context, req *v1.SyncWorkflowGuideIssueRequest) (*v1.SyncWorkflowGuideIssueResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(req.GetProjectId())
	if projectID == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project id is required")
	}
	s := h.s
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, projectID)
	if idx < 0 {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	p := doc.Projects[idx]
	if p.Workflow == nil || !p.Workflow.Enabled {
		return nil, connectErr(connect.CodeFailedPrecondition, "workflow.enabled is required for workflow guide issue")
	}
	token, _, err := resolveBotCredential(p)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "bot credential unavailable: "+err.Error())
	}
	gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	callCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	markerPrefix := workflowGuideMarkerPrefix(projectID)
	var issue *gitea.Issue
	for page := 1; page <= 5 && issue == nil; page++ {
		issues, listErr := gc.ListIssues(callCtx, page, 100)
		if listErr != nil {
			s.logf("control: workflow guide list issues failed project=%s: %v", projectID, listErr)
			return nil, connectErr(connect.CodeUnavailable, "failed to list repository issues")
		}
		if len(issues) == 0 {
			break
		}
		for i := range issues {
			if strings.Contains(issues[i].Body, markerPrefix) {
				issue = &issues[i]
				break
			}
		}
	}
	title, body, err := buildWorkflowGuideIssueBody(p, doc.WorkflowKitTemplates)
	if err != nil {
		s.logf("control: workflow guide render failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to render workflow guide template")
	}
	created, updated := false, false
	if issue == nil {
		createdIssue, createErr := gc.CreateIssue(callCtx, title, body)
		if createErr != nil {
			s.logf("control: workflow guide create issue failed project=%s: %v", projectID, createErr)
			return nil, connectErr(connect.CodeUnavailable, "failed to create workflow guide issue")
		}
		issue = createdIssue
		created = true
	} else if issue.Body != body {
		if err := gc.EditIssueBody(callCtx, issue.Number, body); err != nil {
			s.logf("control: workflow guide update issue failed project=%s issue=%d: %v", projectID, issue.Number, err)
			return nil, connectErr(connect.CodeUnavailable, "failed to update workflow guide issue")
		}
		issue.Body = body
		updated = true
	}
	if issue.HTMLURL == "" && issue.Number > 0 {
		issue.HTMLURL = fmt.Sprintf("%s/%s/issues/%d", strings.TrimRight(p.GiteaURL, "/"), strings.Trim(p.Repo, "/"), issue.Number)
	}
	var warnings []string
	locked := issue.IsLocked
	if !locked {
		if err := gc.LockIssue(callCtx, issue.Number, workflowGuideLockReason); err != nil {
			s.logf("control: workflow guide lock issue failed project=%s issue=%d: %v", projectID, issue.Number, err)
			warnings = append(warnings, "workflow guide issue locking failed")
		} else {
			locked = true
		}
	}
	pinned := false
	pinnedIssues, pinListErr := gc.ListPinnedIssues(callCtx)
	if pinListErr == nil {
		for _, pi := range pinnedIssues {
			if pi.Number == issue.Number {
				pinned = true
				break
			}
		}
	} else {
		s.logf("control: workflow guide list pinned issues failed project=%s: %v", projectID, pinListErr)
	}
	if !pinned {
		allowed, allowErr := gc.NewIssuePinsAllowed(callCtx)
		if allowErr != nil {
			s.logf("control: workflow guide check pin allowed failed project=%s: %v", projectID, allowErr)
			warnings = append(warnings, "failed to check whether new issue pins are allowed")
		} else if !allowed {
			warnings = append(warnings, "repository does not allow new issue pins")
		} else if err := gc.PinIssue(callCtx, issue.Number); err != nil {
			s.logf("control: workflow guide pin issue failed project=%s issue=%d: %v", projectID, issue.Number, err)
			warnings = append(warnings, "workflow guide issue created/updated but pinning failed")
		} else {
			pinned = true
		}
	}
	warning := strings.Join(warnings, "; ")
	s.audit(ctx, "project.workflow_guide.sync", "project:"+projectID,
		fmt.Sprintf("issue=%d created=%t updated=%t pinned=%t locked=%t warning=%q", issue.Number, created, updated, pinned, locked, warning))
	s.logf("control: workflow guide synced project=%s issue=%d created=%t updated=%t pinned=%t locked=%t warning=%q",
		projectID, issue.Number, created, updated, pinned, locked, warning)
	return &v1.SyncWorkflowGuideIssueResponse{
		ProjectId: projectID, IssueNumber: int32(issue.Number), IssueUrl: issue.HTMLURL,
		Created: created, Updated: updated, Pinned: pinned, Locked: locked, Warning: warning,
	}, nil
}
