package worker

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
)

func implementationBranchName(project *ProjectConfig, b event.Event) string {
	prefix := strings.TrimSpace(project.Publish.BranchPrefix)
	if prefix == "" {
		prefix = settings.DefaultBranchPrefix
	}
	return prefix + b.Domain + "-" + strconv.Itoa(b.Number)
}

func implementationClaimMarker(issueNumber int, workerID string) string {
	return fmt.Sprintf("<!-- forgeagent:claim issue=%d worker_id=%s -->", issueNumber, markerSafeWorkerID(workerID))
}

// ensureImplementationClaimComment is the deterministic AI claim comment for
// an approved Issue with an assigned owner. It is idempotent via a dedicated
// claim marker (distinct from reply delivery markers so normal reply
// dedupe/editing is unaffected) and fails closed if another worker already
// claimed the Issue.
func (s *Supervisor) ensureImplementationClaimComment(
	ctx context.Context,
	gc *gitea.Client,
	project *ProjectConfig,
	b event.Event,
	res *resourceData,
	wf *workflowDecision,
	rec *stateResource,
) (int64, error) {
	workerID := strings.TrimSpace(s.cfg.WorkerID)
	marker := implementationClaimMarker(b.Number, workerID)
	issueMarkerPrefix := fmt.Sprintf("<!-- forgeagent:claim issue=%d ", b.Number)
	for i := len(res.comments) - 1; i >= 0; i-- {
		c := res.comments[i]
		if !strings.Contains(c.Body, issueMarkerPrefix) {
			continue
		}
		if strings.Contains(c.Body, marker) {
			rec.ImplementationClaimID = c.ID
			return c.ID, nil
		}
		return 0, fmt.Errorf("issue #%d already has a claim comment by another worker", b.Number)
	}
	owner := strings.TrimSpace(wf.ImplementationOwner)
	if owner == "" && rec != nil {
		owner = strings.TrimSpace(rec.ImplementationOwner)
	}
	if owner == "" {
		return 0, fmt.Errorf("implementation claim requires exactly one assignee")
	}
	branch := implementationBranchName(project, b)
	if rec != nil && strings.TrimSpace(rec.ImplementationBranch) != "" {
		branch = rec.ImplementationBranch
	}
	now := s.now().UTC().Format(time.RFC3339)
	designLine := "已批准设计：以 Gitea 最新 `status/design-approved` 轮次为准"
	if wf.DesignCommentID > 0 || rec != nil && (rec.ApprovedDesignCommentID > 0 || rec.DesignCommentID > 0) {
		round := wf.Round
		if round <= 0 && rec != nil {
			round = rec.ApprovedRound
			if round <= 0 {
				round = rec.DesignRound
			}
		}
		designID := wf.DesignCommentID
		if designID <= 0 && rec != nil {
			designID = rec.ApprovedDesignCommentID
			if designID <= 0 {
				designID = rec.DesignCommentID
			}
		}
		designLine = fmt.Sprintf("已批准设计：r%d（评论 #%d，且仅由人类确认）", round, designID)
	}
	text := fmt.Sprintf("## AI 自动认领\n\n- 负责人：@%s\n- 执行员工：`%s`\n- 认领时间：%s\n- 分支：`%s`\n- 预计交付：实现完成并通过门禁后创建 PR\n- %s\n\n虚拟员工已通过确定性守卫检查（`status/design-approved` + 负责人），将自动进入实现；PR 仍按风险等级与评审规则处理，不会自动绕过人工评审。\n\n%s\n",
		owner, attributionWorkerID(workerID), now, branch, designLine, marker)
	body := workerAttributionLine(workerID, s.agentRole()) + "\n\n" + text
	created, err := gc.CreateComment(ctx, b.Number, body)
	if err != nil {
		return 0, err
	}
	s.logf("worker: implementation claimed key=%s issue=%d owner=%s worker=%s branch=%s comment=%d",
		b.Key(), b.Number, owner, workerID, branch, created.ID)
	return created.ID, nil
}
