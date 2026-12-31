package worker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/designrules"
	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

const implementationInProgressLabel = "status/in-progress"

type workflowDecision struct {
	Handled      bool
	Triggered    bool
	Action       string // design_start / design_review / design_approve / issue_implement / pr_repair
	Round        int
	Instructions []string
	NewComments  []gitea.Comment
	MaxCommentID int64
	// ImplementationOwner/ClaimLabel/DesignCommentID describe the approved
	// design and deterministic claim lock for issue_implement.
	ImplementationOwner string
	ClaimLabel          string
	DesignCommentID     int64
	// ApprovalCommentID/Actor identify the human confirmation comment that
	// deterministically approves the current design round. ReplayApproval is
	// set when a manual replay updates the existing approval reply in place
	// instead of recording a new approval.
	ApprovalCommentID int64
	ApprovalActor     string
	ReplayApproval    bool

	PreLabelsAdd     []string
	PreLabelsRemove  []string
	PostLabelsAdd    []string
	PostLabelsRemove []string
	Placeholder      bool
	EditPlaceholder  bool

	// PR feedback cursor updates persisted after a successful turn.
	LastReviewID        int64
	LastReviewCommentID int64
	// ClearDeferredFeedback is applied only after a model turn succeeds; the
	// deferred feedback was included in that turn's instructions.
	ClearDeferredFeedback bool

	// Reason is a deterministic detail explaining why a handled workflow event
	// finished without a model turn or merge (for example "no designated
	// reviewers" or "checks not successful: failure"). It is persisted in the
	// processed marker as "workflow_handled: <reason>".
	Reason string
	// Reply is an optional deterministic notice posted back to the resource
	// (for example when a merge command cannot be honored). It is posted only
	// when the workflow handled the event without triggering a model turn.
	Reply string
	// ActionTaken marks deterministic workflow events that actually performed
	// an action (for example a guarded merge or high-risk escalation) without
	// invoking the model. Such events are not ignored/skipped outcomes.
	ActionTaken bool
}

func workflowEnabled(p *ProjectConfig) bool {
	return p != nil && p.Workflow != nil && p.Workflow.Enabled
}

func implementationEnabled(p *ProjectConfig) bool {
	return workflowEnabled(p) && p.Workflow.Implementation != nil &&
		p.Workflow.Implementation.Enabled && p.Publish.Enabled
}

func implementationClaimLabel(p *ProjectConfig) string {
	if p != nil && p.Workflow != nil && p.Workflow.Implementation != nil {
		if label := strings.TrimSpace(p.Workflow.Implementation.ClaimLabel); label != "" {
			return label
		}
	}
	return settings.DefaultImplementationClaimLabel
}

func singleAssignee(issue *gitea.Issue) (string, bool) {
	if issue == nil || len(issue.Assignees) != 1 {
		return "", false
	}
	login := strings.TrimSpace(issue.Assignees[0].Login)
	if login == "" {
		return "", false
	}
	return login, true
}

func mergedLabels(issue *gitea.Issue, pr *gitea.PullRequest) []gitea.Label {
	var out []gitea.Label
	seen := map[string]bool{}
	add := func(ls []gitea.Label) {
		for _, l := range ls {
			key := strings.ToLower(strings.TrimSpace(l.Name))
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, l)
		}
	}
	if issue != nil {
		add(issue.Labels)
	}
	if pr != nil {
		add(pr.Labels)
	}
	return out
}

func hasLabel(labels []gitea.Label, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), name) {
			return true
		}
	}
	return false
}

func labelNames(labels []gitea.Label) string {
	if len(labels) == 0 {
		return "(none)"
	}
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		names = append(names, strings.TrimSpace(l.Name))
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func assigneeNames(issue *gitea.Issue, pr *gitea.PullRequest) string {
	var names []string
	seen := map[string]bool{}
	add := func(users []gitea.User) {
		for _, u := range users {
			login := strings.TrimSpace(u.Login)
			if login == "" || seen[strings.ToLower(login)] {
				continue
			}
			seen[strings.ToLower(login)] = true
			names = append(names, login)
		}
	}
	if issue != nil {
		add(issue.Assignees)
	}
	if pr != nil {
		add(pr.Assignees)
	}
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

func maxCommentID(comments []gitea.Comment) int64 {
	var max int64
	for _, c := range comments {
		if c.ID > max {
			max = c.ID
		}
	}
	return max
}

// isWorkflowParticipant verifies the actor is a human project participant.
// Issue/PR authors, assignees and requested reviewers are participants;
// collaborators with write/admin/owner permission are also accepted.
func (s *Supervisor) isWorkflowParticipant(ctx context.Context, gc *gitea.Client, project *ProjectConfig, actor string, issue *gitea.Issue, pr *gitea.PullRequest) (bool, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return false, nil
	}
	if strings.EqualFold(actor, project.BotUsername) {
		return false, nil
	}
	if strings.EqualFold(actor, "reconcile") {
		return true, nil
	}
	if issue != nil && strings.EqualFold(strings.TrimSpace(issue.User.Login), actor) {
		return true, nil
	}
	if pr != nil {
		if strings.EqualFold(strings.TrimSpace(pr.User.Login), actor) {
			return true, nil
		}
		for _, u := range pr.RequestedReviewers {
			if strings.EqualFold(strings.TrimSpace(u.Login), actor) {
				return true, nil
			}
		}
	}
	if issue != nil {
		for _, u := range issue.Assignees {
			if strings.EqualFold(strings.TrimSpace(u.Login), actor) {
				return true, nil
			}
		}
	}
	if pr != nil {
		for _, u := range pr.Assignees {
			if strings.EqualFold(strings.TrimSpace(u.Login), actor) {
				return true, nil
			}
		}
	}
	if project.Workflow == nil || !project.Workflow.ParticipantsOnly {
		return true, nil
	}
	perm, err := gc.CollaboratorPermission(ctx, actor)
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case "owner", "admin", "write", "push":
		return true, nil
	default:
		return false, nil
	}
}

func (s *Supervisor) evaluateWorkflow(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource) (*workflowDecision, error) {
	if !workflowEnabled(project) {
		return nil, nil
	}
	// Commit status webhooks are system-driven CI events; their sender is a CI
	// bot rather than a repository participant. They only re-evaluate the
	// deterministic PR workflow guards.
	allowed := b.Domain == event.DomainPR && (b.Kind == "status" || isMergeDueEvent(b))
	var err error
	if !allowed {
		allowed, err = s.isWorkflowParticipant(ctx, gc, project, b.Actor, res.issue, res.pr)
		if err != nil {
			return nil, err
		}
	}
	if !allowed {
		s.logf("worker: workflow ignored non-participant key=%s actor=%s kind=%s action=%s", b.Key(), b.Actor, b.Kind, b.Action)
		// Advance only the conversation cursor for ignored human comments so
		// they are not re-evaluated as actionable later.
		if b.Domain == event.DomainIssue {
			if max := maxCommentID(res.comments); max > rec.LastCommentID {
				rec.LastCommentID = max
			}
		}
		return &workflowDecision{
			Handled: true, Triggered: false, MaxCommentID: maxCommentID(res.comments),
			Reason: "actor is not a project participant",
		}, nil
	}
	if b.Domain == event.DomainPR {
		return s.evaluatePRWorkflow(ctx, gc, project, b, res, rec)
	}
	return s.evaluateDesignWorkflow(ctx, gc, project, b, res, rec)
}

func bodyAddressedToBot(project *ProjectConfig, body string) bool {
	if project == nil {
		return false
	}
	names := append([]string(nil), project.Triggers.MentionNames...)
	if bot := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(project.BotUsername)), "@"); bot != "" {
		names = append(names, "@"+bot)
	}
	for _, name := range names {
		if containsMention(body, name) {
			return true
		}
	}
	for _, cmd := range project.Triggers.SlashCommands {
		if containsSlashCommand(body, cmd) {
			return true
		}
	}
	return false
}

func commentAddressedToBot(project *ProjectConfig, c gitea.Comment) bool {
	return bodyAddressedToBot(project, c.Body)
}

func (s *Supervisor) evaluateDesignWorkflow(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource) (*workflowDecision, error) {
	cfg := project.Workflow.Design
	maxID := maxCommentID(res.comments)
	dec := &workflowDecision{Handled: true, MaxCommentID: maxID}
	if cfg == nil {
		return dec, nil
	}
	labels := mergedLabels(res.issue, nil)
	issue := res.issue
	approved := hasLabel(labels, cfg.ApprovedLabel)
	review := hasLabel(labels, cfg.ReviewLabel)
	inProgress := hasLabel(labels, cfg.InProgressLabel)
	implLocked := len(issue.Assignees) > 0 || hasLabel(labels, implementationInProgressLabel)
	replayTarget, hasReplayTarget := findReplayTargetComment(res.comments, b, project.BotUsername)
	replayDesign := b.Replay && (rec.DesignRound > 0 || rec.DesignCommentID > 0 || rec.DesignPlaceholderID > 0 || hasReplayTarget)

	if issue.State != "" && !strings.EqualFold(issue.State, "open") {
		dec.Reason = "issue is already closed"
		return dec, nil
	}
	// Approved (or implementation-locked) issues are outside the design loop.
	if approved || (implLocked && !inProgress && !review) {
		if maxID > rec.LastCommentID {
			rec.LastCommentID = maxID
		}
		rec.DesignPhase = "approved"
		if approved && rec.ApprovedAt == "" {
			rec.ApprovedBy = strings.TrimSpace(b.Actor)
			rec.ApprovedAt = s.now().UTC().Format(time.RFC3339)
			rec.ApprovedRound = rec.DesignRound
			rec.ApprovedDesignCommentID = rec.DesignCommentID
		}
		if approved && rec.DesignCommentID > 0 {
			s.syncIssueDesignSummary(ctx, gc, project, b, rec)
		}
		// Replaying the approval event updates its confirmation comment in
		// place (or recreates it if deleted) without recording a new approval.
		if approved && b.Replay && rec.ApprovedReplyCommentID > 0 &&
			((hasReplayTarget && replayTarget.ID == rec.ApprovedReplyCommentID) ||
				(b.ReplyCommentID > 0 && b.ReplyCommentID == rec.ApprovedReplyCommentID)) {
			dec.Action = "design_approve"
			dec.ApprovalCommentID = rec.ApprovedCommentID
			dec.ApprovalActor = rec.ApprovedBy
			dec.ReplayApproval = true
			dec.PreLabelsAdd = []string{cfg.ApprovedLabel}
			dec.PreLabelsRemove = []string{cfg.ReviewLabel, cfg.InProgressLabel}
			return dec, nil
		}
		if approved {
			if impl := s.issueImplementationDecision(project, b, res, rec); impl != nil {
				return impl, nil
			}
			dec.Reason = "design approved; no automatic implementation started"
		} else {
			dec.Reason = "issue is already locked for implementation"
		}
		return dec, nil
	}
	if inProgress && !review {
		// Another design/revision turn is currently active or stalled; do not
		// start a duplicate design.
		dec.Reason = "design already in progress"
		return dec, nil
	}

	newHuman := make([]gitea.Comment, 0)
	for _, c := range res.comments {
		if c.ID <= rec.LastCommentID || isBotComment(c, project.BotUsername) {
			continue
		}
		newHuman = append(newHuman, c)
	}
	addressedHuman := make([]gitea.Comment, 0, len(newHuman))
	addressedIDs := make(map[int64]bool, len(newHuman))
	for _, c := range newHuman {
		if commentAddressedToBot(project, c) {
			addressedHuman = append(addressedHuman, c)
			addressedIDs[c.ID] = true
		}
	}
	ignoredHuman := make([]state.DeferredFeedback, 0, len(newHuman)-len(addressedHuman))
	for _, c := range newHuman {
		if !addressedIDs[c.ID] {
			ignoredHuman = append(ignoredHuman, deferredFromComment(c))
		}
	}
	mentionTriggered := false
	for _, c := range newHuman {
		for _, name := range append(append([]string(nil), project.Triggers.MentionNames...), mentionName(project.BotUsername)) {
			if containsMention(c.Body, name) {
				mentionTriggered = true
			}
		}
		for _, cmd := range project.Triggers.SlashCommands {
			if containsSlashCommand(c.Body, cmd) {
				mentionTriggered = true
			}
		}
	}
	labelTriggered := b.Kind == "label" && b.Action != "label_cleared" && hasTriggerLabel(project, labels)
	startCommands := cfg.StartCommands
	if len(startCommands) == 0 {
		startCommands = designrules.DefaultStartCommands()
	}
	startCommandTriggered := false
	for _, c := range newHuman {
		if commentAddressedToBot(project, c) && isDesignStartCommand(c.Body, startCommands) {
			startCommandTriggered = true
			break
		}
	}

	if !review {
		if !startCommandTriggered && !labelTriggered && !(b.Replay && replayDesign) {
			if mentionTriggered {
				// An ordinary @bot/slash mention is not a design request. Let
				// the generic trigger path reply/clarify without starting a
				// design round or adding design labels.
				dec.Handled = false
				dec.Triggered = false
				dec.Reason = "no design start command"
				return dec, nil
			}
			if maxID > rec.LastCommentID {
				rec.LastCommentID = maxID
			}
			rec.DeferredFeedback = appendDeferredFeedback(rec.DeferredFeedback, ignoredHuman...)
			dec.Reason = "no bot mention or trigger label"
			return dec, nil
		}
		round := rec.DesignRound + 1
		if b.Replay && replayDesign {
			round = rec.DesignRound
		}
		if round <= 0 {
			round = 1
		}
		deferred := appendDeferredFeedback(rec.DeferredFeedback, ignoredHuman...)
		rec.DeferredFeedback = deferred
		dec.ClearDeferredFeedback = len(deferred) > 0
		dec.Triggered = true
		dec.Action = "design_start"
		dec.Round = round
		dec.Placeholder = !(b.Replay && replayDesign)
		dec.EditPlaceholder = true
		dec.NewComments = addressedHuman
		if !(b.Replay && replayDesign) {
			clearApprovalState(rec)
		}
		dec.PreLabelsAdd = []string{cfg.InProgressLabel}
		dec.PostLabelsAdd = []string{cfg.ReviewLabel}
		dec.PostLabelsRemove = []string{cfg.InProgressLabel}
		var extra []string
		if b.Replay {
			extra = append(extra, "Manual replay: re-evaluate current Gitea state and update the existing bot comment in place; do not create a new comment or increment the design round.")
		}
		extra = append(extra, deferredFeedbackPromptLines(deferred, "Issue")...)
		dec.Instructions = designInstructions(project, cfg, cfg.Prompt, round, labels, assigneeNames(issue, nil), addressedHuman, rec.DesignCommentID, extra)
		return dec, nil
	}

	// Replaying a human confirmation event must re-run deterministic approval
	// even when the workflow cursor has already advanced past that comment.
	if review && b.Replay && b.TriggerCommentID > 0 {
		for i := range res.comments {
			c := res.comments[i]
			if c.ID != b.TriggerCommentID || isBotComment(c, project.BotUsername) {
				continue
			}
			if commentAddressedToBot(project, c) && isDesignConfirmation(c.Body, cfg.ConfirmCommands) {
				dec.Action = "design_approve"
				dec.NewComments = []gitea.Comment{c}
				dec.ApprovalCommentID = c.ID
				dec.ApprovalActor = strings.TrimSpace(c.User.Login)
				if dec.ApprovalActor == "" {
					dec.ApprovalActor = strings.TrimSpace(b.Actor)
				}
				dec.PreLabelsAdd = []string{cfg.ApprovedLabel}
				dec.PreLabelsRemove = []string{cfg.ReviewLabel, cfg.InProgressLabel}
				return dec, nil
			}
		}
	}
	// needs-design-review: participant review comments trigger a new revision round.
	if len(newHuman) == 0 {
		if b.Kind == "label" && b.Action != "label_cleared" && hasTriggerLabel(project, labels) {
			// explicit label re-trigger while waiting for review is ignored
		}
		if b.Replay && replayDesign {
			round := rec.DesignRound
			if round <= 0 {
				round = 1
			}
			prompt := strings.TrimSpace(cfg.ReviewPrompt)
			if prompt == "" {
				prompt = cfg.Prompt
			}
			dec.Triggered = true
			dec.Action = "design_review"
			dec.Round = round
			// Replays edit the existing design comment in place and keep the
			// same round number; no placeholder is created.
			dec.Placeholder = false
			dec.EditPlaceholder = true
			dec.ClearDeferredFeedback = len(rec.DeferredFeedback) > 0
			dec.PreLabelsRemove = []string{cfg.ReviewLabel}
			dec.PreLabelsAdd = []string{cfg.InProgressLabel}
			dec.PostLabelsAdd = []string{cfg.ReviewLabel}
			dec.PostLabelsRemove = []string{cfg.InProgressLabel}
			extra := []string{
				"Manual replay: re-evaluate current Gitea state and update the existing bot comment in place; do not create a new comment or increment the design round.",
			}
			extra = append(extra, deferredFeedbackPromptLines(rec.DeferredFeedback, "Issue")...)
			dec.Instructions = designInstructions(project, cfg, prompt, round, labels, assigneeNames(issue, nil), nil, 0, extra)
			return dec, nil
		}
		dec.Reason = "no new design review comments"
		return dec, nil
	}
	// Review comments/commands must explicitly address the bot (@mention or
	// configured slash command); bare human-to-human comments are ignored.
	if len(addressedHuman) == 0 {
		if maxID > rec.LastCommentID {
			rec.LastCommentID = maxID
		}
		rec.DeferredFeedback = appendDeferredFeedback(rec.DeferredFeedback, ignoredHuman...)
		dec.Reason = "review comments did not address the bot"
		return dec, nil
	}
	// Human confirmation in the review phase is deterministic approval: worker
	// syncs status/design-approved on the human's behalf (recording actor,
	// comment and design round) and posts a short confirmation without a
	// model call. Negative/change-request comments still enter design_review.
	if confirm, ok := designConfirmationComment(addressedHuman, cfg.ConfirmCommands); ok {
		rec.DeferredFeedback = nil
		dec.Action = "design_approve"
		dec.NewComments = addressedHuman
		dec.ApprovalCommentID = confirm.ID
		dec.ApprovalActor = confirm.User.Login
		dec.PreLabelsAdd = []string{cfg.ApprovedLabel}
		dec.PreLabelsRemove = []string{cfg.ReviewLabel, cfg.InProgressLabel}
		return dec, nil
	}
	deferred := appendDeferredFeedback(rec.DeferredFeedback, ignoredHuman...)
	rec.DeferredFeedback = deferred
	dec.ClearDeferredFeedback = len(deferred) > 0
	extra := deferredFeedbackPromptLines(deferred, "Issue")
	if project.Workflow.SemanticIntentEnabled {
		round := rec.DesignRound
		if round <= 0 {
			round = 1
		}
		prompt := strings.TrimSpace(cfg.ReviewPrompt)
		if prompt == "" {
			prompt = cfg.Prompt
		}
		dec.Triggered = true
		dec.Action = "design_agent"
		dec.Round = round
		dec.NewComments = addressedHuman
		promptRound := rec.DesignRound + 1
		if promptRound <= 0 {
			promptRound = 1
		}
		dec.Instructions = designInstructions(project, cfg, prompt, promptRound, labels, assigneeNames(issue, nil), addressedHuman, rec.DesignCommentID, extra)
		dec.Instructions = append(dec.Instructions, semanticDesignAgentInstructions(project, cfg))
		return dec, nil
	}
	round := rec.DesignRound + 1
	if round <= 0 {
		round = 1
	}
	prompt := strings.TrimSpace(cfg.ReviewPrompt)
	if prompt == "" {
		prompt = cfg.Prompt
	}
	dec.Triggered = true
	dec.Action = "design_review"
	dec.Round = round
	dec.Placeholder = true
	dec.EditPlaceholder = true
	dec.NewComments = addressedHuman
	clearApprovalState(rec)
	dec.PreLabelsRemove = []string{cfg.ReviewLabel}
	dec.PreLabelsAdd = []string{cfg.InProgressLabel}
	dec.PostLabelsAdd = []string{cfg.ReviewLabel}
	dec.PostLabelsRemove = []string{cfg.InProgressLabel}
	dec.Instructions = designInstructions(project, cfg, prompt, round, labels, assigneeNames(issue, nil), addressedHuman, rec.DesignCommentID, extra)
	return dec, nil
}

func clearApprovalState(rec *stateResource) {
	if rec == nil {
		return
	}
	rec.ApprovedBy = ""
	rec.ApprovedAt = ""
	rec.ApprovedRound = 0
	rec.ApprovedCommentID = 0
	rec.ApprovedDesignCommentID = 0
	rec.ApprovedReplyCommentID = 0
}

// handleDesignApproval deterministically synces the approval label and posts a
// short confirmation when a human explicitly confirmed the current design in a
// review-phase comment. No model session turn or implementation claim occurs.
func (s *Supervisor) handleDesignApproval(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource, wf *workflowDecision) error {
	if rec == nil || wf == nil {
		return errors.New("invalid design approval state")
	}
	if err := s.applyWorkflowLabels(ctx, gc, b, wf.PreLabelsAdd, wf.PreLabelsRemove); err != nil {
		return fmt.Errorf("apply design approval labels: %w", err)
	}
	now := s.now().UTC().Format(time.RFC3339)
	if !wf.ReplayApproval {
		rec.ApprovedBy = strings.TrimSpace(wf.ApprovalActor)
		rec.ApprovedAt = now
		rec.ApprovedRound = rec.DesignRound
		rec.ApprovedCommentID = wf.ApprovalCommentID
		rec.ApprovedDesignCommentID = rec.DesignCommentID
	}
	rec.DesignPhase = "approved"
	rec.DesignPlaceholderID = 0
	rec.ContextStage = "design:approved"
	if wf.MaxCommentID > rec.LastCommentID {
		rec.LastCommentID = wf.MaxCommentID
	}
	rec.UpdatedAt = now
	replayOf := replayOfForEvent(b)
	approvalReply := ""
	if existingID, existingBody := commentWithDelivery(res.comments, b.Delivery); existingID > 0 {
		rec.ApprovedReplyCommentID = existingID
		approvalReply = stripHiddenMarkers(existingBody)
		s.logf("worker: design approval comment already posted key=%s delivery=%s; skipping duplicate", b.Key(), b.Delivery)
	} else {
		actor := rec.ApprovedBy
		if actor == "" {
			actor = "项目参与人"
		} else {
			actor = "@" + actor
		}
		roundText := fmt.Sprintf("r%d", rec.DesignRound)
		if rec.DesignRound <= 0 {
			roundText = "当前设计"
		}
		designText := ""
		if rec.DesignCommentID > 0 {
			designText = fmt.Sprintf("（设计评论 #%d）", rec.DesignCommentID)
		}
		added := strings.Join(wf.PreLabelsAdd, ", ")
		removed := strings.Join(wf.PreLabelsRemove, ", ")
		next := "请指定负责人（assignee），虚拟员工会在负责人明确后自动认领并进入实现。"
		if implementationEnabled(project) && len(res.issue.Assignees) == 1 {
			next = "已指定负责人，虚拟员工将自动认领并进入实现（不会自动合并 PR）。"
		}
		reply := fmt.Sprintf("已确认 %s 在评论 #%d 对 %s%s 的设计确认。已同步 `%s` 并移除 `%s`。%s",
			actor, wf.ApprovalCommentID, roundText, designText, added, removed, next)
		body := buildReplyBodyWithReplay(reply, s.cfg.WorkerID, s.agentRole(), b.Delivery, "approval-"+b.Delivery, replayOf)
		commentID := int64(0)
		if target, ok := findReplayTargetComment(res.comments, b, project.BotUsername); ok && b.Replay {
			if _, err := gc.EditComment(ctx, target.ID, body); err == nil {
				commentID = target.ID
				s.logf("worker: design approval comment updated key=%s delivery=%s comment=%d replay_of=%s",
					b.Key(), b.Delivery, commentID, replayOf)
			} else if gitea.IsNotFound(err) {
				s.logf("worker: design approval replay target comment=%d missing; creating new reply", b.Key(), target.ID)
			} else {
				return fmt.Errorf("edit design approval comment: %w", err)
			}
		}
		if commentID == 0 {
			created, err := gc.CreateComment(ctx, b.Number, body)
			if err != nil {
				return fmt.Errorf("post design approval comment: %w", err)
			}
			commentID = created.ID
			s.logf("worker: design approval comment posted key=%s delivery=%s comment=%d by=%s round=%d",
				b.Key(), b.Delivery, commentID, rec.ApprovedBy, rec.DesignRound)
		}
		rec.ApprovedReplyCommentID = commentID
		approvalReply = reply
		if err := s.store.AddReply(state.ReplyRecord{
			Time: now, WorkerID: s.cfg.WorkerID, Project: b.Project, Key: b.Key(),
			Domain: b.Domain, Number: b.Number, Delivery: b.Delivery,
			SessionID: rec.SessionID, CommentID: commentID, ReplayOf: replayOf,
			Bytes: len(body), Excerpt: excerpt(reply, 240),
		}); err != nil {
			s.logf("worker: record approval reply audit failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
	}
	updateCheckpoint(rec, resourceDisplayTitle(res), "design:approved", rec.ApprovedReplyCommentID, approvalReply, b.Delivery, "workflow", now)
	if err := s.store.PutResource(b.Key(), *rec); err != nil {
		return fmt.Errorf("persist design approval state: %w", err)
	}
	s.syncIssueDesignSummary(ctx, gc, project, b, rec)
	s.logf("worker: design approved key=%s by=%s comment=%d round=%d design_comment=%d delivery=%s",
		b.Key(), rec.ApprovedBy, rec.ApprovedCommentID, rec.ApprovedRound, rec.ApprovedDesignCommentID, b.Delivery)
	return nil
}

// issueImplementationDecision applies the fixed deterministic guards for AI
// claim/implementation after design approval: open issue, approved design,
// exactly one assignee, no conflicting lock, no existing implementation/PR,
// and no claim by another flow. Config only enables the flow and provides the
// claim label/prompt.
func (s *Supervisor) issueImplementationDecision(project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource) *workflowDecision {
	if !implementationEnabled(project) || res == nil || res.issue == nil || project.Workflow.Design == nil {
		return nil
	}
	issue := res.issue
	if issue.State != "" && !strings.EqualFold(issue.State, "open") {
		return nil
	}
	dt := project.Workflow.Design
	labels := mergedLabels(issue, nil)
	if !hasLabel(labels, dt.ApprovedLabel) || hasLabel(labels, dt.ReviewLabel) {
		return nil
	}
	state := strings.ToLower(strings.TrimSpace(rec.ImplementationState))
	switch state {
	case "pr_created", "done", "paused":
		return nil
	}
	claimLabel := implementationClaimLabel(project)
	hasClaimLabel := hasLabel(labels, claimLabel)
	if hasClaimLabel && state == "" {
		// Someone else claimed the issue; fail closed instead of duplicating.
		return nil
	}
	owner, ok := singleAssignee(issue)
	if !ok {
		return nil
	}
	if rec.ImplementationOwner != "" && !strings.EqualFold(rec.ImplementationOwner, owner) {
		return nil
	}
	// A worker crash/restart or interrupted delivery can leave an issue claimed
	// and in-progress with implementation state claiming/implementing but no PR.
	// Allow a later event to resume that same owner's stale claim, reusing the
	// existing claim comment and worktree; other in-progress states still fail
	// closed.
	resuming := (state == "claiming" || state == "implementing") && hasClaimLabel && rec.ImplementationClaimID > 0
	if hasLabel(labels, dt.InProgressLabel) && !resuming {
		return nil
	}
	if (state == "claiming" || state == "implementing") && !resuming && rec.ImplementationDelivery != "" && rec.ImplementationDelivery != b.Delivery {
		return nil
	}
	dec := &workflowDecision{
		Handled: true, Triggered: true, Action: "issue_implement",
		MaxCommentID:        maxCommentID(res.comments),
		ImplementationOwner: owner, ClaimLabel: claimLabel,
		DesignCommentID: rec.ApprovedDesignCommentID, Round: rec.ApprovedRound,
	}
	if dec.DesignCommentID <= 0 {
		dec.DesignCommentID = rec.DesignCommentID
	}
	if dec.Round <= 0 {
		dec.Round = rec.DesignRound
	}
	dec.Instructions = s.implementationInstructions(project, issue, rec, owner, b)
	return dec
}

func onboardingInstructions(project *ProjectConfig, b event.Event, issue *gitea.Issue) []string {
	_ = project
	_ = issue
	return []string{
		fmt.Sprintf("Workflow: ForgeAgent project onboarding integration for Issue #%d.", b.Number),
		"Read the onboarding Issue body (contains the ForgeAgent workflow template files and acceptance requirements) and inspect the repository files in the workspace before editing.",
		"Preserve existing project rules: if AGENTS.md already exists, merge/update only the ForgeAgent template marked block (or append the template section without deleting custom content); if the repository already has .opencode/skills files, merge safely and preserve custom skills.",
		"For a fresh repository, add the standard template files; for partial/existing integration only update missing or managed sections.",
		"Do not change application code outside onboarding docs/skills, do not modify Gitea labels or credentials, and do not run git commit/push yourself; the worker will commit, push and open the PR.",
		"In your final reply summarize detected integration mode, existing files preserved, files changed and verification performed for the PR.",
	}
}

func (s *Supervisor) implementationInstructions(project *ProjectConfig, issue *gitea.Issue, rec *stateResource, owner string, b event.Event) []string {
	out := []string{
		fmt.Sprintf("Workflow: implement approved Issue #%d. Assigned owner: @%s. ForgeAgent virtual employee %s will claim and implement on the owner's behalf.", b.Number, owner, attributionWorkerID(s.cfg.WorkerID)),
		"The owner has been explicitly assigned and the human design confirmation is complete. Do not reassign, do not change workflow labels, and do not create additional claim comments; the worker handles the deterministic claim.",
	}
	if rec != nil {
		round := rec.ApprovedRound
		if round <= 0 {
			round = rec.DesignRound
		}
		designID := rec.ApprovedDesignCommentID
		if designID <= 0 {
			designID = rec.DesignCommentID
		}
		if round > 0 || designID > 0 {
			out = append(out, fmt.Sprintf("Approved design: r%d, comment #%d. Read the design round in the current Gitea comments and implement all required changes, tests and documentation.", round, designID))
		}
	}
	out = append(out, "Make code changes in the prepared workspace/worktree, run the project checks/tests, and summarize what changed. The worker will commit, push the branch and open/update the pull request assigned to the owner.")
	if project.Workflow.Implementation != nil {
		if prompt := strings.TrimSpace(project.Workflow.Implementation.Prompt); prompt != "" {
			out = append(out, prompt)
		}
	}
	return out
}

func designConfirmationComment(comments []gitea.Comment, commands []string) (gitea.Comment, bool) {
	if len(comments) == 0 {
		return gitea.Comment{}, false
	}
	for _, c := range comments {
		if !isDesignConfirmation(c.Body, commands) {
			return gitea.Comment{}, false
		}
	}
	return comments[len(comments)-1], true
}

// isDesignConfirmation detects an explicit human approval of the current
// design in a review-phase comment. Rules live in internal/designrules so the
// console can display the exact built-in rule set without a second copy.
func isDesignConfirmation(body string, commands []string) bool {
	return designrules.IsConfirmation(stripHiddenMarkers(body), commands)
}

// isDesignStartCommand detects an explicit human command to start a design
// round. Ordinary @bot mentions are handled by the generic reply path instead.
func isDesignStartCommand(body string, commands []string) bool {
	return designrules.IsStartCommand(stripHiddenMarkers(body), commands)
}

type stateResource = state.ResourceState

func mentionName(botUsername string) string {
	bot := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(botUsername)), "@")
	if bot == "" {
		return ""
	}
	return "@" + bot
}

func hasTriggerLabel(project *ProjectConfig, labels []gitea.Label) bool {
	if len(project.Triggers.Labels) == 0 {
		return false
	}
	for _, want := range project.Triggers.Labels {
		if hasLabel(labels, want) {
			return true
		}
	}
	return false
}

func designInstructions(project *ProjectConfig, cfg *settings.DesignWorkflowConfig, prompt string, round int, labels []gitea.Label, assignees string, newComments []gitea.Comment, previousDesignCommentID int64, extra []string) []string {
	var out []string
	out = append(out, fmt.Sprintf("Workflow: Issue design round r%d. Output the design comment text only; the worker edits the placeholder comment in place.", round))
	out = append(out, fmt.Sprintf("Current Issue labels: %s. Assignees: %s.", labelNames(labels), assignees))
	if strings.TrimSpace(prompt) != "" {
		out = append(out, prompt)
	} else {
		out = append(out, "Follow repository AGENTS.md and docs/process/forgeagent-review.md: read decisions/roadmap, satisfy workflow §3.2 length/sections, list open questions, and ask for human status/design-approved confirmation. Do not claim the Issue, set assignee/status/in-progress, or add status/design-approved.")
	}
	out = append(out, designContentContractInstruction())
	if trace := designRevisionTraceabilityInstruction(round, previousDesignCommentID); trace != "" {
		out = append(out, trace)
	}
	if len(newComments) > 0 {
		out = append(out, "Address each new review comment explicitly in the design / revision summary, referencing its comment ID.")
	}
	out = append(out, extra...)
	return out
}

func (s *Supervisor) evaluatePRWorkflow(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource) (*workflowDecision, error) {
	cfg := project.Workflow.PR
	labels := mergedLabels(res.issue, res.pr)
	maxID := maxCommentID(res.comments)
	dec := &workflowDecision{Handled: true, MaxCommentID: maxID}
	if cfg == nil {
		dec.Reason = "PR workflow not configured"
		return dec, nil
	}
	if res.pr == nil {
		dec.Reason = "pull request not found"
		return dec, nil
	}
	pr := res.pr
	pr.Merged = pr.Merged || pr.MergedAt != nil
	if pr.Merged || strings.EqualFold(pr.State, "closed") {
		if rec.MergePending != nil {
			reason := "PR 已关闭"
			if pr.Merged {
				reason = "PR 已被合并"
			}
			s.cancelMergePending(ctx, gc, project, b, res, rec, reason)
			dec.ActionTaken = true
		}
		if pr.Merged && !rec.Closeout && rec.PostMergePending && !rec.PostMergeDone &&
			cfg.Cleanup && strings.TrimSpace(cfg.PostMergePrompt) != "" {
			dec.Triggered = true
			dec.Action = "pr_post_merge_cleanup"
			dec.Instructions = postMergeInstructions(project, cfg, b, res, rec)
			return dec, nil
		}
		if pr.Merged && triggerCommentSatisfiesMergedPR(project, b, res, cfg) {
			// A concurrent event (for example review_request) may have already
			// executed this merge command before the comment.created delivery
			// is handled. Treat it as satisfied instead of replying that the
			// instruction was ignored/unprocessed.
			dec.ActionTaken = true
			dec.Reason = "merge command already satisfied (PR merged)"
			return dec, nil
		}
		dec.Reason = "pull request is already merged or closed"
		return dec, nil
	}
	reviews, err := gc.ListPullReviews(ctx, b.Number)
	if err != nil {
		return nil, fmt.Errorf("list pull reviews: %w", err)
	}
	var reviewComments []gitea.ReviewComment
	reviewCommentsByReview := make(map[int64][]gitea.ReviewComment, len(reviews))
	for _, rv := range reviews {
		cs, err := gc.ListPullReviewComments(ctx, b.Number, rv.ID)
		if err != nil {
			return nil, fmt.Errorf("list review comments review=%d: %w", rv.ID, err)
		}
		reviewCommentsByReview[rv.ID] = cs
		reviewComments = append(reviewComments, cs...)
	}
	// Snapshot designated reviewers from requested_reviewers (or configured
	// defaults) the first time the PR enters the workflow.
	reviewers := append([]string(nil), rec.Reviewers...)
	if len(reviewers) == 0 {
		for _, u := range pr.RequestedReviewers {
			if login := strings.TrimSpace(u.Login); login != "" {
				reviewers = append(reviewers, login)
			}
		}
		if len(reviewers) == 0 && len(cfg.DefaultReviewers) > 0 {
			reviewers = append(reviewers, cfg.DefaultReviewers...)
		}
		reviewers = uniqueStrings(reviewers)
		if len(reviewers) > 0 {
			rec.Reviewers = reviewers
		}
	}
	head := strings.TrimSpace(pr.Head.SHA)
	if head == "" {
		head = rec.HeadSHA
	}
	if head != "" && !strings.EqualFold(head, rec.HeadSHA) {
		// Comments up to the previous cursor belong to the old head; newer
		// merge-command comments are considered on the current head.
		rec.HeadBoundaryCommentID = rec.LastCommentID
		observed := time.Time{}
		if ct, err := gc.CommitTime(ctx, head); err == nil && !ct.IsZero() {
			observed = ct
		}
		if observed.IsZero() {
			if rec.HeadSHA == "" {
				// First observation of the head: allow confirmation comments
				// made after the PR was opened.
				if !pr.CreatedAt.IsZero() {
					observed = pr.CreatedAt.UTC()
				}
			} else {
				// Fallback when the commit endpoint is unavailable: use the
				// event time so older confirmations do not carry over.
				observed = parseTimeOrZero(eventObservedAt(b, s.now()))
			}
		}
		if !observed.IsZero() {
			rec.HeadObservedAt = observed.UTC().Format(time.RFC3339)
		} else {
			rec.HeadObservedAt = ""
		}
		rec.HeadSHA = head
	}

	humanLabel := hasLabel(labels, cfg.ReviewLabel)
	statusEvent := b.Kind == "status"
	if isMergeDueEvent(b) {
		return s.evaluateMergeDue(ctx, gc, project, b, res, rec, cfg, pr, reviews, reviewComments, head, humanLabel, dec)
	}
	if humanLabel {
		if rec.MergePending != nil {
			s.cancelMergePending(ctx, gc, project, b, res, rec, "PR 已转入人工评审")
			dec.ActionTaken = true
		}
		// New participant feedback drives a repair turn. Commit status events
		// are deterministic wake-ups only: they must never consume comment or
		// review cursors, start a model turn, or merge while unprocessed human
		// feedback is pending for the normal comment/review event to handle.
		newComments := make([]gitea.Comment, 0)
		mergeCommandComment := false
		var newReviews []gitea.Review
		var newInline []gitea.ReviewComment
		for _, c := range res.comments {
			if c.ID > rec.LastCommentID && !isBotComment(c, project.BotUsername) {
				if !mergeCommandOnly(c.Body, cfg.MergeCommands) {
					newComments = append(newComments, c)
				} else if !statusEvent && hasMergeCommand(c.Body, cfg.MergeCommands) {
					mergeCommandComment = true
				}
			}
		}
		for _, rv := range reviews {
			if rv.ID > rec.LastReviewID && !isBotReview(rv, project.BotUsername) && reviewIsFeedback(rv) {
				newReviews = append(newReviews, rv)
			}
		}
		for _, rc := range reviewComments {
			if rc.ID > rec.LastReviewCommentID && !isBotUser(rc.User, project.BotUsername) {
				newInline = append(newInline, rc)
			}
		}
		if statusEvent && (len(newComments) > 0 || len(newReviews) > 0 || len(newInline) > 0) {
			dec.Reason = "new participant feedback pending"
			return dec, nil
		}
		// Only explicit @bot/slash feedback or a formal REQUEST_CHANGES review
		// from a designated reviewer starts a repair turn. Bare human-to-human
		// discussion is deferred as context for the next addressed turn.
		addressedComments := make([]gitea.Comment, 0, len(newComments))
		var ignoredNewFeedback []state.DeferredFeedback
		for _, c := range newComments {
			if commentAddressedToBot(project, c) {
				addressedComments = append(addressedComments, c)
			} else {
				ignoredNewFeedback = append(ignoredNewFeedback, deferredFromComment(c))
			}
		}
		triggerReviews := make([]gitea.Review, 0, len(newReviews))
		triggerReviewIDs := make(map[int64]bool, len(newReviews))
		for _, rv := range newReviews {
			reviewState := strings.ToUpper(strings.TrimSpace(rv.State))
			addressed := bodyAddressedToBot(project, rv.Body)
			designatedRequestChanges := reviewState == "REQUEST_CHANGES" && isDesignatedReviewer(reviewers, rv.User.Login)
			if addressed || designatedRequestChanges {
				triggerReviews = append(triggerReviews, rv)
				triggerReviewIDs[rv.ID] = true
			} else {
				ignoredNewFeedback = append(ignoredNewFeedback, deferredFromReview(rv))
			}
		}
		reviewStateByID := make(map[int64]string, len(reviews))
		for _, rv := range reviews {
			reviewStateByID[rv.ID] = strings.ToUpper(strings.TrimSpace(rv.State))
		}
		inlineOwnerReviewID := make(map[int64]int64, len(newInline))
		for reviewID, comments := range reviewCommentsByReview {
			for _, rc := range comments {
				inlineOwnerReviewID[rc.ID] = reviewID
			}
		}
		triggerInline := make([]gitea.ReviewComment, 0, len(newInline))
		for _, rc := range newInline {
			if bodyAddressedToBot(project, rc.Body) {
				triggerInline = append(triggerInline, rc)
				continue
			}
			if triggerReviewIDs[inlineOwnerReviewID[rc.ID]] {
				triggerInline = append(triggerInline, rc)
				continue
			}
			switch reviewStateByID[inlineOwnerReviewID[rc.ID]] {
			case "APPROVED", "PENDING", "DISMISSED":
				// Inline notes attached to an approval are not repair requests.
				continue
			}
			ignoredNewFeedback = append(ignoredNewFeedback, deferredFromInline(rc))
		}
		if len(addressedComments) > 0 || len(triggerReviews) > 0 || len(triggerInline) > 0 {
			deferred := appendDeferredFeedback(rec.DeferredFeedback, ignoredNewFeedback...)
			rec.DeferredFeedback = deferred
			dec.ClearDeferredFeedback = len(deferred) > 0
			dec.Triggered = true
			dec.Action = "pr_repair"
			dec.NewComments = addressedComments
			dec.LastReviewID = maxReviewID(reviews)
			dec.LastReviewCommentID = maxReviewCommentID(reviewComments)
			dec.Instructions = prInstructions(project, cfg, humanLabel, head, reviewers, addressedComments, triggerReviews, triggerInline, deferred)
			return dec, nil
		}
		if len(ignoredNewFeedback) > 0 {
			rec.DeferredFeedback = appendDeferredFeedback(rec.DeferredFeedback, ignoredNewFeedback...)
			if !statusEvent {
				rec.LastReviewID = maxIDOr(rec.LastReviewID, maxReviewID(reviews))
				rec.LastReviewCommentID = maxIDOr(rec.LastReviewCommentID, maxReviewCommentID(reviewComments))
				if maxID > rec.LastCommentID {
					rec.LastCommentID = maxID
				}
			}
			dec.Reason = "feedback deferred until explicit bot mention or designated request changes"
			if mergeCommandComment {
				dec.Reply = "检测到未明确指向机器人的新反馈，暂未自动合并；请先 `@机器人` 处理反馈，或明确重新确认合并。"
			}
			return dec, nil
		}
		// No new feedback: check whether all designated reviewers confirmed
		// the current head and merge deterministically.
		ok, reason, err := s.humanMergeReady(ctx, gc, project, pr, res.comments, reviews, reviewComments, reviewers, head, rec, cfg)
		if err != nil {
			return nil, err
		}
		if ok {
			if err := s.performWorkflowMerge(ctx, gc, project, b, res, rec, cfg); err != nil {
				return nil, err
			}
			dec.ActionTaken = true
			s.completeMergePending(ctx, gc, project, b, res, rec, head, cfg.MergeMethod)
			s.deleteMergeBlockedComment(ctx, gc, project, res, b.Number)
			if rec.PostMergePending && !rec.PostMergeDone && !rec.Closeout && strings.TrimSpace(cfg.PostMergePrompt) != "" {
				dec.Triggered = true
				dec.Action = "pr_post_merge_cleanup"
				dec.Instructions = postMergeInstructions(project, cfg, b, res, rec)
				s.persistWorkflowResource(b.Key(), *rec)
			}
			return dec, nil
		}
		if reason != "" {
			s.logf("worker: workflow PR not ready key=%s reason=%s", b.Key(), reason)
			dec.Reason = reason
			if mergeCommandComment {
				dec.Reply = mergeBlockedReply(reason, head)
			}
		}
		if !statusEvent {
			rec.LastReviewID = maxIDOr(rec.LastReviewID, maxReviewID(reviews))
			rec.LastReviewCommentID = maxIDOr(rec.LastReviewCommentID, maxReviewCommentID(reviewComments))
			if maxID > rec.LastCommentID {
				rec.LastCommentID = maxID
			}
		}
		return dec, nil
	}

	// No human-review label: only configured AutoMerge PRs are eligible.
	if !cfg.AutoMerge {
		if rec.MergePending != nil {
			s.cancelMergePending(ctx, gc, project, b, res, rec, "项目未开启自动合并")
			dec.ActionTaken = true
		}
		dec.Reason = "auto-merge disabled"
		return dec, nil
	}
	if isHighRiskDiff(res.diff, cfg.HighRiskPaths) {
		if rec.MergePending != nil {
			s.cancelMergePending(ctx, gc, project, b, res, rec, "PR 命中高风险路径，已转人工评审")
			dec.ActionTaken = true
		}
		if err := gc.AddLabel(ctx, b.Number, cfg.ReviewLabel); err != nil {
			return nil, fmt.Errorf("escalate high-risk PR label: %w", err)
		}
		rec.Reviewers = append([]string(nil), reviewers...)
		s.logf("worker: workflow escalated high-risk PR key=%s label=%s", b.Key(), cfg.ReviewLabel)
		dec.ActionTaken = true
		dec.Reason = "high-risk PR escalated for human review"
		return dec, nil
	}
	delay, err := parseAutoMergeDelay(cfg)
	if err != nil {
		return nil, err
	}
	if rec.MergePending != nil {
		pending := rec.MergePending
		if !strings.EqualFold(pending.HeadSHA, head) {
			s.cancelMergePending(ctx, gc, project, b, res, rec, "检测到新提交（head 已变更）")
			dec.ActionTaken = true
		} else if reason := mergePendingIntervention(pending, project, res.comments, reviews, reviewComments); reason != "" {
			s.cancelMergePending(ctx, gc, project, b, res, rec, reason)
			dec.ActionTaken = true
			dec.Reason = "auto-merge canceled: " + reason
			if !statusEvent {
				if maxID > rec.LastCommentID {
					rec.LastCommentID = maxID
				}
				rec.LastReviewID = maxIDOr(rec.LastReviewID, maxReviewID(reviews))
				rec.LastReviewCommentID = maxIDOr(rec.LastReviewCommentID, maxReviewCommentID(reviewComments))
			}
			return dec, nil
		}
	}
	ok, reason, err := s.autoMergeReady(ctx, gc, project, pr, reviews, head, cfg)
	if err != nil {
		return nil, err
	}
	if ok {
		if delay <= 0 {
			if !autoMergeArmEvent(b) {
				dec.Reason = "auto-merge waiting for system event"
				if !statusEvent {
					advancePRFeedbackCursors(rec, maxID, reviews, reviewComments)
				}
				return dec, nil
			}
			if err := s.performWorkflowMerge(ctx, gc, project, b, res, rec, cfg); err != nil {
				return nil, err
			}
			dec.ActionTaken = true
			s.completeMergePending(ctx, gc, project, b, res, rec, head, cfg.MergeMethod)
			s.deleteMergeBlockedComment(ctx, gc, project, res, b.Number)
			if rec.PostMergePending && !rec.PostMergeDone && !rec.Closeout && strings.TrimSpace(cfg.PostMergePrompt) != "" {
				dec.Triggered = true
				dec.Action = "pr_post_merge_cleanup"
				dec.Instructions = postMergeInstructions(project, cfg, b, res, rec)
				s.persistWorkflowResource(b.Key(), *rec)
			}
			return dec, nil
		}
		now := s.now().UTC()
		pending := rec.MergePending
		if pending != nil && strings.EqualFold(pending.HeadSHA, head) && strings.TrimSpace(pending.PendingID) != "" {
			deadline := parseMergePendingDeadline(pending)
			if !deadline.IsZero() && now.Before(deadline) {
				if _, existing := findMergePendingComment(res.comments, project.BotUsername, b.Number); existing == "" {
					wait := deadline.Sub(parseTimeOrZero(pending.ArmedAt))
					if wait <= 0 {
						wait = delay
					}
					text := mergePendingScheduleText(deadline, wait, head, cfg.ReviewLabel)
					id, err := s.upsertMergePendingNotice(ctx, gc, project, b, res, pending.NoticeCommentID, text)
					if err != nil {
						return nil, err
					}
					if id != pending.NoticeCommentID {
						pending.NoticeCommentID = id
						dec.ActionTaken = true
					}
				}
				dec.Reason = "auto-merge pending until " + pending.DeadlineAt
				return dec, nil
			}
			// Deadline already reached (for example missed NATS due message):
			// the deterministic guards above passed, so merge now.
			if err := s.performWorkflowMerge(ctx, gc, project, b, res, rec, cfg); err != nil {
				return nil, err
			}
			dec.ActionTaken = true
			s.completeMergePending(ctx, gc, project, b, res, rec, head, cfg.MergeMethod)
			s.deleteMergeBlockedComment(ctx, gc, project, res, b.Number)
			if rec.PostMergePending && !rec.PostMergeDone && !rec.Closeout && strings.TrimSpace(cfg.PostMergePrompt) != "" {
				dec.Triggered = true
				dec.Action = "pr_post_merge_cleanup"
				dec.Instructions = postMergeInstructions(project, cfg, b, res, rec)
				s.persistWorkflowResource(b.Key(), *rec)
			}
			return dec, nil
		}
		if !autoMergeArmEvent(b) {
			dec.Reason = "auto-merge schedule waiting for system event"
			if !statusEvent {
				advancePRFeedbackCursors(rec, maxID, reviews, reviewComments)
			}
			return dec, nil
		}
		if _, err := s.armMergePending(ctx, gc, project, b, res, rec, cfg, head, delay, reviews, reviewComments); err != nil {
			return nil, err
		}
		dec.ActionTaken = true
		dec.Reason = "auto-merge pending"
		if !statusEvent {
			advancePRFeedbackCursors(rec, maxID, reviews, reviewComments)
		}
		return dec, nil
	}
	if rec.MergePending != nil {
		s.cancelMergePending(ctx, gc, project, b, res, rec, mergePendingCancelReason(reason))
		dec.ActionTaken = true
	}
	if reason != "" {
		s.logf("worker: workflow auto-merge not ready key=%s reason=%s", b.Key(), reason)
		dec.Reason = reason
	}
	if !statusEvent {
		if maxID > rec.LastCommentID {
			rec.LastCommentID = maxID
		}
		rec.LastReviewID = maxIDOr(rec.LastReviewID, maxReviewID(reviews))
		rec.LastReviewCommentID = maxIDOr(rec.LastReviewCommentID, maxReviewCommentID(reviewComments))
	}
	return dec, nil
}

func autoMergeArmEvent(b event.Event) bool {
	switch strings.ToLower(strings.TrimSpace(b.Kind)) {
	case "status", "state", "label", "reconcile":
		return true
	default:
		return false
	}
}

func advancePRFeedbackCursors(rec *stateResource, maxID int64, reviews []gitea.Review, reviewComments []gitea.ReviewComment) {
	if rec == nil {
		return
	}
	if maxID > rec.LastCommentID {
		rec.LastCommentID = maxID
	}
	rec.LastReviewID = maxIDOr(rec.LastReviewID, maxReviewID(reviews))
	rec.LastReviewCommentID = maxIDOr(rec.LastReviewCommentID, maxReviewCommentID(reviewComments))
}

func mergePendingCancelReason(reason string) string {
	detail := strings.TrimSpace(reason)
	switch {
	case detail == "pr not ready/mergeable":
		return "PR 当前不可合并"
	case detail == "combined status unavailable":
		return "无法获取当前提交的检查状态"
	case strings.HasPrefix(detail, "checks not successful:"):
		return "当前提交的 CI 检查未通过"
	case detail == "changes requested":
		return "存在未解决的 Request changes 评审"
	case detail == "":
		return "自动合并条件不再满足"
	default:
		return detail
	}
}

func (s *Supervisor) evaluateMergeDue(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource, cfg *settings.PRWorkflowConfig, pr *gitea.PullRequest, reviews []gitea.Review, reviewComments []gitea.ReviewComment, head string, humanLabel bool, dec *workflowDecision) (*workflowDecision, error) {
	pending := rec.MergePending
	dueID := mergeDuePendingID(b)
	if pending == nil || strings.TrimSpace(pending.PendingID) == "" || pending.PendingID != dueID {
		dec.Reason = "merge due stale or canceled"
		s.logf("worker: merge due ignored key=%s delivery=%s reason=stale-or-canceled", b.Key(), b.Delivery)
		return dec, nil
	}
	if !strings.EqualFold(strings.TrimSpace(pending.HeadSHA), strings.TrimSpace(head)) {
		s.cancelMergePending(ctx, gc, project, b, res, rec, "检测到新提交（head 已变更）")
		dec.ActionTaken = true
		dec.Reason = "auto-merge canceled: head changed"
		return dec, nil
	}
	deadline := parseMergePendingDeadline(pending)
	if deadline.IsZero() {
		s.cancelMergePending(ctx, gc, project, b, res, rec, "排期时间无效")
		dec.ActionTaken = true
		dec.Reason = "auto-merge canceled: invalid deadline"
		return dec, nil
	}
	now := s.now().UTC()
	if now.Before(deadline) {
		return nil, fmt.Errorf("merge due arrived before deadline %s", pending.DeadlineAt)
	}
	if reason := mergePendingIntervention(pending, project, res.comments, reviews, reviewComments); reason != "" {
		s.cancelMergePending(ctx, gc, project, b, res, rec, reason)
		dec.ActionTaken = true
		dec.Reason = "auto-merge canceled: " + reason
		return dec, nil
	}
	if humanLabel {
		s.cancelMergePending(ctx, gc, project, b, res, rec, "PR 已转入人工评审")
		dec.ActionTaken = true
		dec.Reason = "auto-merge canceled: human review label"
		return dec, nil
	}
	if !cfg.AutoMerge {
		s.cancelMergePending(ctx, gc, project, b, res, rec, "项目未开启自动合并")
		dec.ActionTaken = true
		dec.Reason = "auto-merge disabled"
		return dec, nil
	}
	if isHighRiskDiff(res.diff, cfg.HighRiskPaths) {
		s.cancelMergePending(ctx, gc, project, b, res, rec, "PR 命中高风险路径，已转人工评审")
		if err := gc.AddLabel(ctx, b.Number, cfg.ReviewLabel); err != nil {
			return nil, fmt.Errorf("escalate high-risk PR label: %w", err)
		}
		dec.ActionTaken = true
		dec.Reason = "high-risk PR escalated for human review"
		return dec, nil
	}
	ok, reason, err := s.autoMergeReady(ctx, gc, project, pr, reviews, head, cfg)
	if err != nil {
		return nil, err
	}
	if !ok {
		s.cancelMergePending(ctx, gc, project, b, res, rec, mergePendingCancelReason(reason))
		dec.ActionTaken = true
		dec.Reason = reason
		return dec, nil
	}
	if err := s.performWorkflowMerge(ctx, gc, project, b, res, rec, cfg); err != nil {
		return nil, err
	}
	dec.ActionTaken = true
	s.completeMergePending(ctx, gc, project, b, res, rec, head, cfg.MergeMethod)
	s.deleteMergeBlockedComment(ctx, gc, project, res, b.Number)
	if rec.PostMergePending && !rec.PostMergeDone && !rec.Closeout && strings.TrimSpace(cfg.PostMergePrompt) != "" {
		dec.Triggered = true
		dec.Action = "pr_post_merge_cleanup"
		dec.Instructions = postMergeInstructions(project, cfg, b, res, rec)
		s.persistWorkflowResource(b.Key(), *rec)
	}
	return dec, nil
}

func eventObservedAt(b event.Event, now time.Time) string {
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(b.TS)); err == nil && !t.IsZero() {
		return t.UTC().Format(time.RFC3339)
	}
	return now.UTC().Format(time.RFC3339)
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return out
}

func maxIDOr(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

func maxReviewID(reviews []gitea.Review) int64 {
	var max int64
	for _, rv := range reviews {
		if rv.ID > max {
			max = rv.ID
		}
	}
	return max
}

func maxReviewCommentID(comments []gitea.ReviewComment) int64 {
	var max int64
	for _, c := range comments {
		if c.ID > max {
			max = c.ID
		}
	}
	return max
}

func isBotUser(u gitea.User, botUsername string) bool {
	login := strings.TrimSpace(u.Login)
	return botUsername != "" && strings.EqualFold(login, botUsername)
}

func isBotReview(rv gitea.Review, botUsername string) bool {
	return isBotUser(rv.User, botUsername) || strings.Contains(rv.Body, ReplyMarkerPrefix)
}

func reviewIsFeedback(rv gitea.Review) bool {
	state := strings.ToUpper(strings.TrimSpace(rv.State))
	if state == "APPROVED" || state == "PENDING" || state == "DISMISSED" {
		return false
	}
	if state == "REQUEST_CHANGES" {
		return true
	}
	// COMMENTED reviews only carry feedback when they have a body.
	return strings.TrimSpace(rv.Body) != ""
}

func isDesignatedReviewer(reviewers []string, login string) bool {
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return false
	}
	for _, raw := range reviewers {
		if strings.ToLower(strings.TrimSpace(raw)) == login {
			return true
		}
	}
	return false
}

func prInstructions(project *ProjectConfig, cfg *settings.PRWorkflowConfig, humanLabel bool, head string, reviewers []string, comments []gitea.Comment, reviews []gitea.Review, inline []gitea.ReviewComment, deferred []state.DeferredFeedback) []string {
	var out []string
	out = append(out, fmt.Sprintf("Workflow: PR review repair. Current head SHA: %s. Human review required: %t.", head, humanLabel))
	out = append(out, fmt.Sprintf("Designated reviewers: %s. Current PR labels: (use the labels above).", reviewerList(reviewers)))
	if strings.TrimSpace(cfg.Prompt) != "" {
		out = append(out, cfg.Prompt)
	} else {
		out = append(out, "Review the feedback, update code/tests/docs in the workspace when needed, run the repository quality gates, and reply item by item. A summary of published changes is appended automatically. Never force-push or merge yourself; the worker merges only after all designated reviewers confirm the current head.")
	}
	for _, c := range comments {
		out = append(out, fmt.Sprintf("New PR comment #%d by @%s: %s", c.ID, c.User.Login, excerpt(c.Body, 1200)))
	}
	for _, rv := range reviews {
		state := strings.ToUpper(strings.TrimSpace(rv.State))
		out = append(out, fmt.Sprintf("New PR review #%d by @%s state=%s commit=%s: %s", rv.ID, rv.User.Login, state, rv.CommitID, excerpt(rv.Body, 1200)))
	}
	for _, rc := range inline {
		loc := rc.Path
		if loc == "" {
			loc = "(inline)"
		}
		out = append(out, fmt.Sprintf("New PR inline comment #%d by @%s at %s: %s", rc.ID, rc.User.Login, loc, excerpt(rc.Body, 1200)))
	}
	out = append(out, prReviewResponseTraceabilityInstruction())
	out = append(out, deferredFeedbackPromptLines(deferred, "PR")...)
	if project != nil && project.Workflow != nil && project.Workflow.SemanticIntentEnabled {
		out = append(out, semanticPRInstructions(project, cfg))
	}
	return out
}

func reviewerList(reviewers []string) string {
	if len(reviewers) == 0 {
		return "(none)"
	}
	return strings.Join(reviewers, ", ")
}

// humanMergeReady checks that every designated reviewer confirmed the current
// head (Approve with matching commit_id or explicit merge command comment
// after the head was observed), no reviewer's latest review on the head asks
// for changes, checks pass, and the PR is open/mergeable.
func (s *Supervisor) humanMergeReady(ctx context.Context, gc *gitea.Client, project *ProjectConfig, pr *gitea.PullRequest, comments []gitea.Comment, reviews []gitea.Review, inline []gitea.ReviewComment, reviewers []string, head string, rec *stateResource, cfg *settings.PRWorkflowConfig) (bool, string, error) {
	if len(reviewers) == 0 {
		return false, "no designated reviewers", nil
	}
	if !prReadyForMerge(pr, head) {
		return false, "pr not ready/mergeable", nil
	}
	if !cfg.SkipChecks {
		ok, reason, err := s.checksReady(ctx, gc, head)
		if err != nil || !ok {
			return false, reason, err
		}
	}
	headObserved := parseTimeOrZero(rec.HeadObservedAt)
	latestState := map[string]string{}
	approved := map[string]bool{}
	for _, rv := range reviews {
		login := strings.ToLower(strings.TrimSpace(rv.User.Login))
		if login == "" {
			continue
		}
		commitMatches := strings.EqualFold(strings.TrimSpace(rv.CommitID), head) || (strings.TrimSpace(rv.CommitID) == "" && rv.SubmittedAt.After(headObserved))
		if !commitMatches {
			continue
		}
		state := strings.ToUpper(strings.TrimSpace(rv.State))
		if state == "APPROVED" {
			approved[login] = true
			latestState[login] = state
		} else if state == "REQUEST_CHANGES" || state == "COMMENTED" {
			latestState[login] = state
			if state == "REQUEST_CHANGES" {
				approved[login] = false
			}
		}
	}
	// Explicit merge command comments by designated reviewers after the head
	// boundary also count as confirmation. The comment-ID boundary is robust
	// when a machine push happens without a processed PR-sync event.
	for _, c := range comments {
		login := strings.ToLower(strings.TrimSpace(c.User.Login))
		if login == "" || isBotComment(c, project.BotUsername) {
			continue
		}
		if rec.HeadBoundaryCommentID > 0 && c.ID <= rec.HeadBoundaryCommentID {
			continue
		}
		// Only a pure merge-command comment counts as confirmation; substring
		// hits such as "不可以合并" or "可以合并，但先改..." must never approve.
		if mergeCommandOnly(c.Body, cfg.MergeCommands) {
			approved[login] = true
		}
	}
	for _, raw := range reviewers {
		login := strings.ToLower(strings.TrimSpace(raw))
		if latestState[login] == "REQUEST_CHANGES" {
			return false, "changes requested by " + raw, nil
		}
		if !approved[login] {
			return false, "waiting confirmation from " + raw, nil
		}
	}
	return true, "", nil
}

func (s *Supervisor) autoMergeReady(ctx context.Context, gc *gitea.Client, project *ProjectConfig, pr *gitea.PullRequest, reviews []gitea.Review, head string, cfg *settings.PRWorkflowConfig) (bool, string, error) {
	_ = project
	if !prReadyForMerge(pr, head) {
		return false, "pr not ready/mergeable", nil
	}
	if !cfg.SkipChecks {
		ok, reason, err := s.checksReady(ctx, gc, head)
		if err != nil || !ok {
			return false, reason, err
		}
	}
	// Auto-merge waits when any reviewer has an unresolved Request changes
	// review on the current head.
	for _, rv := range reviews {
		if strings.EqualFold(strings.TrimSpace(rv.CommitID), head) && strings.EqualFold(strings.TrimSpace(rv.State), "REQUEST_CHANGES") {
			return false, "changes requested", nil
		}
	}
	return true, "", nil
}

func prReadyForMerge(pr *gitea.PullRequest, head string) bool {
	if pr == nil || pr.Merged || !strings.EqualFold(strings.TrimSpace(pr.State), "open") {
		return false
	}
	if pr.Draft {
		return false
	}
	if !pr.Mergeable {
		return false
	}
	if strings.TrimSpace(head) == "" || !strings.EqualFold(strings.TrimSpace(pr.Head.SHA), strings.TrimSpace(head)) {
		return false
	}
	return true
}

func (s *Supervisor) checksReady(ctx context.Context, gc *gitea.Client, head string) (bool, string, error) {
	state, err := gc.CombinedStatus(ctx, head)
	if err != nil {
		return false, "combined status unavailable", err
	}
	if strings.ToLower(strings.TrimSpace(state)) != "success" {
		return false, "checks not successful: " + state, nil
	}
	return true, "", nil
}

func parseTimeOrZero(raw string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// mergeBlockedReply builds the deterministic PR reply posted when a human
// merge command cannot be honored because the merge guards are not satisfied.
func mergeBlockedReply(reason, head string) string {
	detail := strings.TrimSpace(reason)
	switch {
	case detail == "no designated reviewers":
		detail = "未指定评审人：PR 没有请求 reviewer，且项目未配置 `workflow.pr.default_reviewers`。请先在项目配置中设置默认评审人，或在本 PR 上指定评审人。"
	case detail == "pr not ready/mergeable":
		detail = "PR 当前不可合并（可能存在冲突、仍为草稿，或 head 提交已变化）。"
	case detail == "combined status unavailable":
		detail = "无法获取当前提交的检查状态。"
	case strings.HasPrefix(detail, "checks not successful:"):
		state := strings.TrimSpace(strings.TrimPrefix(detail, "checks not successful:"))
		if state == "" {
			state = "unknown"
		}
		detail = fmt.Sprintf("当前提交的检查未通过（状态：`%s`）。", state)
	case strings.HasPrefix(detail, "waiting confirmation from "):
		reviewer := strings.TrimSpace(strings.TrimPrefix(detail, "waiting confirmation from "))
		detail = fmt.Sprintf("等待指定评审人 @%s 确认当前提交。", reviewer)
	case strings.HasPrefix(detail, "changes requested by "):
		reviewer := strings.TrimSpace(strings.TrimPrefix(detail, "changes requested by "))
		detail = fmt.Sprintf("评审人 @%s 要求修改当前提交。", reviewer)
	case detail == "changes requested":
		detail = "存在未解决的 Request changes 评审。"
	default:
		if detail == "" {
			detail = "合并条件尚未满足。"
		}
	}
	shortHead := strings.TrimSpace(head)
	if len(shortHead) > 8 {
		shortHead = shortHead[:8]
	}
	headLine := ""
	if shortHead != "" {
		headLine = fmt.Sprintf("\n\n当前 head：`%s`", shortHead)
	}
	return fmt.Sprintf("暂未合并 PR：%s%s\n\n请处理上述条件后再次评论合并命令。", detail, headLine)
}

func skipReasonDetail(reason string) string {
	if detail := strings.TrimSpace(reason); detail != "" {
		return detail
	}
	return "-"
}

// mergeBlockedMarker identifies the single persistent merge-block notice
// comment on a PR. It is kept independent of delivery IDs so repeated merge
// commands edit the same comment instead of piling up new ones.
func mergeBlockedMarker(number int) string {
	return fmt.Sprintf("<!-- forgeagent:merge-block pr=%d -->", number)
}

func findMergeBlockedComment(comments []gitea.Comment, botUsername string, number int) (int64, string) {
	marker := mergeBlockedMarker(number)
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if strings.Contains(c.Body, marker) && isBotComment(c, botUsername) {
			return c.ID, c.Body
		}
	}
	return 0, ""
}

func (s *Supervisor) deleteMergeBlockedComment(ctx context.Context, gc *gitea.Client, project *ProjectConfig, res *resourceData, number int) {
	if res == nil {
		return
	}
	id, _ := findMergeBlockedComment(res.comments, project.BotUsername, number)
	if id <= 0 {
		return
	}
	if err := gc.DeleteComment(ctx, id); err != nil {
		if gitea.IsNotFound(err) {
			return
		}
		s.logf("worker: delete stale merge-block comment=%d failed: %v", id, err)
	}
}

// postWorkflowNoticeReply upserts the single merge-block notice comment for a
// handled workflow event (for example a rejected merge command). Repeated
// merge commands edit the existing comment in place; other PR events never
// touch it, so pushes/check updates cannot spam the PR.
func (s *Supervisor) postWorkflowNoticeReply(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, reply string) error {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return nil
	}
	replayOf := replayOfForEvent(b)
	body := buildReplyBodyWithReplay(
		reply+"\n\n"+mergeBlockedMarker(b.Number),
		s.cfg.WorkerID, s.agentRole(), b.Delivery, "merge-block-"+b.Delivery, replayOf,
	)
	commentID, existingBody := findMergeBlockedComment(res.comments, project.BotUsername, b.Number)
	if commentID > 0 {
		if existingBody == body {
			s.logf("worker: workflow notice reply already current key=%s delivery=%s comment=%d", b.Key(), b.Delivery, commentID)
			return nil
		}
		if _, err := gc.EditComment(ctx, commentID, body); err == nil {
			s.logf("worker: workflow notice reply updated in place key=%s delivery=%s comment=%d", b.Key(), b.Delivery, commentID)
		} else if gitea.IsNotFound(err) {
			commentID = 0
		} else {
			return fmt.Errorf("edit workflow notice comment: %w", err)
		}
	}
	if commentID == 0 {
		created, err := gc.CreateComment(ctx, b.Number, body)
		if err != nil {
			return fmt.Errorf("post workflow notice comment: %w", err)
		}
		commentID = created.ID
		s.logf("worker: workflow notice reply posted key=%s delivery=%s comment=%d", b.Key(), b.Delivery, commentID)
	}
	if err := s.store.AddReply(state.ReplyRecord{
		Time: s.now().UTC().Format(time.RFC3339), WorkerID: s.cfg.WorkerID,
		Project: b.Project, Key: b.Key(), Domain: b.Domain, Number: b.Number,
		Delivery: b.Delivery, CommentID: commentID, ReplayOf: replayOf,
		Bytes: len(body), Excerpt: excerpt(reply, 240),
	}); err != nil {
		s.logf("worker: record workflow notice reply audit failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
	}
	return nil
}

func hasMergeCommand(body string, commands []string) bool {
	body = designrules.Normalize(body)
	if body == "" {
		return false
	}
	for _, cmd := range commands {
		cmd = designrules.Normalize(cmd)
		if cmd != "" && strings.Contains(body, cmd) {
			return true
		}
	}
	return false
}

func triggerCommentSatisfiesMergedPR(project *ProjectConfig, b event.Event, res *resourceData, cfg *settings.PRWorkflowConfig) bool {
	if cfg == nil || b.TriggerCommentID <= 0 || res == nil {
		return false
	}
	for _, c := range res.comments {
		if c.ID != b.TriggerCommentID {
			continue
		}
		if isBotComment(c, project.BotUsername) {
			return false
		}
		return mergeCommandOnly(c.Body, cfg.MergeCommands)
	}
	return false
}

// mergeCommandOnly reports whether a comment is solely a merge instruction
// (e.g. "LGTM，可合并" or "/merge") rather than review feedback requesting
// code changes.
func mergeCommandOnly(body string, commands []string) bool {
	normalized := designrules.Normalize(body)
	if normalized == "" {
		return false
	}
	for _, cmd := range commands {
		cmd = designrules.Normalize(cmd)
		if cmd == "" || !strings.Contains(normalized, cmd) {
			continue
		}
		rest := strings.Replace(normalized, cmd, "", 1)
		rest = strings.Trim(rest, " 。.!！,，:：;；、👍✅🎉")
		if rest == "" {
			return true
		}
	}
	return false
}

func isHighRiskDiff(diff string, patterns []string) bool {
	if strings.TrimSpace(diff) == "" || len(patterns) == 0 {
		return false
	}
	var files []string
	for _, line := range strings.Split(diff, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "+++ b/") {
			files = append(files, strings.TrimPrefix(line, "+++ b/"))
		} else if strings.HasPrefix(line, "--- a/") {
			files = append(files, strings.TrimPrefix(line, "--- a/"))
		}
	}
	for _, f := range files {
		f = strings.TrimPrefix(f, "./")
		for _, pat := range patterns {
			pat = strings.TrimSpace(pat)
			if pat == "" {
				continue
			}
			if strings.HasSuffix(pat, "/") {
				if strings.HasPrefix(f, pat) {
					return true
				}
			} else if strings.HasSuffix(pat, "*") {
				if strings.HasPrefix(f, strings.TrimSuffix(pat, "*")) {
					return true
				}
			} else if f == pat || strings.HasPrefix(f, pat) {
				return true
			}
		}
	}
	return false
}

var linkedIssueRE = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|refs?)\s*:?\s*#(\d+)`)

func linkedIssueNumbers(body string) []int {
	seen := map[int]bool{}
	var out []int
	for _, m := range linkedIssueRE.FindAllStringSubmatch(body, -1) {
		if len(m) < 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

func (s *Supervisor) performWorkflowMerge(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource, cfg *settings.PRWorkflowConfig) error {
	pr := res.pr
	head := strings.TrimSpace(pr.Head.SHA)
	if head == "" {
		head = rec.HeadSHA
	}
	// Re-fetch PR immediately before merge so the deterministic guard sees
	// the latest head/mergeable state.
	fresh, err := gc.GetPullRequest(ctx, b.Number)
	if err != nil {
		return fmt.Errorf("refetch pull request before merge: %w", err)
	}
	if fresh.Merged || fresh.MergedAt != nil {
		s.logf("worker: workflow PR already merged key=%s", b.Key())
		rec.HeadSHA = head
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(fresh.Head.SHA), head) {
		return fmt.Errorf("pull request head changed before merge (want %s got %s)", head, fresh.Head.SHA)
	}
	msg := fmt.Sprintf("Merged by ForgeAgent virtual employee %s", attributionWorkerID(s.cfg.WorkerID))
	if err := gc.MergePullRequest(ctx, b.Number, gitea.MergePullRequestOptions{
		Method:       cfg.MergeMethod,
		Title:        fresh.Title,
		Message:      msg,
		HeadSHA:      head,
		DeleteBranch: cfg.Cleanup,
	}); err != nil {
		// A retry after a successful merge may observe an already merged PR.
		if refreshed, gerr := gc.GetPullRequest(ctx, b.Number); gerr == nil && (refreshed.Merged || refreshed.MergedAt != nil) {
			s.logf("worker: workflow PR already merged key=%s", b.Key())
		} else {
			return fmt.Errorf("merge pull request: %w", err)
		}
	}
	s.logf("worker: workflow merged key=%s head=%s method=%s", b.Key(), head, cfg.MergeMethod)
	if cfg.Cleanup {
		s.cleanupAfterMerge(ctx, gc, project, b, pr, cfg)
	}
	rec.HeadSHA = head
	rec.DeferredFeedback = nil
	if cfg.Cleanup && !rec.Closeout && strings.TrimSpace(cfg.PostMergePrompt) != "" {
		rec.PostMergePending = true
		rec.PostMergeDone = false
	}
	return nil
}

func postMergeInstructions(project *ProjectConfig, cfg *settings.PRWorkflowConfig, b event.Event, res *resourceData, rec *stateResource) []string {
	var linked []string
	if res != nil && res.pr != nil {
		for _, n := range linkedIssueNumbers(res.pr.Body) {
			linked = append(linked, "#"+strconv.Itoa(n))
		}
	}
	branch := ""
	if project != nil && project.Publish.BaseBranch != "" {
		branch = project.Publish.BaseBranch
	}
	out := []string{
		fmt.Sprintf("Workflow: post-merge cleanup for merged PR #%d (head %s).", b.Number, rec.HeadSHA),
		fmt.Sprintf("Linked issues from PR body: %s. Base branch: %s.", strings.Join(linked, ", "), orDefault(branch, "repository default branch")),
		"Update repository docs only (for example roadmap completion status and pending decision status). Do not rewrite application code. The worker commits/pushes your workspace edits to a cleanup branch and opens a cleanup PR for automatic merge.",
	}
	if strings.TrimSpace(cfg.PostMergePrompt) != "" {
		out = append(out, cfg.PostMergePrompt)
	}
	return out
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return strings.TrimSpace(s)
}

func (s *Supervisor) cleanupAfterMerge(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, pr *gitea.PullRequest, cfg *settings.PRWorkflowConfig) {
	// Branch deletion is normally handled by delete_branch_after_merge; call it
	// idempotently for servers that ignore the flag.
	if pr != nil && strings.TrimSpace(pr.Head.Ref) != "" && !strings.EqualFold(pr.Head.Ref, pr.Base.Ref) {
		if err := gc.DeleteBranch(ctx, pr.Head.Ref, true); err != nil {
			s.logf("worker: cleanup delete branch key=%s branch=%s failed: %v", b.Key(), pr.Head.Ref, err)
		}
	}
	_ = gc.RemoveLabel(ctx, b.Number, cfg.ReviewLabel)
	var linked []int
	if pr != nil {
		linked = linkedIssueNumbers(pr.Body)
	}
	for _, n := range linked {
		if n == b.Number {
			continue
		}
		issue, err := gc.GetIssue(ctx, n)
		if err != nil {
			continue
		}
		labelsToRemove := []string{implementationInProgressLabel, cfg.ReviewLabel}
		if project.Workflow != nil && project.Workflow.Design != nil {
			labelsToRemove = append(labelsToRemove, project.Workflow.Design.InProgressLabel)
		}
		for _, ln := range labelsToRemove {
			if err := gc.RemoveLabel(ctx, n, ln); err != nil {
				s.logf("worker: cleanup remove label issue=%d label=%s failed: %v", n, ln, err)
			}
		}
		if err := gc.UpdateIssueAssignees(ctx, n, nil); err != nil {
			s.logf("worker: cleanup clear assignees issue=%d failed: %v", n, err)
		}
		if strings.EqualFold(issue.State, "open") {
			if err := gc.SetIssueState(ctx, n, "closed"); err != nil {
				s.logf("worker: cleanup close issue=%d failed: %v", n, err)
			}
		}
	}
}

// registerPublishedPR creates a minimal resource entry for a PR opened by
// publish so worker reconcile can evaluate its workflow merge rules even when
// webhook events from the bot push are ignored by the relay.
func (s *Supervisor) registerPublishedPR(projectID string, pub publishResult, closeout bool) {
	key := event.ProviderGitea + "/" + projectID + "/pr/" + strconv.Itoa(pub.PullRequestNumber)
	if _, ok, err := s.store.Resource(key); err != nil || ok {
		return
	}
	now := s.now().UTC().Format(time.RFC3339)
	rec := state.ResourceState{
		Branch: pub.Branch, PullRequestURL: pub.PullRequestURL, Closeout: closeout,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.PutResource(key, rec); err != nil {
		s.logf("worker: register published PR key=%s failed: %v", key, err)
	}
}

func (s *Supervisor) persistWorkflowResource(key string, rec stateResource) {
	now := s.now().UTC().Format(time.RFC3339)
	rec.UpdatedAt = now
	if err := s.store.PutResource(key, rec); err != nil {
		s.logf("worker: persist workflow resource key=%s failed: %v", key, err)
	}
}

func (s *Supervisor) applyWorkflowLabels(ctx context.Context, gc *gitea.Client, b event.Event, add, remove []string) error {
	for _, ln := range remove {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if err := gc.RemoveLabel(ctx, b.Number, ln); err != nil {
			return fmt.Errorf("remove label %q: %w", ln, err)
		}
	}
	for _, ln := range add {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if err := gc.AddLabel(ctx, b.Number, ln); err != nil {
			return fmt.Errorf("add label %q: %w", ln, err)
		}
	}
	return nil
}

func workflowPlaceholderBody(text, workerID, role, delivery, msgID, replayOf string) string {
	if strings.TrimSpace(text) == "" {
		text = "⏳ 正在处理，完成后将原地更新本评论。"
	}
	return buildReplyBodyWithReplay(text, workerID, role, delivery, msgID, replayOf)
}

func designPlaceholderText(project *ProjectConfig, wf *workflowDecision) string {
	text := ""
	if project != nil && project.Workflow != nil && project.Workflow.Design != nil {
		text = strings.TrimSpace(project.Workflow.Design.PlaceholderText)
	}
	if text == "" {
		if wf != nil && wf.Action == "design_review" {
			text = "⏳ 已收到评审意见，正在修订第 r{round} 轮设计说明，完成后将原地更新本评论。"
		} else {
			text = "⏳ 已收到设计请求，正在撰写第 r{round} 轮设计说明，完成后将原地更新本评论。"
		}
	}
	if wf != nil {
		text = strings.ReplaceAll(text, "{round}", strconv.Itoa(wf.Round))
	}
	return text
}

// cleanupFailedDesignTurn best-effort updates the placeholder to a failure
// notice and restores labels so the resource is not left in an in-progress
// state. The placeholder id is kept so a retry edits the same comment.
func (s *Supervisor) cleanupFailedDesignTurn(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, rec *stateResource, wf *workflowDecision, recID string) {
	_ = ctx
	_ = recID
	cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if rec.DesignPlaceholderID > 0 {
		body := workflowFailureBody(errWorkflowAbort, s.cfg.WorkerID, s.agentRole(), b.Delivery, "failed-"+b.Delivery, replayOfForEvent(b))
		if _, err := gc.EditComment(cctx, rec.DesignPlaceholderID, body); err != nil {
			s.logf("worker: workflow failure comment update failed key=%s comment=%d: %v", b.Key(), rec.DesignPlaceholderID, err)
		}
	}
	if err := s.applyWorkflowLabels(cctx, gc, b, wf.PreLabelsRemove, wf.PreLabelsAdd); err != nil {
		s.logf("worker: workflow failure label restore failed key=%s: %v", b.Key(), err)
	}
	if wf.Action == "design_review" {
		rec.DesignPhase = "review"
	} else {
		rec.DesignPhase = ""
	}
	rec.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	if err := s.store.PutResource(b.Key(), *rec); err != nil {
		s.logf("worker: workflow failure persist failed key=%s: %v", b.Key(), err)
	}
}

func workflowFailureBody(err error, workerID, role, delivery, msgID, replayOf string) string {
	msg := "❌ 处理失败，请稍后重试或查看 ForgeAgent 控制台/DLQ。"
	if err != nil && strings.TrimSpace(err.Error()) != "" {
		// Do not leak secrets or upstream raw errors; keep a short generic
		// classification only.
		msg = "❌ 处理失败，请稍后重试或查看 ForgeAgent 控制台/DLQ。"
	}
	return buildReplyBodyWithReplay(msg, workerID, role, delivery, msgID, replayOf)
}

// errWorkflowAbort is returned when a workflow turn failed after cleanup.
var errWorkflowAbort = errors.New("workflow turn failed")
