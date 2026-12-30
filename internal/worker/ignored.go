package worker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

// commentMentionsBot reports whether a human comment explicitly @mentions the
// project's bot account or configured mention names.
func commentMentionsBot(project *ProjectConfig, c gitea.Comment) bool {
	if project == nil {
		return false
	}
	return gitea.MentionsBot(c.Body, project.BotUsername, project.Triggers.MentionNames)
}

// explicitMentionTriggerComment returns true when the event's trigger comment
// is a human comment that explicitly @mentions the bot.
func explicitMentionTriggerComment(project *ProjectConfig, b event.Event, comments []gitea.Comment) bool {
	if b.TriggerCommentID <= 0 {
		return false
	}
	for _, c := range comments {
		if c.ID != b.TriggerCommentID {
			continue
		}
		if isBotComment(c, project.BotUsername) {
			return false
		}
		return commentMentionsBot(project, c)
	}
	return false
}

func ignoredReasonDetail(reason string) string {
	r := strings.TrimSpace(reason)
	if strings.HasPrefix(r, "workflow_handled:") {
		return strings.TrimSpace(strings.TrimPrefix(r, "workflow_handled:"))
	}
	if r == "workflow_handled" {
		return ""
	}
	return r
}

// buildIgnoredMentionReply turns a deterministic ignore reason into a concise
// Chinese explanation with an actionable suggestion for the Gitea reply.
func buildIgnoredMentionReply(project *ProjectConfig, b event.Event, reason string) string {
	detail := ignoredReasonDetail(reason)
	summary := "当前状态不满足处理条件，未执行动作"
	suggestion := "请检查 Issue/PR 的标签、assignee、流程状态和项目配置后重新触发。"
	repo := ""
	if project != nil && strings.TrimSpace(project.Repo) != "" {
		repo = " `" + strings.TrimSpace(project.Repo) + "`"
	}
	switch {
	case detail == "actor is not a project participant":
		summary = "你当前不是项目" + repo + " 的参与者，这条 @ 指令未被处理"
		suggestion = "请联系项目维护者将你添加为协作者/负责人/评审人，或由项目参与人重新 @ 机器人。"
	case detail == "issue is already closed":
		summary = "目标 Issue 已关闭，这条 @ 指令未被处理"
		suggestion = "如需继续处理，请先重新打开 Issue，或新建 Issue 后重新 @ 机器人。"
	case detail == "pull request is already merged or closed":
		summary = "目标 PR 已合并或关闭，这条 @ 指令未被处理"
		suggestion = "如需继续修改，请新开 PR/Issue，或在仍处于打开状态的分支上重新触发。"
	case detail == "design already in progress":
		summary = "当前 Issue 的设计正在处理中，这条 @ 指令未被处理"
		suggestion = "请等待现有设计轮次完成；如果流程卡住，可在控制台重置会话或重放投递。"
	case detail == "issue is already locked for implementation":
		summary = "该 Issue 已进入实现/认领锁定状态，这条 @ 指令未被处理"
		suggestion = "请等待当前实现流程完成；如需调整，请在对应 PR 或实现完成后再触发。"
	case detail == "design approved; no automatic implementation started":
		summary = "设计已批准，但当前没有启动自动实现"
		suggestion = "请为 Issue 指定唯一负责人（assignee），并确认项目已开启 workflow.implementation 与 publish。"
	case detail == "no bot mention or trigger label":
		summary = "这条评论未命中机器人的 @ 提及或触发标签"
		suggestion = "请确认 @ 的机器人账号正确，或使用项目配置的触发标签/命令后重试。"
	case detail == "no new design review comments":
		summary = "当前没有新的设计评审评论可处理"
		suggestion = "请在评审阶段明确 @ 机器人并说明修改意见或确认设计。"
	case detail == "review comments did not address the bot":
		summary = "这条评审评论没有明确 @ 机器人，未进入处理流程"
		suggestion = "请在评审评论中明确 @ 机器人账号后重试。"
	case detail == "new participant feedback pending":
		summary = "检测到尚未处理的新参与人反馈，本次状态检查未执行合并"
		suggestion = "正常的评论/评审事件会继续处理该反馈，请稍候。"
	case detail == "auto-merge disabled":
		summary = "项目未开启自动合并，该 PR 不会自动合并"
		suggestion = "如需自动合并，请在项目配置中开启 workflow.pr.auto_merge，或由指定评审人确认后手动合并。"
	case detail == "high-risk PR escalated for human review":
		summary = "该 PR 命中高风险路径，已转人工评审"
		suggestion = "请指定评审人评审当前提交；确认满足后再评论合并命令。"
	case detail == "pr not ready/mergeable":
		summary = "PR 当前不可合并（可能存在冲突、仍为草稿或 head 提交已变化）"
		suggestion = "请先解决冲突/退出草稿/更新分支并重新触发 CI，然后再次评论合并命令。"
	case detail == "combined status unavailable":
		summary = "暂时无法获取当前提交的检查状态"
		suggestion = "请稍后重试；如持续失败，请检查 Gitea 仓库状态接口和 CI 上报配置。"
	case detail == "changes requested":
		summary = "当前提交存在未解决的 Request changes 评审"
		suggestion = "请处理评审意见并重新提交，或由评审人重新确认。"
	case strings.HasPrefix(detail, "checks not successful:"):
		state := strings.TrimSpace(strings.TrimPrefix(detail, "checks not successful:"))
		if state == "" {
			state = "unknown"
		}
		summary = fmt.Sprintf("当前提交的检查未通过（状态：`%s`），该 PR 暂不合并", state)
		suggestion = "请查看 CI 日志修复失败项；检查全部通过后等待自动合并或再次评论合并命令。"
	case strings.HasPrefix(detail, "waiting confirmation from "):
		reviewer := strings.TrimSpace(strings.TrimPrefix(detail, "waiting confirmation from "))
		summary = fmt.Sprintf("等待指定评审人 @%s 确认当前提交，该 PR 暂不合并", reviewer)
		suggestion = fmt.Sprintf("请联系 @%s 评审并在确认后评论合并命令/提交 Approve。", reviewer)
	case strings.HasPrefix(detail, "changes requested by "):
		reviewer := strings.TrimSpace(strings.TrimPrefix(detail, "changes requested by "))
		summary = fmt.Sprintf("评审人 @%s 要求修改当前提交，该 PR 暂不合并", reviewer)
		suggestion = "请先处理评审意见并推送新提交，再重新确认。"
	case detail == "not_triggered":
		summary = "这条事件未命中项目的触发规则，未处理"
		suggestion = "请确认评论中明确 @ 了正确的机器人账号，或使用项目配置的触发标签/命令后重试。"
	case detail == "project_paused":
		summary = "项目当前处于暂停状态，这条 @ 指令未被处理"
		suggestion = "请联系管理员在控制台解除项目暂停后重试。"
	case detail == "repo_mismatch":
		summary = "事件所属仓库与项目配置不一致，未处理"
		suggestion = "请检查事件来源仓库和项目 repo 配置是否一致。"
	case detail == "resource_not_found":
		summary = "目标 Issue/PR 不存在或已被删除，未处理"
		suggestion = "请确认目标资源仍然存在，或在新的 Issue/PR 中重新 @ 机器人。"
	case detail == "unconfigured_project":
		summary = "项目未配置或未绑定到可用 worker，未处理"
		suggestion = "请在控制台检查项目配置与虚拟员工绑定关系后重试。"
	default:
		if detail != "" {
			summary = "这条 @ 指令未被处理（原因：`" + detail + "`）"
		}
	}
	_ = b
	return fmt.Sprintf("这条评论已被记录为「已忽略 / 跳过」：%s。\n\n建议：%s\n\n（本条为 ForgeAgent 自动原因回复，不会触发机器人再次处理。）", summary, suggestion)
}

// postIgnoredMentionReply posts a deterministic Gitea reply explaining why an
// explicit @mention event was ignored, using the standard delivery marker so
// retries/replays do not create duplicate comments.
func (s *Supervisor) postIgnoredMentionReply(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, reason string) error {
	if res == nil {
		return nil
	}
	if id, _ := commentWithDelivery(res.comments, b.Delivery); id > 0 {
		s.logf("worker: ignored mention reply already posted key=%s delivery=%s comment=%d; skipping duplicate", b.Key(), b.Delivery, id)
		return nil
	}
	reply := buildIgnoredMentionReply(project, b, reason)
	replayOf := replayOfForEvent(b)
	body := buildReplyBodyWithReplay(reply, s.cfg.WorkerID, s.agentRole(), b.Delivery, "ignored-"+b.Delivery, replayOf)
	commentID := int64(0)
	if b.Replay {
		if target, ok := findReplayTargetComment(res.comments, b, project.BotUsername); ok {
			if _, err := gc.EditComment(ctx, target.ID, body); err == nil {
				commentID = target.ID
				s.logf("worker: ignored mention reply updated key=%s delivery=%s comment=%d replay_of=%s", b.Key(), b.Delivery, commentID, replayOf)
			} else if gitea.IsNotFound(err) {
				s.logf("worker: ignored mention replay target comment=%d missing; creating new reply", b.Key(), target.ID)
			} else {
				return fmt.Errorf("edit ignored mention reply: %w", err)
			}
		}
	}
	if commentID == 0 {
		created, err := gc.CreateComment(ctx, b.Number, body)
		if err != nil {
			return fmt.Errorf("post ignored mention reply: %w", err)
		}
		commentID = created.ID
		s.logf("worker: ignored mention reply posted key=%s delivery=%s comment=%d reason=%s", b.Key(), b.Delivery, commentID, skipReasonDetail(reason))
	}
	if err := s.store.AddReply(state.ReplyRecord{
		Time: s.now().UTC().Format(time.RFC3339), WorkerID: s.cfg.WorkerID,
		Project: b.Project, Key: b.Key(), Domain: b.Domain, Number: b.Number,
		Delivery: b.Delivery, CommentID: commentID, ReplayOf: replayOf,
		Bytes: len(body), Excerpt: excerpt(reply, 240),
	}); err != nil {
		s.logf("worker: record ignored mention reply audit failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
	}
	return nil
}

// replyPausedMention best-effort replies to an explicit @mention when the
// project is paused (event may have been published just before pause).
func (s *Supervisor) replyPausedMention(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event) {
	if b.TriggerCommentID <= 0 {
		return
	}
	issue, err := gc.GetIssue(ctx, b.Number)
	if err != nil {
		s.logf("worker: paused mention fetch issue key=%s failed: %v", b.Key(), err)
		return
	}
	comments, err := gc.ListComments(ctx, b.Number)
	if err != nil {
		s.logf("worker: paused mention list comments key=%s failed: %v", b.Key(), err)
		return
	}
	res := &resourceData{issue: issue, comments: comments}
	if !explicitMentionTriggerComment(project, b, comments) {
		return
	}
	if err := s.postIgnoredMentionReply(ctx, gc, project, b, res, "project_paused"); err != nil {
		s.logf("worker: paused mention reply failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
	}
}
