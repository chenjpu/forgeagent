package control

import (
	"context"
	"fmt"
	"strings"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/settings"
)

func workflowKitTemplateSetFromConfig(c *settings.WorkflowKitTemplatesConfig) *v1.WorkflowKitTemplateSet {
	if c == nil {
		return &v1.WorkflowKitTemplateSet{}
	}
	return &v1.WorkflowKitTemplateSet{
		AgentsMd:          c.AGENTSMD,
		SkillMd:           c.SkillMD,
		OnboardingIssueMd: c.OnboardingMD,
		WorkflowGuideMd:   c.WorkflowGuideMD,
	}
}

func workflowKitDefaultsSet() *v1.WorkflowKitTemplateSet {
	return &v1.WorkflowKitTemplateSet{
		AgentsMd:          defaultWorkflowKitAgentsTemplate,
		SkillMd:           defaultWorkflowKitSkillTemplate,
		OnboardingIssueMd: defaultWorkflowKitOnboardingTemplate,
		WorkflowGuideMd:   defaultWorkflowGuideTemplate,
	}
}

func (h *connectService) GetWorkflowKitTemplates(ctx context.Context, _ *v1.GetWorkflowKitTemplatesRequest) (*v1.GetWorkflowKitTemplatesResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	doc, _, err := h.s.loadDoc()
	if err != nil {
		h.s.logf("control: load platform config for workflow templates failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	override := doc.WorkflowKitTemplates
	return &v1.GetWorkflowKitTemplatesResponse{
		Revision:                doc.Revision,
		Override:                workflowKitTemplateSetFromConfig(override),
		Defaults:                workflowKitDefaultsSet(),
		EffectiveVersion:        effectiveWorkflowKitTemplateVersionForConfig(override),
		AgentsOverridden:        override != nil && strings.TrimSpace(override.AGENTSMD) != "",
		SkillOverridden:         override != nil && strings.TrimSpace(override.SkillMD) != "",
		OnboardingOverridden:    override != nil && strings.TrimSpace(override.OnboardingMD) != "",
		WorkflowGuideOverridden: override != nil && strings.TrimSpace(override.WorkflowGuideMD) != "",
	}, nil
}

func (h *connectService) UpdateWorkflowKitTemplates(ctx context.Context, req *v1.UpdateWorkflowKitTemplatesRequest) (*v1.UpdateWorkflowKitTemplatesResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	s := h.s
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if expected := req.GetExpectedRevision(); expected > 0 && expected != doc.Revision {
		return nil, connectErr(connect.CodeFailedPrecondition, "platform config revision changed; reload and retry")
	}
	in := &settings.WorkflowKitTemplatesConfig{
		AGENTSMD:        req.GetAgentsMd(),
		SkillMD:         req.GetSkillMd(),
		OnboardingMD:    req.GetOnboardingIssueMd(),
		WorkflowGuideMD: req.GetWorkflowGuideMd(),
	}
	if err := validateWorkflowKitTemplatesConfig(in); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	in = normalizeWorkflowKitTemplatesConfig(in)
	doc.WorkflowKitTemplates = in
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		s.logf("control: save workflow kit templates failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to save platform config")
	}
	s.audit(ctx, "config.workflow_kit_templates.update", "config:workflow_kit_templates",
		fmt.Sprintf("revision=%d overridden=%t/%t/%t/%t", saved.Revision,
			saved.WorkflowKitTemplates != nil && strings.TrimSpace(saved.WorkflowKitTemplates.AGENTSMD) != "",
			saved.WorkflowKitTemplates != nil && strings.TrimSpace(saved.WorkflowKitTemplates.SkillMD) != "",
			saved.WorkflowKitTemplates != nil && strings.TrimSpace(saved.WorkflowKitTemplates.OnboardingMD) != "",
			saved.WorkflowKitTemplates != nil && strings.TrimSpace(saved.WorkflowKitTemplates.WorkflowGuideMD) != ""))
	return &v1.UpdateWorkflowKitTemplatesResponse{
		Revision:         saved.Revision,
		Override:         workflowKitTemplateSetFromConfig(saved.WorkflowKitTemplates),
		EffectiveVersion: effectiveWorkflowKitTemplateVersionForConfig(saved.WorkflowKitTemplates),
	}, nil
}

func (h *connectService) ResetWorkflowKitTemplate(ctx context.Context, req *v1.ResetWorkflowKitTemplateRequest) (*v1.ResetWorkflowKitTemplateResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	key := strings.ToLower(strings.TrimSpace(req.GetTemplate()))
	switch key {
	case "", "all", "agents_md", "skill_md", "onboarding_issue_md", "workflow_guide_md":
	default:
		return nil, connectErr(connect.CodeInvalidArgument, "template must be agents_md, skill_md, onboarding_issue_md, workflow_guide_md or empty")
	}
	s := h.s
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	doc, _, err := s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	if expected := req.GetExpectedRevision(); expected > 0 && expected != doc.Revision {
		return nil, connectErr(connect.CodeFailedPrecondition, "platform config revision changed; reload and retry")
	}
	cur := &settings.WorkflowKitTemplatesConfig{}
	if doc.WorkflowKitTemplates != nil {
		*cur = *doc.WorkflowKitTemplates
	}
	switch key {
	case "", "all":
		cur = &settings.WorkflowKitTemplatesConfig{}
	case "agents_md":
		cur.AGENTSMD = ""
	case "skill_md":
		cur.SkillMD = ""
	case "onboarding_issue_md":
		cur.OnboardingMD = ""
	case "workflow_guide_md":
		cur.WorkflowGuideMD = ""
	}
	doc.WorkflowKitTemplates = normalizeWorkflowKitTemplatesConfig(cur)
	saved, err := s.backend.SavePlatformConfig(doc)
	if err != nil {
		s.logf("control: reset workflow kit template failed: %v", err)
		return nil, connectErr(connect.CodeUnavailable, "failed to save platform config")
	}
	s.audit(ctx, "config.workflow_kit_templates.reset", "config:workflow_kit_templates",
		fmt.Sprintf("revision=%d template=%s", saved.Revision, key))
	return &v1.ResetWorkflowKitTemplateResponse{
		Revision:         saved.Revision,
		Override:         workflowKitTemplateSetFromConfig(saved.WorkflowKitTemplates),
		EffectiveVersion: effectiveWorkflowKitTemplateVersionForConfig(saved.WorkflowKitTemplates),
	}, nil
}

func (h *connectService) PreviewWorkflowKitTemplate(ctx context.Context, req *v1.PreviewWorkflowKitTemplateRequest) (*v1.PreviewWorkflowKitTemplateResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(req.GetProjectId())
	if projectID == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "project id is required")
	}
	doc, _, err := h.s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	idx := findProject(&doc, projectID)
	if idx < 0 {
		return nil, connectErr(connect.CodeNotFound, "project not found")
	}
	in := &settings.WorkflowKitTemplatesConfig{
		AGENTSMD:        req.GetAgentsMd(),
		SkillMD:         req.GetSkillMd(),
		OnboardingMD:    req.GetOnboardingIssueMd(),
		WorkflowGuideMD: req.GetWorkflowGuideMd(),
	}
	if err := validateWorkflowKitTemplatesConfig(in); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	in = normalizeWorkflowKitTemplatesConfig(in)
	version, files, err := previewWorkflowKitProject(doc.Projects[idx], in, h.s.now())
	if err != nil {
		h.s.logf("control: preview workflow kit templates failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeInternal, "failed to render workflow kit preview")
	}
	resp := &v1.PreviewWorkflowKitTemplateResponse{EffectiveVersion: version}
	for _, f := range files {
		resp.Files = append(resp.Files, &v1.WorkflowKitPreviewFile{
			Path: f.Path, Content: f.Content, Description: f.Description,
		})
	}
	return resp, nil
}
