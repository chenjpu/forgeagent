package worker

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

func int64String(n int64) string { return strconv.FormatInt(n, 10) }

func TestUpsertManagedBodyBlock(t *testing.T) {
	start, end := "<!-- s -->", "<!-- e -->"

	got, changed, err := upsertManagedBodyBlock("human description", start, end, "summary v1")
	if err != nil || !changed {
		t.Fatalf("insert changed=%v err=%v", changed, err)
	}
	if !strings.HasPrefix(got, start+"\nsummary v1\n"+end+"\n\nhuman description") {
		t.Fatalf("inserted body = %q", got)
	}

	got2, changed, err := upsertManagedBodyBlock(got, start, end, "summary v2")
	if err != nil || !changed {
		t.Fatalf("replace changed=%v err=%v", changed, err)
	}
	if !strings.Contains(got2, start+"\nsummary v2\n"+end) || strings.Contains(got2, "summary v1") ||
		!strings.HasSuffix(got2, "\n\nhuman description") {
		t.Fatalf("replaced body = %q", got2)
	}

	got3, changed, err := upsertManagedBodyBlock(got2, start, end, "summary v2")
	if err != nil || changed || got3 != got2 {
		t.Fatalf("idempotent changed=%v err=%v body=%q", changed, err, got3)
	}

	for _, bad := range []string{
		start + "\norphan",
		end + "\norphan",
		end + "\ncontent\n" + start,
		start + "\na\n" + end + "\n" + start + "\nb\n" + end,
	} {
		if out, changed, err := upsertManagedBodyBlock(bad, start, end, "x"); err == nil || changed || out != bad {
			t.Fatalf("malformed body accepted changed=%v err=%v body=%q", changed, err, out)
		}
	}
	if _, _, err := upsertManagedBodyBlock("body", start, end, "x"+start); err == nil {
		t.Fatal("content containing marker must be rejected")
	}
}

func TestLinkifySummarySection(t *testing.T) {
	issueURL := "https://git.example/o/r/issues/14"
	commentURL := issueURL + "#issuecomment-4515"
	body := "intro\n\n## 本版修订摘要（r2）\n\n| 来源 | 问题/需求 | 处理结果 | 对应变更 |\n|---|---|---|---|\n| 评论 #4500 @alice | 补充附件 | 已采纳 | 见 §3、§5 |\n\n上一版设计：r1（评论 #2659）\n\n# 设计标题\nshould not touch"
	got := linkifySummarySection(body, "## 本版修订摘要", issueURL, commentURL, false)
	for _, want := range []string{
		"[评论 #4500](" + issueURL + "#issuecomment-4500)",
		"[§3、§5](" + commentURL + ")",
		"[评论 #2659](" + issueURL + "#issuecomment-2659)",
		"should not touch",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("linkified section missing %q:\n%s", want, got)
		}
	}

	prURL := "https://git.example/o/r/pulls/71"
	prReply := "## 本轮评审处理摘要\n\n| 来源 | 评审意见 | 处理结果 | 代码/验证 |\n|---|---|---|---|\n| 评审 #1 @alice | 修复 | 已修复 | x.go |\n| 行内 #7 @alice | 补测试 | 已修复 | y.go |"
	prGot := linkifySummarySection(prReply, "## 本轮评审处理摘要", prURL, prURL+"#issuecomment-99", true)
	for _, want := range []string{
		"[评审 #1](" + prURL + ")",
		"[行内 #7](" + prURL + "#issuecomment-7)",
	} {
		if !strings.Contains(prGot, want) {
			t.Fatalf("PR linkified section missing %q:\n%s", want, prGot)
		}
	}
}

func TestWorkflowIssueDesignSummaryBodyBlock(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(70, gitea.Issue{Title: "Summary body", Body: "Original issue description", State: "open", User: gitea.User{Login: "alice"}})
	g.addComment(70, "alice", "@agent 启动设计")
	o.queueReplies("## 设计说明（r1）\n\n### 1. 背景\n初始设计")
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "sum-r1", 70, "alice")); err != nil {
		t.Fatalf("r1: %v", err)
	}
	rec, _, _ := sup.store.Resource("gitea/demo/issue/70")
	r1DesignID := rec.DesignCommentID
	issueURL := strings.TrimRight(g.server.URL, "/") + "/o/r/issues/70"
	body := g.issue(70).Body
	for _, want := range []string{
		issueDesignSummaryStartMarker, issueDesignSummaryEndMarker,
		"## 最新设计状态",
		"当前版本：r1（待评审）[#" + int64String(r1DesignID) + "](" + issueURL + "#issuecomment-" + int64String(r1DesignID) + ")",
		"Original issue description",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("r1 issue body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "## 本版修订摘要") || strings.Contains(body, "最新设计评论：") ||
		strings.Contains(body, "历史设计：") || strings.Count(body, issueDesignSummaryStartMarker) != 1 ||
		!strings.HasPrefix(body, issueDesignSummaryStartMarker) {
		t.Fatalf("r1 body should be compact, deduplicated and marker-delimited:\n%s", body)
	}

	c := g.addComment(70, "alice", "@agent 请补充回滚方案")
	r2Reply := "## 本版修订摘要（r2）\n\n| 来源 | 问题/需求 | 处理结果 | 对应变更 |\n|---|---|---|---|\n| 评论 #" + int64String(c.ID) + " @alice | 补充回滚方案 | 已采纳 | §4 回滚 |\n\n上一版设计：r1（评论 #" + int64String(r1DesignID) + "）\n\n# 设计说明（r2）\n\n### 1. 背景\n更新后的设计"
	o.queueReplies(r2Reply)
	if err := sup.handle(ctx, workflowEvent(event.DomainIssue, "comment", "created", "sum-r2", 70, "alice")); err != nil {
		t.Fatalf("r2: %v", err)
	}
	rec, _, _ = sup.store.Resource("gitea/demo/issue/70")
	r2ID := rec.DesignCommentID
	body = g.issue(70).Body
	for _, want := range []string{
		"当前版本：r2（待评审）[#" + int64String(r2ID) + "](" + issueURL + "#issuecomment-" + int64String(r2ID) + ")",
		"历史设计：r1 [#" + int64String(r1DesignID) + "](" + issueURL + "#issuecomment-" + int64String(r1DesignID) + ")",
		"Original issue description",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("r2 issue body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "## 本版修订摘要") || strings.Contains(body, "最新设计评论：") ||
		strings.Contains(body, "历史设计：r1 [#"+int64String(r1DesignID)+"]("+issueURL+"#issuecomment-"+int64String(r1DesignID)+") · r2 ") ||
		strings.Count(body, issueDesignSummaryStartMarker) != 1 {
		t.Fatalf("r2 body should stay compact and exclude current round from history:\n%s", body)
	}
	var designComment string
	for _, cm := range g.commentsFor(70) {
		if cm.ID == r2ID {
			designComment = cm.Body
		}
	}
	// The canonical design comment keeps the summary table and gets
	// deterministic links to source comments, section refs and previous round.
	for _, want := range []string{
		"## 本版修订摘要（r2）",
		"[评论 #" + int64String(c.ID) + "](" + issueURL + "#issuecomment-" + int64String(c.ID) + ")",
		"[§4](" + issueURL + "#issuecomment-" + int64String(r2ID) + ") 回滚",
		"上一版设计：r1（[评论 #" + int64String(r1DesignID) + "](" + issueURL + "#issuecomment-" + int64String(r1DesignID) + ")）",
	} {
		if !strings.Contains(designComment, want) {
			t.Fatalf("r2 design comment missing %q:\n%s", want, designComment)
		}
	}

	confirm := g.addComment(70, "alice", "@agent 确定，进入开发")
	ev := workflowEvent(event.DomainIssue, "comment", "created", "sum-approve", 70, "alice")
	ev.TriggerCommentID = confirm.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("approve: %v", err)
	}
	body = g.issue(70).Body
	for _, want := range []string{
		"当前版本：r2（已批准）[#" + int64String(r2ID) + "](" + issueURL + "#issuecomment-" + int64String(r2ID) + ")",
		"批准人：@alice", "批准时间：", "Original issue description", "历史设计：r1 ",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("approved issue body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "## 本版修订摘要") || strings.Count(body, issueDesignSummaryStartMarker) != 1 {
		t.Fatalf("approved issue body corrupted:\n%s", body)
	}
}

func TestWorkflowPRReviewSummaryBodyBlock(t *testing.T) {
	g, o, sup, _ := newWorkflowFixture(t)
	ctx := context.Background()
	pr := gitea.PullRequest{Title: "PR summary body", State: "open", Mergeable: true, User: gitea.User{Login: "alice"}}
	pr.Head.Ref = "feat/pr-summary"
	pr.Head.SHA = "pr-summary-head"
	pr.Base.Ref = "main"
	pr.RequestedReviewers = []gitea.User{{Login: "alice"}}
	pr.Labels = []gitea.Label{{ID: 4, Name: "status/needs-human-review"}}
	g.seedPR(71, pr, gitea.Issue{State: "open", Body: "Original PR body", User: gitea.User{Login: "alice"}, Labels: pr.Labels})
	g.status["pr-summary-head"] = "success"
	g.addReview(71, gitea.Review{ID: 1, State: "REQUEST_CHANGES", Body: "请修复边界", User: gitea.User{Login: "alice"}, CommitID: "pr-summary-head"})
	o.queueReplies("## 本轮评审处理摘要\n\n| 来源 | 评审意见 | 处理结果 | 代码/验证 |\n|---|---|---|---|\n| 评审 #1 @alice | 请修复边界 | 已修复 | internal/x.go；测试通过 |\n| 行内 #7 @alice `x.go:1` | 补充校验 | 已修复 | internal/x.go；测试通过 |\n\n修复完成。")
	if err := sup.handle(ctx, workflowEvent(event.DomainPR, "review", "submitted", "pr-sum-1", 71, "alice")); err != nil {
		t.Fatalf("pr repair: %v", err)
	}
	rec, _, _ := sup.store.Resource("gitea/demo/pr/71")
	if rec.ReplyPlaceholderID != 0 {
		t.Fatalf("reply placeholder not cleared: %+v", rec)
	}
	replyID := int64(0)
	replyBody := ""
	for _, c := range g.commentsFor(71) {
		if strings.Contains(c.Body, "## 本轮评审处理摘要") {
			replyID = c.ID
			replyBody = c.Body
		}
	}
	if replyID == 0 {
		t.Fatalf("missing PR repair reply with summary: %+v", g.commentsFor(71))
	}
	prURL := strings.TrimRight(g.server.URL, "/") + "/o/r/pulls/71"
	// The canonical reply keeps the summary and gets deterministic links.
	for _, want := range []string{
		"## 本轮评审处理摘要",
		"[评审 #1](" + prURL + ")",
		"[行内 #7](" + prURL + "#issuecomment-7)",
	} {
		if !strings.Contains(replyBody, want) {
			t.Fatalf("PR reply comment missing %q:\n%s", want, replyBody)
		}
	}
	body := g.issue(71).Body
	for _, want := range []string{
		prReviewSummaryStartMarker, prReviewSummaryEndMarker,
		"## 最新评审修复状态", "当前 head：`pr-summa`",
		"最新修复回复：[#" + int64String(replyID) + "](" + prURL + "#issuecomment-" + int64String(replyID) + ")",
		"分支：`feat/pr-summary`",
		"Original PR body",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("PR summary body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "## 本轮评审处理摘要") || strings.Contains(body, "历史修复：") ||
		strings.Count(body, prReviewSummaryStartMarker) != 1 || !strings.HasPrefix(body, prReviewSummaryStartMarker) {
		t.Fatalf("PR marker placement/compactness/dedup invalid:\n%s", body)
	}
}

func TestSummaryCardsExcludeCurrentFromHistory(t *testing.T) {
	rec := &state.ResourceState{
		DesignRound:     3,
		DesignCommentID: 300,
		DesignPhase:     "review",
		DesignHistory: []state.DesignHistoryRef{
			{Round: 1, CommentID: 100},
			{Round: 2, CommentID: 200},
			{Round: 3, CommentID: 300},
		},
	}
	issueURL := "https://git.example/o/r/issues/14"
	got := buildIssueDesignSummaryContent(rec, issueURL)
	if !strings.Contains(got, "当前版本：r3（待评审）[#300](https://git.example/o/r/issues/14#issuecomment-300)") {
		t.Fatalf("issue current version line should carry latest comment link, got:\n%s", got)
	}
	if strings.Contains(got, "最新设计评论：") {
		t.Fatalf("issue card should not repeat latest design comment line:\n%s", got)
	}
	wantHistory := "历史设计：r1 [#100](https://git.example/o/r/issues/14#issuecomment-100) · r2 [#200](https://git.example/o/r/issues/14#issuecomment-200)"
	if !strings.Contains(got, wantHistory) {
		t.Fatalf("issue history should exclude current round, got:\n%s", got)
	}
	if strings.Contains(got, "· r3 [#300]") {
		t.Fatalf("issue history duplicated current round:\n%s", got)
	}

	prURL := "https://git.example/o/r/pulls/71"
	pr := buildPRReviewSummaryContent(&state.ResourceState{
		PRRepairHistory: []state.PRRepairHistoryRef{
			{CommentID: 10, HeadSHA: "aaaaaaaa"},
			{CommentID: 20, HeadSHA: "bbbbbbbb"},
		},
	}, "bbbbbbbb", "feat/x", 20, prURL)
	wantPRHistory := "历史修复：[#10（aaaaaaaa）](https://git.example/o/r/pulls/71#issuecomment-10)"
	if !strings.Contains(pr, wantPRHistory) {
		t.Fatalf("PR history should exclude current reply, got:\n%s", pr)
	}
	if strings.Contains(pr, "历史修复：[#20") {
		t.Fatalf("PR history duplicated current reply:\n%s", pr)
	}
}
