package control

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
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

const onboardingMarkerPrefix = "<!-- forgeagent:onboarding"

func onboardingIssueMarker(projectID, templateVersion string) string {
	return fmt.Sprintf("<!-- forgeagent:onboarding project=%s template=%s -->", projectID, templateVersion)
}

// onboardingIssueMarkerPrefix matches onboarding issues across template
// versions so upgrading the workflow kit reuses the existing issue instead of
// creating a duplicate.
func onboardingIssueMarkerPrefix(projectID string) string {
	return fmt.Sprintf("%s project=%s ", onboardingMarkerPrefix, projectID)
}

func detectOnboardingMode(existing []string) string {
	hasAgents := false
	hasSkill := false
	for _, path := range existing {
		switch path {
		case "AGENTS.md":
			hasAgents = true
		case ".opencode/skills/forgeagent-workflow/SKILL.md":
			hasSkill = true
		}
	}
	if len(existing) == 0 {
		return "fresh"
	}
	if hasAgents && hasSkill {
		return "existing"
	}
	return "partial"
}

func buildOnboardingIssueBody(p settings.Project, kit workflowKit, mode string, existing []string, existingMarkers map[string]bool) (string, error) {
	display := strings.TrimSpace(p.Name)
	if display == "" {
		display = p.ID
	}
	existingText := "（无）"
	if len(existing) > 0 {
		parts := make([]string, 0, len(existing))
		for _, path := range existing {
			if existingMarkers[path] {
				parts = append(parts, "- `"+path+"`（已有 ForgeAgent template marker）")
			} else {
				parts = append(parts, "- `"+path+"`（已有项目文件）")
			}
		}
		existingText = strings.Join(parts, "\n")
	}
	var filesRef strings.Builder
	for _, f := range kit.Files {
		fmt.Fprintf(&filesRef, "### %s\n\n", f.Path)
		if strings.TrimSpace(f.Description) != "" {
			fmt.Fprintf(&filesRef, "%s\n\n", f.Description)
		}
		fmt.Fprintf(&filesRef, "~~~text\n%s\n~~~\n\n", strings.TrimRight(f.Content, "\n"))
	}
	source := kit.onboardingTemplate
	if strings.TrimSpace(source) == "" {
		source = defaultWorkflowKitOnboardingTemplate
	}
	data := map[string]any{
		"project_id":       p.ID,
		"project_display":  display,
		"repo":             strings.TrimSpace(p.Repo),
		"template_version": kit.TemplateVersion,
		"mode":             mode,
		"existing_text":    existingText,
		"files_reference":  strings.TrimRight(filesRef.String(), "\n"),
	}
	body, err := renderWorkflowKitTemplate("onboarding-issue.md", source, data)
	if err != nil {
		return "", err
	}
	marker := onboardingIssueMarker(p.ID, kit.TemplateVersion)
	return ensureWorkflowKitMarker(body, marker, false), nil
}

// StartProjectOnboarding creates or reuses an onboarding Issue in the target
// repo and publishes an onboarding event for a worker to adapt the templates
// and open a PR.
func (h *connectService) StartProjectOnboarding(ctx context.Context, req *v1.StartProjectOnboardingRequest) (*v1.StartProjectOnboardingResponse, error) {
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
	if !p.Publish.Enabled {
		return nil, connectErr(connect.CodeFailedPrecondition, "publish.enabled is required for AI onboarding PR")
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
	labels, err := gc.ListRepoLabels(callCtx)
	if err != nil {
		s.logf("control: onboarding start list labels failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to list repository labels")
	}
	present := map[string]bool{}
	for _, l := range labels {
		present[strings.ToLower(strings.TrimSpace(l.Name))] = true
	}
	var missing []string
	for _, l := range workflowKitLabelsForProject(p) {
		if !present[strings.ToLower(strings.TrimSpace(l.name))] {
			missing = append(missing, l.name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, connectErr(connect.CodeFailedPrecondition, "missing repository labels: "+strings.Join(missing, ", "))
	}
	repo, err := gc.GetRepository(callCtx)
	if err != nil {
		s.logf("control: onboarding start get repo failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to read repository metadata")
	}
	defaultBranch := strings.TrimSpace(repo.DefaultBranch)
	candidateFiles := []string{
		"AGENTS.md", "CLAUDE.md",
		".opencode/skills/forgeagent-workflow/SKILL.md",
		"opencode.json", "opencode.jsonc",
		".gitea/ISSUE_TEMPLATE/task.md", ".gitea/ISSUE_TEMPLATE/bug_report.md",
		".gitea/PULL_REQUEST_TEMPLATE.md",
		".github/ISSUE_TEMPLATE/task.md", ".github/ISSUE_TEMPLATE/bug_report.md",
		".github/PULL_REQUEST_TEMPLATE.md",
	}
	existing := make([]string, 0)
	existingMarkers := map[string]bool{}
	for _, path := range candidateFiles {
		content, found, err := gc.GetFileContent(callCtx, path, defaultBranch)
		if err != nil {
			s.logf("control: onboarding inspect file project=%s path=%s: %v", projectID, path, err)
			continue
		}
		if !found {
			continue
		}
		existing = append(existing, path)
		if strings.Contains(content, "forgeagent:workflow-template") {
			existingMarkers[path] = true
		}
	}
	mode := detectOnboardingMode(existing)
	kit, err := buildWorkflowKitWithTemplates(p, doc.WorkflowKitTemplates, s.now())
	if err != nil {
		s.logf("control: onboarding build workflow kit failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to render workflow kit templates")
	}
	markerPrefix := onboardingIssueMarkerPrefix(projectID)
	var issue *gitea.Issue
	reused := false
	for page := 1; page <= 5 && issue == nil; page++ {
		issues, listErr := gc.ListIssues(callCtx, page, 100)
		if listErr != nil {
			break
		}
		if len(issues) == 0 {
			break
		}
		for i := range issues {
			if strings.Contains(issues[i].Body, markerPrefix) {
				issue = &issues[i]
				reused = true
				break
			}
		}
	}
	body, err := buildOnboardingIssueBody(p, kit, mode, existing, existingMarkers)
	if err != nil {
		s.logf("control: onboarding render issue body failed project=%s: %v", projectID, err)
		return nil, connectErr(connect.CodeUnavailable, "failed to render onboarding issue")
	}
	if issue == nil {
		display := strings.TrimSpace(p.Name)
		if display == "" {
			display = p.ID
		}
		created, createErr := gc.CreateIssue(callCtx, "[ForgeAgent] 项目接入："+display, body)
		if createErr != nil {
			s.logf("control: onboarding create issue failed project=%s: %v", projectID, createErr)
			return nil, connectErr(connect.CodeUnavailable, "failed to create onboarding issue")
		}
		issue = created
	} else if strings.TrimSpace(issue.Body) != strings.TrimSpace(body) {
		if editErr := gc.EditIssueBody(callCtx, issue.Number, body); editErr != nil {
			s.logf("control: onboarding update issue failed project=%s issue=%d: %v", projectID, issue.Number, editErr)
		} else {
			issue.Body = body
		}
	}
	if issue.HTMLURL == "" && issue.Number > 0 {
		issue.HTMLURL = fmt.Sprintf("%s/%s/issues/%d", strings.TrimRight(p.GiteaURL, "/"), strings.Trim(p.Repo, "/"), issue.Number)
	}
	now := s.now().UTC()
	delivery := fmt.Sprintf("onboarding-%d-%d", now.UnixNano(), s.replay.Add(1))
	b := event.Event{
		Schema: event.SchemaV1, Delivery: delivery, Provider: event.ProviderGitea,
		Project: p.ID, Repo: p.Repo, Domain: event.DomainIssue, Number: issue.Number,
		Kind: "onboarding", Action: "start", Actor: requestedByFromContext(ctx),
		URL: issue.HTMLURL, TS: now.Format(time.RFC3339),
	}
	if err := b.Validate(); err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid onboarding event: "+err.Error())
	}
	raw, _ := json.Marshal(b)
	subject := b.SubjectForPrefix(s.cfg.KVPrefix)
	pubCtx, pubCancel := context.WithTimeout(ctx, s.cfg.PublishDeadline())
	defer pubCancel()
	if err := s.pub.Publish(pubCtx, subject, raw); err != nil {
		s.logf("control: onboarding publish failed project=%s subject=%s delivery=%s: %v", projectID, subject, delivery, err)
		_ = s.backend.AddEvent(state.HookEvent{
			Time: now.Format(time.RFC3339Nano), Project: b.Project, Delivery: b.Delivery,
			Event: "onboarding", Status: "error", Reason: "failed to publish onboarding",
			Subject: subject, Kind: b.Kind, Action: b.Action, Domain: b.Domain, Number: b.Number, URL: b.URL,
		})
		return nil, connectErr(connect.CodeUnavailable, "failed to publish onboarding event")
	}
	_ = s.backend.AddEvent(state.HookEvent{
		Time: now.Format(time.RFC3339Nano), Project: b.Project, Delivery: b.Delivery,
		Event: "onboarding", Status: "accepted", Reason: "project onboarding", Subject: subject,
		Actor: b.Actor, Kind: b.Kind, Action: b.Action, Domain: b.Domain, Number: b.Number, URL: b.URL,
	})
	s.audit(ctx, "project.onboarding.start", "project:"+projectID,
		fmt.Sprintf("issue=%d mode=%s reused=%t delivery=%s", issue.Number, mode, reused, delivery))
	s.logf("control: onboarding started project=%s issue=%d mode=%s reused=%t delivery=%s", projectID, issue.Number, mode, reused, delivery)
	return &v1.StartProjectOnboardingResponse{
		ProjectId: projectID, IssueNumber: int32(issue.Number), IssueUrl: issue.HTMLURL,
		Mode: mode, ExistingFiles: existing, ReusedIssue: reused, Delivery: delivery,
	}, nil
}
