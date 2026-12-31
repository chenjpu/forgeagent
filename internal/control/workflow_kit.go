package control

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/designrules"
	"github.com/chenjpu/forgeagent/internal/settings"
)

const workflowKitTemplateVersion = "v2"

type workflowKitLabel struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description,omitempty"`
}

type workflowKitFile struct {
	Path        string `json:"path"`
	Content     string `json:"content"`
	Description string `json:"description,omitempty"`
}

type workflowKit struct {
	ProjectID          string
	TemplateVersion    string
	GeneratedAt        string
	Labels             []workflowKitLabel
	Files              []workflowKitFile
	onboardingTemplate string
}

type workflowKitLabelSpec struct {
	name, color, description string
}

func workflowKitMarker(projectID, version string) string {
	return fmt.Sprintf("<!-- forgeagent:workflow-template %s project=%s -->", version, projectID)
}

func workflowKitDefaultLabels() []workflowKitLabelSpec {
	return []workflowKitLabelSpec{
		{"risk/S", "#0e8a16", "低风险改动（文档、配置、简单修复）"},
		{"risk/M", "#fbca04", "中风险改动（功能、普通接口、测试）"},
		{"risk/L", "#b60205", "高风险改动（鉴权/session、scope/全局 Filter、迁移、导出/存储、proto 破坏性变更、大版本依赖、发布）"},
		{"status/todo", "#ededed", "待处理"},
		{"status/in-progress", "#fbca04", "实现认领锁：assignee + 本标签 + 认领评论；同一 Issue 单写者"},
		{"status/done", "#0e8a16", "已完成"},
		{"type/feature", "#1f883d", "功能/需求"},
		{"type/bug", "#d73a4a", "缺陷修复"},
		{"type/chore", "#cfd3d7", "工程杂项/维护"},
		{"type/docs", "#0075ca", "文档"},
		{"ai-assist", "#008672", "触发 ForgeAgent 分析/设计/评审的标签（以项目 triggers.labels 为准）"},
	}
}

func uniqueLabels(labels []workflowKitLabelSpec) []workflowKitLabelSpec {
	seen := map[string]bool{}
	out := make([]workflowKitLabelSpec, 0, len(labels))
	for _, l := range labels {
		name := strings.TrimSpace(l.name)
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		color := strings.TrimSpace(l.color)
		if color != "" && !strings.HasPrefix(color, "#") {
			color = "#" + color
		}
		out = append(out, workflowKitLabelSpec{name: name, color: color, description: strings.TrimSpace(l.description)})
	}
	return out
}

func workflowKitLabelsForProject(p settings.Project) []workflowKitLabelSpec {
	labels := workflowKitDefaultLabels()
	design := p.Workflow
	var inProgress, review, approved string
	if design != nil && design.Design != nil {
		inProgress = strings.TrimSpace(design.Design.InProgressLabel)
		review = strings.TrimSpace(design.Design.ReviewLabel)
		approved = strings.TrimSpace(design.Design.ApprovedLabel)
	}
	if inProgress == "" {
		inProgress = settings.DefaultDesignInProgressLabel
	}
	if review == "" {
		review = settings.DefaultDesignReviewLabel
	}
	if approved == "" {
		approved = settings.DefaultDesignApprovedLabel
	}
	labels = append(labels,
		workflowKitLabelSpec{inProgress, "#f9d0c4", "设计进行中（设计锁；设计阶段不设 assignee、不加 status/in-progress）"},
		workflowKitLabelSpec{review, "#d4c5f9", "设计已定稿，等待人工评审/确认"},
		workflowKitLabelSpec{approved, "#0e8a16", "设计已由人类确认，可认领进入实现；AI 不得自行推断批准"},
	)
	prReviewLabel := settings.DefaultPRReviewLabel
	if p.Workflow != nil && p.Workflow.PR != nil && strings.TrimSpace(p.Workflow.PR.ReviewLabel) != "" {
		prReviewLabel = strings.TrimSpace(p.Workflow.PR.ReviewLabel)
	}
	labels = append(labels, workflowKitLabelSpec{prReviewLabel, "#d93f0b", "PR 需要人工评审；指定评审人确认当前 head 后才可合并"})
	for _, l := range p.Triggers.Labels {
		if name := strings.TrimSpace(l); name != "" {
			labels = append(labels, workflowKitLabelSpec{name, "#008672", "项目配置的 AI 触发标签"})
		}
	}
	return uniqueLabels(labels)
}

func quoteList(values []string) string {
	items := make([]string, 0, len(values))
	for _, raw := range values {
		if v := strings.TrimSpace(raw); v != "" {
			items = append(items, "`"+v+"`")
		}
	}
	if len(items) == 0 {
		return "（未配置）"
	}
	return strings.Join(items, "、")
}

func workflowKitMentionNames(p settings.Project) []string {
	names := append([]string(nil), p.Triggers.MentionNames...)
	bot := strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
	if bot != "" {
		mention := "@" + bot
		found := false
		for _, n := range names {
			if strings.EqualFold(strings.TrimSpace(n), mention) {
				found = true
				break
			}
		}
		if !found {
			names = append(names, mention)
		}
	}
	return names
}

type workflowKitEffectiveConfig struct {
	designInProgress string
	designReview     string
	designApproved   string
	startCommands    []string
	confirmCommands  []string
	prReview         string
	autoMerge        bool
	autoMergeDelay   string
	mergeMethod      string
	mergeCommands    []string
	highRiskPaths    []string
	branchPrefix     string
}

func workflowKitConfigSummary(p settings.Project) workflowKitEffectiveConfig {
	cfg := workflowKitEffectiveConfig{
		designInProgress: settings.DefaultDesignInProgressLabel,
		designReview:     settings.DefaultDesignReviewLabel,
		designApproved:   settings.DefaultDesignApprovedLabel,
		startCommands:    designrules.DefaultStartCommands(),
		confirmCommands:  designrules.DefaultCommands(),
		prReview:         settings.DefaultPRReviewLabel,
		autoMergeDelay:   settings.DefaultPRAutoMergeDelay,
		mergeMethod:      settings.DefaultPRMergeMethod,
		mergeCommands:    settings.DefaultPRMergeCommands(),
		highRiskPaths:    settings.DefaultHighRiskPRPaths(),
		branchPrefix:     settings.DefaultBranchPrefix,
	}
	if p.Workflow != nil {
		if p.Workflow.Design != nil {
			if v := strings.TrimSpace(p.Workflow.Design.InProgressLabel); v != "" {
				cfg.designInProgress = v
			}
			if v := strings.TrimSpace(p.Workflow.Design.ReviewLabel); v != "" {
				cfg.designReview = v
			}
			if v := strings.TrimSpace(p.Workflow.Design.ApprovedLabel); v != "" {
				cfg.designApproved = v
			}
			if len(p.Workflow.Design.StartCommands) > 0 {
				cfg.startCommands = append([]string(nil), p.Workflow.Design.StartCommands...)
			}
			if len(p.Workflow.Design.ConfirmCommands) > 0 {
				cfg.confirmCommands = append([]string(nil), p.Workflow.Design.ConfirmCommands...)
			}
		}
		if p.Workflow.PR != nil {
			if v := strings.TrimSpace(p.Workflow.PR.ReviewLabel); v != "" {
				cfg.prReview = v
			}
			cfg.autoMerge = p.Workflow.PR.AutoMerge
			if v := strings.TrimSpace(p.Workflow.PR.MergeMethod); v != "" {
				cfg.mergeMethod = v
			}
			if v := strings.TrimSpace(p.Workflow.PR.AutoMergeDelay); v != "" {
				cfg.autoMergeDelay = v
			}
			if len(p.Workflow.PR.MergeCommands) > 0 {
				cfg.mergeCommands = append([]string(nil), p.Workflow.PR.MergeCommands...)
			}
			if len(p.Workflow.PR.HighRiskPaths) > 0 {
				cfg.highRiskPaths = append([]string(nil), p.Workflow.PR.HighRiskPaths...)
			}
		}
	}
	if p.Publish.BranchPrefix != "" {
		cfg.branchPrefix = p.Publish.BranchPrefix
	}
	return cfg
}

func buildWorkflowKit(p settings.Project, now time.Time) (workflowKit, error) {
	return buildWorkflowKitWithTemplates(p, nil, now)
}

func workflowKitLabelsTable(labels []workflowKitLabel) string {
	var sb strings.Builder
	sb.WriteString("| 标签 | 颜色 | 用途 |\n|---|---|---|\n")
	for _, l := range labels {
		fmt.Fprintf(&sb, "| `%s` | `%s` | %s |\n", l.Name, l.Color, strings.ReplaceAll(l.Description, "|", "\\|"))
	}
	return strings.TrimRight(sb.String(), "\n")
}

func buildWorkflowKitWithTemplates(p settings.Project, templates *settings.WorkflowKitTemplatesConfig, now time.Time) (workflowKit, error) {
	projectID := strings.TrimSpace(p.ID)
	repo := strings.TrimSpace(p.Repo)
	displayName := strings.TrimSpace(p.Name)
	if displayName == "" {
		displayName = projectID
	}
	botUsername := strings.TrimPrefix(strings.TrimSpace(p.BotUsername), "@")
	botAt := ""
	if botUsername != "" {
		botAt = "@" + botUsername
	}
	mentions := workflowKitMentionNames(p)
	triggers := p.Triggers
	cfg := workflowKitConfigSummary(p)
	mentionText := quoteList(mentions)
	commandText := quoteList(triggers.SlashCommands)
	triggerLabelText := quoteList(triggers.Labels)
	startCommandText := quoteList(cfg.startCommands)
	confirmCommandText := quoteList(cfg.confirmCommands)
	mergeCommandText := quoteList(cfg.mergeCommands)
	highRiskText := quoteList(cfg.highRiskPaths)
	labelSpecs := workflowKitLabelsForProject(p)
	labels := make([]workflowKitLabel, 0, len(labelSpecs))
	for _, l := range labelSpecs {
		labels = append(labels, workflowKitLabel{Name: l.name, Color: l.color, Description: l.description})
	}
	workflowState := "未启用（可在控制台项目配置开启）"
	implEnabled := false
	claimLabel := settings.DefaultImplementationClaimLabel
	if p.Workflow != nil && p.Workflow.Enabled {
		workflowState = "已启用"
		if p.Workflow.Implementation != nil && p.Workflow.Implementation.Enabled {
			implEnabled = true
			if v := strings.TrimSpace(p.Workflow.Implementation.ClaimLabel); v != "" {
				claimLabel = v
			}
		}
	}
	agentsSrc, skillSrc, onboardingSrc := effectiveWorkflowKitTemplateSources(templates)
	version := effectiveWorkflowKitTemplateVersion(agentsSrc, skillSrc, onboardingSrc)
	marker := workflowKitMarker(projectID, version)
	data := map[string]any{
		"project_id":           projectID,
		"project_name":         displayName,
		"repo":                 repo,
		"bot_at":               botAt,
		"workflow_state":       workflowState,
		"branch_prefix":        cfg.branchPrefix,
		"mention_text":         mentionText,
		"command_text":         commandText,
		"trigger_label_text":   triggerLabelText,
		"start_command_text":   startCommandText,
		"confirm_command_text": confirmCommandText,
		"merge_command_text":   mergeCommandText,
		"high_risk_text":       highRiskText,
		"design_in_progress":   cfg.designInProgress,
		"design_review":        cfg.designReview,
		"design_approved":      cfg.designApproved,
		"pr_review":            cfg.prReview,
		"claim_label":          claimLabel,
		"merge_method":         cfg.mergeMethod,
		"auto_merge_delay":     cfg.autoMergeDelay,
		"impl_enabled":         implEnabled,
		"auto_merge":           cfg.autoMerge,
		"labels_table":         workflowKitLabelsTable(labels),
		"template_version":     version,
	}
	agentsBody, err := renderWorkflowKitTemplate("AGENTS.md", agentsSrc, data)
	if err != nil {
		return workflowKit{}, err
	}
	agentsContent := ensureWorkflowKitMarker(agentsBody, marker, false)
	skillBody, err := renderWorkflowKitTemplate("SKILL.md", skillSrc, data)
	if err != nil {
		return workflowKit{}, err
	}
	skillContent := ensureWorkflowKitMarker(skillBody, marker, true)

	labelsJSON := struct {
		TemplateVersion string             `json:"template_version"`
		ProjectID       string             `json:"project_id"`
		Repo            string             `json:"repo"`
		Labels          []workflowKitLabel `json:"labels"`
	}{
		TemplateVersion: version,
		ProjectID:       projectID,
		Repo:            repo,
		Labels:          labels,
	}
	labelsRaw, _ := json.MarshalIndent(labelsJSON, "", "  ")
	labelsContent := string(labelsRaw) + "\n"

	return workflowKit{
		ProjectID:          projectID,
		TemplateVersion:    version,
		GeneratedAt:        now.UTC().Format(time.RFC3339),
		Labels:             labels,
		onboardingTemplate: onboardingSrc,
		Files: []workflowKitFile{
			{
				Path:        "AGENTS.md",
				Content:     agentsContent,
				Description: "可合并到目标仓库 AGENTS.md 的 ForgeAgent workflow 接入规范",
			},
			{
				Path:        ".opencode/skills/forgeagent-workflow/SKILL.md",
				Content:     skillContent,
				Description: "目标仓库使用的 ForgeAgent workflow AI skill 模板",
			},
			{
				Path:        "labels.json",
				Content:     labelsContent,
				Description: "项目默认标签清单（name/color/description），供人工或后续一键初始化使用",
			},
		},
	}, nil
}

func previewWorkflowKitProject(p settings.Project, templates *settings.WorkflowKitTemplatesConfig, now time.Time) (string, []workflowKitFile, error) {
	kit, err := buildWorkflowKitWithTemplates(p, templates, now)
	if err != nil {
		return "", nil, err
	}
	onboardingBody, err := buildOnboardingIssueBody(p, kit, "fresh", nil, nil)
	if err != nil {
		return "", nil, err
	}
	_, guideBody, err := buildWorkflowGuideIssueBody(p, templates)
	if err != nil {
		return "", nil, err
	}
	files := append([]workflowKitFile(nil), kit.Files...)
	files = append(files,
		workflowKitFile{
			Path:        "onboarding-issue.md",
			Content:     onboardingBody,
			Description: "项目接入任务 Issue 正文预览（fresh 模式）",
		},
		workflowKitFile{
			Path:        "workflow-guide.md",
			Content:     guideBody,
			Description: "研发流程指南 Issue 正文预览",
		},
	)
	return effectiveWorkflowKitTemplateVersionForConfig(templates), files, nil
}
