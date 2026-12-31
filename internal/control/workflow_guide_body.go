package control

import (
	"fmt"
	"strings"

	"github.com/chenjpu/forgeagent/internal/designrules"
	"github.com/chenjpu/forgeagent/internal/settings"
)

func workflowGuideCodeItems(values []string, sep string) string {
	items := make([]string, 0, len(values))
	for _, raw := range values {
		if v := strings.TrimSpace(raw); v != "" {
			items = append(items, "`"+v+"`")
		}
	}
	if len(items) == 0 {
		return "（未配置）"
	}
	return strings.Join(items, sep)
}

func workflowGuideCodeList(values []string) string {
	return workflowGuideCodeItems(values, "、")
}

func workflowGuideCodeListSep(values []string, sep string) string {
	return workflowGuideCodeItems(values, sep)
}

func workflowGuideTriggerSummary(p settings.Project) string {
	var items []string
	seen := map[string]bool{}
	add := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if seen[key] {
			return
		}
		seen[key] = true
		items = append(items, v)
	}
	for _, m := range workflowKitMentionNames(p) {
		add(m)
	}
	for _, c := range p.Triggers.SlashCommands {
		add(c)
	}
	for _, l := range p.Triggers.Labels {
		add(l)
	}
	return workflowGuideCodeList(items)
}

func workflowGuideBotMention(p settings.Project) string {
	if bot := strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@"); bot != "" {
		return "@" + bot
	}
	if mentions := workflowKitMentionNames(p); len(mentions) > 0 {
		return mentions[0]
	}
	return "@机器人"
}

func buildWorkflowGuideIssueBody(p settings.Project, templates *settings.WorkflowKitTemplatesConfig) (string, string, error) {
	projectID := strings.TrimSpace(p.ID)
	display := strings.TrimSpace(p.Name)
	if display == "" {
		display = projectID
	}
	cfg := workflowGuideEffectiveWorkflow(p)
	var design *settings.DesignWorkflowConfig
	var impl *settings.ImplementationWorkflowConfig
	var prCfg *settings.PRWorkflowConfig
	if cfg != nil {
		design = cfg.Design
		impl = cfg.Implementation
		prCfg = cfg.PR
	}

	designInProgress := settings.DefaultDesignInProgressLabel
	designReview := settings.DefaultDesignReviewLabel
	designApproved := settings.DefaultDesignApprovedLabel
	startCommands := designrules.DefaultStartCommands()
	confirmCommands := designrules.DefaultCommands()
	if design != nil {
		if v := strings.TrimSpace(design.InProgressLabel); v != "" {
			designInProgress = v
		}
		if v := strings.TrimSpace(design.ReviewLabel); v != "" {
			designReview = v
		}
		if v := strings.TrimSpace(design.ApprovedLabel); v != "" {
			designApproved = v
		}
		if len(design.StartCommands) > 0 {
			startCommands = append([]string(nil), design.StartCommands...)
		}
		if len(design.ConfirmCommands) > 0 {
			confirmCommands = append([]string(nil), design.ConfirmCommands...)
		}
	}
	implEnabled := impl != nil && impl.Enabled && p.Publish.Enabled
	claimLabel := settings.DefaultImplementationClaimLabel
	if impl != nil && strings.TrimSpace(impl.ClaimLabel) != "" {
		claimLabel = strings.TrimSpace(impl.ClaimLabel)
	}
	branchPrefix := settings.DefaultBranchPrefix
	if strings.TrimSpace(p.Publish.BranchPrefix) != "" {
		branchPrefix = strings.TrimSpace(p.Publish.BranchPrefix)
	}
	prReview := settings.DefaultPRReviewLabel
	autoMerge := false
	autoMergeDelay := settings.DefaultPRAutoMergeDelay
	mergeMethod := settings.DefaultPRMergeMethod
	mergeCommands := settings.DefaultPRMergeCommands()
	highRiskPaths := settings.DefaultHighRiskPRPaths()
	defaultReviewers := []string(nil)
	cleanup := false
	if prCfg != nil {
		if v := strings.TrimSpace(prCfg.ReviewLabel); v != "" {
			prReview = v
		}
		autoMerge = prCfg.AutoMerge
		if v := strings.TrimSpace(prCfg.AutoMergeDelay); v != "" {
			autoMergeDelay = v
		}
		if v := strings.TrimSpace(prCfg.MergeMethod); v != "" {
			mergeMethod = v
		}
		if len(prCfg.MergeCommands) > 0 {
			mergeCommands = append([]string(nil), prCfg.MergeCommands...)
		}
		if len(prCfg.HighRiskPaths) > 0 {
			highRiskPaths = append([]string(nil), prCfg.HighRiskPaths...)
		}
		if len(prCfg.DefaultReviewers) > 0 {
			defaultReviewers = append([]string(nil), prCfg.DefaultReviewers...)
		}
		cleanup = prCfg.Cleanup
	}

	botAt := workflowGuideBotMention(p)
	implementationState := "未启用"
	if implEnabled {
		implementationState = "已启用"
	}
	autoMergeState := "未启用"
	if autoMerge {
		autoMergeState = fmt.Sprintf("已启用（冷静期 %s）", autoMergeDelay)
	}
	defaultReviewerText := "未配置（需要人工审核的 PR 必须先指定评审人）"
	defaultReviewerNote := "当前项目未配置默认评审人，需在 PR 上 Request Review 指定。"
	if len(defaultReviewers) > 0 {
		defaultReviewerText = quoteList(defaultReviewers) + "（自动请求）"
		defaultReviewerNote = "当前默认评审人：" + quoteList(defaultReviewers) + "。"
	}
	startText := "（设计流程未配置）"
	confirmText := "（设计流程未配置）"
	if design != nil {
		startText = workflowGuideCodeList(startCommands)
		confirmText = workflowGuideCodeList(confirmCommands)
	}
	slashNote := ""
	if len(p.Triggers.SlashCommands) > 0 {
		slashNote = "（" + workflowGuideCodeList(p.Triggers.SlashCommands) + "）"
	}
	autoMergeNode := "自动合并冷静期 " + autoMergeDelay
	if !autoMerge {
		autoMergeNode = "自动合并未启用"
	}
	cleanupNode := "清理分支 / 关闭 Issue"
	if !cleanup {
		cleanupNode = "合并完成"
	}
	implementationMachineText := fmt.Sprintf("自动认领：加 `%s`、建分支/worktree（前缀 `%s`）、实现并创建 PR（`risk/S\\|M\\|L`）", claimLabel, branchPrefix)
	if !implEnabled {
		implementationMachineText = fmt.Sprintf("认领实现：使用 `%s`、分支前缀 `%s`，实现并创建 PR（`risk/S\\|M\\|L`）", claimLabel, branchPrefix)
	}

	source := effectiveWorkflowGuideTemplateSource(templates)
	version := effectiveWorkflowGuideTemplateVersion(source)
	marker := workflowGuideMarker(projectID, version)
	data := map[string]any{
		"project_id":                  projectID,
		"project_name":                display,
		"project_display":             display,
		"repo":                        strings.TrimSpace(p.Repo),
		"bot_at":                      botAt,
		"trigger_summary":             workflowGuideTriggerSummary(p),
		"implementation_state":        implementationState,
		"auto_merge_state":            autoMergeState,
		"default_reviewer_text":       defaultReviewerText,
		"default_reviewer_note":       defaultReviewerNote,
		"design_in_progress":          designInProgress,
		"design_review":               designReview,
		"design_approved":             designApproved,
		"pr_review":                   prReview,
		"claim_label":                 claimLabel,
		"branch_prefix":               branchPrefix,
		"merge_method":                mergeMethod,
		"auto_merge":                  autoMerge,
		"auto_merge_delay":            autoMergeDelay,
		"auto_merge_node":             autoMergeNode,
		"cleanup":                     cleanup,
		"cleanup_node":                cleanupNode,
		"slash_note":                  slashNote,
		"start_commands":              startText,
		"confirm_commands":            confirmText,
		"merge_commands":              workflowGuideCodeListSep(mergeCommands, " / "),
		"trigger_labels":              workflowGuideCodeList(p.Triggers.Labels),
		"high_risk_paths":             workflowGuideCodeList(highRiskPaths),
		"implementation_machine_text": implementationMachineText,
		"template_version":            version,
	}
	rendered, err := renderWorkflowKitTemplate("workflow-guide.md", source, data)
	if err != nil {
		return "", "", err
	}
	body := ensureWorkflowKitMarker(rendered, marker, false)
	return workflowGuideTitle(projectID), body, nil
}
