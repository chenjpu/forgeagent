package control

import (
	"context"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/gitea"
)

// GetProjectOnboarding checks project configuration and target-repo label
// readiness without modifying the repository.
func (h *connectService) GetProjectOnboarding(ctx context.Context, req *v1.GetProjectOnboardingRequest) (*v1.GetProjectOnboardingResponse, error) {
	if _, err := requireRole(ctx, auth.RoleViewer); err != nil {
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
	kitLabels := workflowKitLabelsForProject(p)
	resp := &v1.GetProjectOnboardingResponse{
		ProjectId: projectID, CheckedAt: s.now().UTC().Format(time.RFC3339),
	}
	present := map[string]bool{}
	giteaAvailable := false
	var giteaErr error
	token, _, credErr := resolveBotCredential(p)
	if credErr == nil {
		if gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo); err == nil {
			callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			labels, listErr := gc.ListRepoLabels(callCtx)
			cancel()
			if listErr == nil {
				giteaAvailable = true
				for _, l := range labels {
					present[strings.ToLower(strings.TrimSpace(l.Name))] = true
				}
			} else {
				giteaErr = listErr
				s.logf("control: onboarding list labels failed project=%s: %v", projectID, listErr)
			}
		} else {
			giteaErr = err
		}
	} else {
		giteaErr = credErr
	}
	resp.GiteaAvailable = giteaAvailable
	missing := make([]string, 0)
	for _, l := range kitLabels {
		ok := giteaAvailable && present[strings.ToLower(strings.TrimSpace(l.name))]
		if giteaAvailable && !ok {
			missing = append(missing, l.name)
		}
		resp.Labels = append(resp.Labels, &v1.OnboardingLabel{
			Name: l.name, Color: l.color, Description: l.description, Present: ok,
		})
	}
	sort.Strings(missing)
	addCheck := func(key string, ok bool, msg string) {
		resp.Checks = append(resp.Checks, &v1.OnboardingCheck{Key: key, Ok: ok, Message: msg})
	}
	addCheck("bot_credential", credErr == nil, func() string {
		if credErr != nil {
			return "未配置有效的 Bot/Operator Gitea 凭据"
		}
		if strings.TrimSpace(p.BotUsername) == "" {
			return "已配置凭据，但未设置配置项 bot_username（至少需配置凭据）"
		}
		return "Bot 凭据与 bot_username 已配置"
	}())
	workflowOK := p.Workflow != nil && p.Workflow.Enabled
	addCheck("workflow", workflowOK, map[bool]string{true: "评审闭环已启用", false: "评审闭环未启用"}[workflowOK])
	implEnabled := p.Workflow != nil && p.Workflow.Implementation != nil && p.Workflow.Implementation.Enabled
	publishOK := !implEnabled || p.Publish.Enabled
	addCheck("publish", publishOK, func() string {
		if !publishOK {
			return "已启用 AI 实现，但未开启 publish.enabled，无法创建分支/PR"
		}
		return "发布配置满足当前 workflow"
	}())
	trig := p.Triggers
	hasTrigger := len(trig.MentionNames) > 0 || len(trig.SlashCommands) > 0 || len(trig.Labels) > 0 ||
		trig.OnAssign || trig.OnReviewRequest || trig.OnPROpen || trig.OnPRSync
	addCheck("triggers", hasTrigger, map[bool]string{true: "已配置触发方式", false: "未配置 mention / slash / label / 事件触发"}[hasTrigger])
	giteaOK := giteaAvailable
	giteaMsg := "目标仓库标签已读取"
	if !giteaOK {
		giteaMsg = "无法读取目标仓库标签，请检查 Gitea 地址、仓库与凭据"
		if giteaErr != nil && strings.TrimSpace(giteaErr.Error()) != "" {
			// keep detail generic; avoid leaking token
		}
	}
	addCheck("gitea_labels", giteaOK, giteaMsg)
	labelsOK := giteaAvailable && len(missing) == 0
	labelsMsg := "工作流标签齐全"
	if !giteaAvailable {
		labelsMsg = "未能检查工作流标签"
	} else if len(missing) > 0 {
		labelsMsg = "缺少标签: " + strings.Join(missing, ", ")
	}
	addCheck("labels", labelsOK, labelsMsg)
	return resp, nil
}

// CreateMissingProjectLabels creates missing workflow-kit labels in the
// project's Gitea repository. Existing labels are left untouched.
func (h *connectService) CreateMissingProjectLabels(ctx context.Context, req *v1.CreateMissingProjectLabelsRequest) (*v1.CreateMissingProjectLabelsResponse, error) {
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
	token, _, err := resolveBotCredential(p)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "bot credential unavailable: "+err.Error())
	}
	gc, err := gitea.NewClient(p.GiteaURL, token, p.Repo)
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, err.Error())
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	existingLabels, err := gc.ListRepoLabels(callCtx)
	if err != nil {
		s.logf("control: onboarding list labels before create failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list repository labels")
	}
	existing := map[string]bool{}
	for _, l := range existingLabels {
		existing[strings.ToLower(strings.TrimSpace(l.Name))] = true
	}
	resp := &v1.CreateMissingProjectLabelsResponse{
		ProjectId: projectID, CheckedAt: s.now().UTC().Format(time.RFC3339),
	}
	for _, l := range workflowKitLabelsForProject(p) {
		key := strings.ToLower(strings.TrimSpace(l.name))
		if existing[key] {
			resp.Existing = append(resp.Existing, l.name)
			continue
		}
		if _, err := gc.CreateLabel(callCtx, l.name, l.color, l.description); err != nil {
			s.logf("control: create onboarding label failed project=%s label=%s: %v", projectID, l.name, err)
			resp.Failed = append(resp.Failed, l.name)
			continue
		}
		existing[key] = true
		resp.Created = append(resp.Created, l.name)
	}
	s.audit(ctx, "project.onboarding.labels", "project:"+projectID,
		"created="+strings.Join(resp.Created, ",")+" failed="+strings.Join(resp.Failed, ","))
	s.logf("control: onboarding labels project=%s created=%d existing=%d failed=%d",
		projectID, len(resp.Created), len(resp.Existing), len(resp.Failed))
	return resp, nil
}
