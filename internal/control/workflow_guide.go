package control

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/designrules"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
)

const (
	workflowGuideTemplateVersion = "v1"
	workflowGuideLockReason      = "resolved"
)

func workflowGuideMarker(projectID string) string {
	return fmt.Sprintf("%sproject=%s template=%s -->", settings.WorkflowGuideMarkerPrefix, projectID, workflowGuideTemplateVersion)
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

func workflowGuideBool(v bool) string {
	if v {
		return "已启用"
	}
	return "未启用"
}

func workflowGuideList(values []string, fallback string) string {
	if len(values) == 0 {
		return fallback
	}
	return quoteList(values)
}

func buildWorkflowGuideIssueBody(p settings.Project) (string, string) {
	projectID := strings.TrimSpace(p.ID)
	display := strings.TrimSpace(p.Name)
	if display == "" {
		display = projectID
	}
	cfg := workflowGuideEffectiveWorkflow(p)
	var sb strings.Builder
	sb.WriteString(workflowGuideMarker(projectID))
	sb.WriteString("\n\n")
	fmt.Fprintf(&sb, "# ForgeAgent 研发流程与指令指南（%s / %s）\n\n", display, projectID)
	sb.WriteString("> 本 Issue 由 ForgeAgent 控制面根据项目配置自动生成并置顶、锁定维护（模板 " + workflowGuideTemplateVersion + "）。不接收评论或回复；请修改项目配置后重新同步，不要手工编辑正文。\n\n")
	fmt.Fprintf(&sb, "- 项目：`%s`（%s）\n- 仓库：`%s`\n- 机器人账号：", projectID, display, strings.TrimSpace(p.Repo))
	if bot := strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@"); bot != "" {
		fmt.Fprintf(&sb, "`@%s`\n\n", bot)
	} else {
		sb.WriteString("未配置 `bot_username`（无法使用原生 @机器人提及）\n\n")
	}

	sb.WriteString("## 1. 权限与红线\n\n")
	sb.WriteString("- 只有项目参与者（非机器人）的评论、标签、Review 与指定事件能触发 ForgeAgent；机器人账号和带 `<!-- forgeagent:v1 ... -->` marker 的评论会被忽略。\n")
	sb.WriteString("- `status/design-approved` 只能由人类添加/移除；AI/worker 不得代替人工确认。\n")
	sb.WriteString("- 设计阶段不设置 assignee、不占用 `status/in-progress`；设计批准后才进入认领与实现。\n")
	sb.WriteString("- PR 命中高风险路径、带评审标签或人工确认不足时不得自动合并；禁止 force push 和直接改写 `main` 历史。\n")
	sb.WriteString("- 本 Issue 为锁定只读流程指南，不接收评论/回复，也不作为设计/实现/评审工作项；请在真实 Issue/PR 中执行流程。\n\n")

	sb.WriteString("## 2. 标准研发流程\n\n")
	sb.WriteString("1. **Issue 设计**：在 Issue 中通过精确启动指令（需 @机器人或匹配斜杠命令）或触发标签进入设计；worker 管理 `")
	if cfg != nil && cfg.Design != nil {
		sb.WriteString(strings.TrimSpace(cfg.Design.InProgressLabel))
		sb.WriteString("` / `")
		sb.WriteString(strings.TrimSpace(cfg.Design.ReviewLabel))
	} else {
		sb.WriteString(settings.DefaultDesignInProgressLabel)
		sb.WriteString("` / `")
		sb.WriteString(settings.DefaultDesignReviewLabel)
	}
	sb.WriteString("`，按轮次产出设计评论。\n")
	sb.WriteString("2. **人工确认**：人类在最新设计轮次确认并添加 `")
	if cfg != nil && cfg.Design != nil {
		sb.WriteString(strings.TrimSpace(cfg.Design.ApprovedLabel))
	} else {
		sb.WriteString(settings.DefaultDesignApprovedLabel)
	}
	sb.WriteString("`；批准后实质设计变化必须由人类移除该标签并重开一轮。\n")
	sb.WriteString("3. **认领与实现**：设计批准后按仓库规则设置 assignee + `status/in-progress` 并实现代码/测试/文档；ForgeAgent 不自动认领或伪造人工确认。\n")
	sb.WriteString("4. **PR 与评审**：创建 PR 时设置 assignee、声明风险等级；需要人工评审时加评审标签并指定评审人。PR 修复轮次由 ForgeAgent 在独立 worktree 中完成，push 后旧确认失效，必须重新确认当前 head。\n")
	sb.WriteString("5. **合并与收尾**：门禁/CI 通过、无冲突且满足人工或自动合并条件后执行 squash merge；随后删除分支、关闭 Issue、清理锁标签并按需同步文档。\n\n")

	sb.WriteString("## 3. 精确指令列表\n\n")
	sb.WriteString("以下命令均为当前项目生效配置；带 @机器人 的精确命令会先移除 @提及再忽略大小写和首尾空白进行匹配。\n\n")
	mentions := workflowKitMentionNames(p)
	sb.WriteString("### 3.1 触发机器人与通用入口\n\n")
	fmt.Fprintf(&sb, "- 提及（mention）：%s\n", workflowGuideList(mentions, "未配置"))
	fmt.Fprintf(&sb, "- 斜杠命令（slash）：%s\n", workflowGuideList(p.Triggers.SlashCommands, "未配置"))
	if len(p.Triggers.Labels) > 0 {
		fmt.Fprintf(&sb, "- 触发标签：%s\n", quoteList(p.Triggers.Labels))
	} else {
		sb.WriteString("- 触发标签：未配置\n")
	}
	fmt.Fprintf(&sb, "- 分配事件触发：%s；Review 请求触发：%s；PR 新建/重开触发：%s；PR 同步触发：%s；未提及时线程回复：%s\n\n",
		workflowGuideBool(p.Triggers.OnAssign), workflowGuideBool(p.Triggers.OnReviewRequest),
		workflowGuideBool(p.Triggers.OnPROpen), workflowGuideBool(p.Triggers.OnPRSync), workflowGuideBool(p.Triggers.ReplyWithoutMention))

	sb.WriteString("### 3.2 Issue 设计\n\n")
	var design *settings.DesignWorkflowConfig
	if cfg != nil {
		design = cfg.Design
	}
	if design == nil {
		sb.WriteString("- 设计流程未配置。\n\n")
	} else {
		startCommands := design.StartCommands
		if len(startCommands) == 0 {
			startCommands = designrules.DefaultStartCommands()
		}
		confirmCommands := design.ConfirmCommands
		if len(confirmCommands) == 0 {
			confirmCommands = designrules.DefaultCommands()
		}
		fmt.Fprintf(&sb, "- 启动设计精确指令：%s（需同时 @机器人 或匹配已配置斜杠命令）\n", workflowGuideList(startCommands, "未配置"))
		fmt.Fprintf(&sb, "- 设计确认精确指令：%s（需同时 @机器人 或匹配已配置斜杠命令）\n", workflowGuideList(confirmCommands, "未配置"))
		fmt.Fprintf(&sb, "- 设计标签：进行中 `%s` → 待评审 `%s` → 已批准 `%s`（已批准标签仅人类可添加/移除）\n\n",
			design.InProgressLabel, design.ReviewLabel, design.ApprovedLabel)
	}

	sb.WriteString("### 3.3 认领与实现\n\n")
	implEnabled := cfg != nil && cfg.Implementation != nil && cfg.Implementation.Enabled && p.Publish.Enabled
	claimLabel := settings.DefaultImplementationClaimLabel
	if cfg != nil && cfg.Implementation != nil && strings.TrimSpace(cfg.Implementation.ClaimLabel) != "" {
		claimLabel = strings.TrimSpace(cfg.Implementation.ClaimLabel)
	}
	fmt.Fprintf(&sb, "- 自动实现/认领：%s（需同时启用 `publish.enabled`，当前 publish：%s）\n", workflowGuideBool(implEnabled), workflowGuideBool(p.Publish.Enabled))
	fmt.Fprintf(&sb, "- 实现认领标签：`%s`\n", claimLabel)
	fmt.Fprintf(&sb, "- 发布分支前缀：`%s`\n\n", func() string {
		if v := strings.TrimSpace(p.Publish.BranchPrefix); v != "" {
			return v
		}
		return settings.DefaultBranchPrefix
	}())

	sb.WriteString("### 3.4 PR 评审与合并\n\n")
	var prCfg *settings.PRWorkflowConfig
	if cfg != nil {
		prCfg = cfg.PR
	}
	if prCfg == nil {
		sb.WriteString("- PR workflow 未配置；不会自动评审修复或自动合并。\n\n")
	} else {
		reviewLabel := strings.TrimSpace(prCfg.ReviewLabel)
		if reviewLabel == "" {
			reviewLabel = settings.DefaultPRReviewLabel
		}
		mergeMethod := strings.TrimSpace(prCfg.MergeMethod)
		if mergeMethod == "" {
			mergeMethod = settings.DefaultPRMergeMethod
		}
		autoMergeDelay := strings.TrimSpace(prCfg.AutoMergeDelay)
		if autoMergeDelay == "" {
			autoMergeDelay = settings.DefaultPRAutoMergeDelay
		}
		mergeCommands := prCfg.MergeCommands
		if len(mergeCommands) == 0 {
			mergeCommands = settings.DefaultPRMergeCommands()
		}
		highRisk := prCfg.HighRiskPaths
		if len(highRisk) == 0 {
			highRisk = settings.DefaultHighRiskPRPaths()
		}
		fmt.Fprintf(&sb, "- PR 人工评审标签：`%s`\n", reviewLabel)
		fmt.Fprintf(&sb, "- 自动合并（无评审标签且未命中高风险路径）：%s；冷静期 `%s`；合并方式 `%s`\n",
			workflowGuideBool(prCfg.AutoMerge), autoMergeDelay, mergeMethod)
		fmt.Fprintf(&sb, "- 合并确认精确指令：%s\n", quoteList(mergeCommands))
		fmt.Fprintf(&sb, "- 默认 assignee：%s\n", workflowGuideList(prCfg.DefaultAssignees, "未配置"))
		fmt.Fprintf(&sb, "- 默认评审人：%s\n", workflowGuideList(prCfg.DefaultReviewers, "未配置"))
		fmt.Fprintf(&sb, "- 高风险路径：%s\n", quoteList(highRisk))
		fmt.Fprintf(&sb, "- 为新 PR 自动加评审标签：%s；合并后清理分支/Issue：%s；合并后文档收尾：%s\n\n",
			workflowGuideBool(prCfg.LabelNewPR), workflowGuideBool(prCfg.Cleanup),
			workflowGuideBool(strings.TrimSpace(prCfg.PostMergePrompt) != ""))
	}

	sb.WriteString("## 4. 标签速查\n\n")
	sb.WriteString("| 标签 | 作用 | 谁可以添加/移除 |\n|---|---|---|\n")
	for _, l := range workflowKitLabelsForProject(p) {
		who := "人类（AI 不得添加/移除）"
		if strings.Contains(l.name, "design-in-progress") || strings.Contains(l.name, "needs-design-review") || strings.Contains(l.name, "needs-human-review") {
			who = "人类/worker（按流程）"
		} else if l.name == "status/in-progress" || l.name == "ai-assist" {
			who = "认领人/人类"
		}
		fmt.Fprintf(&sb, "| `%s` | %s | %s |\n", l.name, strings.ReplaceAll(l.description, "|", "\\|"), who)
	}
	sb.WriteString("\n## 5. 相关文档\n\n")
	sb.WriteString("- `AGENTS.md` 与 `.opencode/skills/forgeagent-workflow/SKILL.md`（项目工作流与代理规范）\n")
	sb.WriteString("- `docs/process/workflow.md`（研发协作流程）\n")
	sb.WriteString("- `docs/process/forgeagent-review.md`（ForgeAgent webhook/worker 评审与合并规范）\n")
	sb.WriteString("- `docs/decisions/`（项目决策与约束）\n")
	return workflowGuideTitle(projectID), sb.String()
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
	marker := workflowGuideMarker(projectID)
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
			if strings.Contains(issues[i].Body, marker) {
				issue = &issues[i]
				break
			}
		}
	}
	title, body := buildWorkflowGuideIssueBody(p)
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
