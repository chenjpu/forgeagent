package control

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"strings"
	"text/template"

	"github.com/chenjpu/forgeagent/internal/settings"
)

//go:embed templates/workflow-kit/agents.md.tmpl
var defaultWorkflowKitAgentsTemplate string

//go:embed templates/workflow-kit/skill.md.tmpl
var defaultWorkflowKitSkillTemplate string

//go:embed templates/workflow-kit/onboarding-issue.md.tmpl
var defaultWorkflowKitOnboardingTemplate string

//go:embed templates/workflow-kit/workflow-guide.md.tmpl
var defaultWorkflowGuideTemplate string

const maxRenderedWorkflowKitTemplateBytes = 512 * 1024

// effectiveWorkflowKitTemplateSources resolves platform overrides against the
// embedded defaults. Whitespace-only override fields count as unset.
func effectiveWorkflowKitTemplateSources(t *settings.WorkflowKitTemplatesConfig) (agents, skill, onboarding string) {
	agents = defaultWorkflowKitAgentsTemplate
	skill = defaultWorkflowKitSkillTemplate
	onboarding = defaultWorkflowKitOnboardingTemplate
	if t == nil {
		return agents, skill, onboarding
	}
	if strings.TrimSpace(t.AGENTSMD) != "" {
		agents = t.AGENTSMD
	}
	if strings.TrimSpace(t.SkillMD) != "" {
		skill = t.SkillMD
	}
	if strings.TrimSpace(t.OnboardingMD) != "" {
		onboarding = t.OnboardingMD
	}
	return agents, skill, onboarding
}

func workflowTemplateContentVersion(base string, sources ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(sources, "\x00")))
	return base + "-" + hex.EncodeToString(sum[:])[:8]
}

// effectiveWorkflowKitTemplateVersion returns the schema version plus a short
// content hash so any template edit changes the effective version.
func effectiveWorkflowKitTemplateVersion(agents, skill, onboarding string) string {
	return workflowTemplateContentVersion(workflowKitTemplateVersion, agents, skill, onboarding)
}

func effectiveWorkflowKitTemplateVersionForConfig(t *settings.WorkflowKitTemplatesConfig) string {
	agents, skill, onboarding := effectiveWorkflowKitTemplateSources(t)
	guide := effectiveWorkflowGuideTemplateSource(t)
	return workflowTemplateContentVersion(workflowKitTemplateVersion, agents, skill, onboarding, guide)
}

func effectiveWorkflowGuideTemplateSource(t *settings.WorkflowKitTemplatesConfig) string {
	if t != nil && strings.TrimSpace(t.WorkflowGuideMD) != "" {
		return t.WorkflowGuideMD
	}
	return defaultWorkflowGuideTemplate
}

func effectiveWorkflowGuideTemplateVersion(source string) string {
	return workflowTemplateContentVersion(workflowGuideTemplateVersion, source)
}

// normalizeWorkflowKitTemplatesConfig trims empty fields and drops values that
// match the embedded defaults, keeping overrides minimal and idempotent.
func normalizeWorkflowKitTemplatesConfig(t *settings.WorkflowKitTemplatesConfig) *settings.WorkflowKitTemplatesConfig {
	if t == nil {
		return nil
	}
	out := &settings.WorkflowKitTemplatesConfig{}
	if v := t.AGENTSMD; strings.TrimSpace(v) != "" && strings.TrimSpace(v) != strings.TrimSpace(defaultWorkflowKitAgentsTemplate) {
		out.AGENTSMD = v
	}
	if v := t.SkillMD; strings.TrimSpace(v) != "" && strings.TrimSpace(v) != strings.TrimSpace(defaultWorkflowKitSkillTemplate) {
		out.SkillMD = v
	}
	if v := t.OnboardingMD; strings.TrimSpace(v) != "" && strings.TrimSpace(v) != strings.TrimSpace(defaultWorkflowKitOnboardingTemplate) {
		out.OnboardingMD = v
	}
	if v := t.WorkflowGuideMD; strings.TrimSpace(v) != "" && strings.TrimSpace(v) != strings.TrimSpace(defaultWorkflowGuideTemplate) {
		out.WorkflowGuideMD = v
	}
	if out.IsZero() {
		return nil
	}
	return out
}

func sampleWorkflowKitTemplateData() map[string]any {
	return map[string]any{
		"project_id":                  "demo",
		"project_name":                "Demo Project",
		"project_display":             "Demo Project",
		"repo":                        "owner/repo",
		"bot_at":                      "@agent-bot",
		"workflow_state":              "已启用",
		"branch_prefix":               "forgeagent/",
		"mention_text":                "`@agent-bot`",
		"command_text":                "`/agent`",
		"trigger_label_text":          "`ai-assist`",
		"start_command_text":          "`start-design`",
		"confirm_command_text":        "`lgtm`",
		"merge_command_text":          "`lgtm`、`/merge`",
		"high_risk_text":              "`proto/`、`migrations/`",
		"design_in_progress":          settings.DefaultDesignInProgressLabel,
		"design_review":               settings.DefaultDesignReviewLabel,
		"design_approved":             settings.DefaultDesignApprovedLabel,
		"pr_review":                   settings.DefaultPRReviewLabel,
		"claim_label":                 settings.DefaultImplementationClaimLabel,
		"merge_method":                settings.DefaultPRMergeMethod,
		"auto_merge_delay":            settings.DefaultPRAutoMergeDelay,
		"impl_enabled":                true,
		"auto_merge":                  false,
		"labels_table":                "| 标签 | 颜色 | 用途 |\n|---|---|---|\n| `ai-assist` | `#008672` | 触发标签 |",
		"template_version":            workflowKitTemplateVersion + "-sample",
		"mode":                        "fresh",
		"existing_text":               "（无）",
		"files_reference":             "### AGENTS.md\n\n示例内容",
		"trigger_summary":             "`@agent-bot`、`/agent`",
		"implementation_state":        "已启用",
		"auto_merge_state":            "已启用（冷静期 5m）",
		"default_reviewer_text":       "未配置（需要人工审核的 PR 必须先指定评审人）",
		"default_reviewer_note":       "当前项目未配置默认评审人，需在 PR 上 Request Review 指定。",
		"start_commands":              "`start-design`、`/design`",
		"confirm_commands":            "`lgtm`、`设计确认`",
		"merge_commands":              "`lgtm` / `可合并` / `/merge`",
		"trigger_labels":              "`ai-assist`",
		"high_risk_paths":             "`internal/auth/`、`proto/`",
		"slash_note":                  "（`/agent`）",
		"auto_merge_node":             "自动合并冷静期 5m",
		"implementation_machine_text": "自动认领：加 `status/in-progress`、建分支/worktree、实现并创建 PR",
		"cleanup":                     true,
		"cleanup_node":                "清理分支 / 关闭 Issue",
	}
}

func renderWorkflowKitTemplate(name, source string, data map[string]any) (string, error) {
	if len(source) > settings.MaxWorkflowKitTemplateBytes {
		return "", fmt.Errorf("template %s exceeds %d bytes", name, settings.MaxWorkflowKitTemplateBytes)
	}
	tpl, err := template.New(name).Option("missingkey=error").Parse(source)
	if err != nil {
		return "", fmt.Errorf("parse template %s: %w", name, err)
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render template %s: %w", name, err)
	}
	if buf.Len() > maxRenderedWorkflowKitTemplateBytes {
		return "", fmt.Errorf("rendered template %s exceeds %d bytes", name, maxRenderedWorkflowKitTemplateBytes)
	}
	return buf.String(), nil
}

func validateWorkflowKitTemplateSource(name, source string) error {
	if len(source) > settings.MaxWorkflowKitTemplateBytes {
		return fmt.Errorf("%s exceeds %d bytes", name, settings.MaxWorkflowKitTemplateBytes)
	}
	// Reserved markers are injected by the server; custom templates must not
	// contain them so the effective version and identity stay authoritative.
	for _, reserved := range []string{"forgeagent:workflow-template", "forgeagent:onboarding"} {
		if strings.Contains(source, reserved) {
			return fmt.Errorf("%s must not contain reserved marker %q", name, reserved)
		}
	}
	if _, err := renderWorkflowKitTemplate(name, source, sampleWorkflowKitTemplateData()); err != nil {
		return err
	}
	return nil
}

func validateWorkflowKitTemplatesConfig(t *settings.WorkflowKitTemplatesConfig) error {
	if t == nil {
		return nil
	}
	if strings.TrimSpace(t.AGENTSMD) != "" {
		if err := validateWorkflowKitTemplateSource("agents_md", t.AGENTSMD); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.SkillMD) != "" {
		if err := validateWorkflowKitTemplateSource("skill_md", t.SkillMD); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.OnboardingMD) != "" {
		if err := validateWorkflowKitTemplateSource("onboarding_issue_md", t.OnboardingMD); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.WorkflowGuideMD) != "" {
		if err := validateWorkflowKitTemplateSource("workflow_guide_md", t.WorkflowGuideMD); err != nil {
			return err
		}
	}
	return nil
}

// ensureWorkflowKitMarker injects the authoritative marker when the rendered
// content does not already contain it. Skill templates place the marker after
// YAML frontmatter when present.
func ensureWorkflowKitMarker(content, marker string, afterFrontMatter bool) string {
	content = strings.TrimRight(content, "\n") + "\n"
	if strings.Contains(content, marker) {
		return content
	}
	if afterFrontMatter && strings.HasPrefix(content, "---\n") {
		if idx := strings.Index(content[len("---\n"):], "\n---\n"); idx >= 0 {
			pos := len("---\n") + idx + len("\n---\n")
			return content[:pos] + marker + "\n" + content[pos:]
		}
	}
	return marker + "\n" + content
}
