package worker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

var (
	summaryCommentRefRE = regexp.MustCompile(`评论\s*#(\d+)`)
	summaryReviewRefRE  = regexp.MustCompile(`评审\s*#(\d+)`)
	summaryInlineRefRE  = regexp.MustCompile(`行内\s*#(\d+)`)
	summarySectionRefRE = regexp.MustCompile(`§\d+(?:\.\d+)*(?:[ \t]*[、,，/和及][ \t]*§\d+(?:\.\d+)*)*`)
)

const (
	issueDesignSummaryStartMarker = "<!-- forgeagent:design-summary:start -->"
	issueDesignSummaryEndMarker   = "<!-- forgeagent:design-summary:end -->"
	prReviewSummaryStartMarker    = "<!-- forgeagent:pr-review-summary:start -->"
	prReviewSummaryEndMarker      = "<!-- forgeagent:pr-review-summary:end -->"
	maxSummaryHistory             = 8
)

// upsertManagedBodyBlock inserts or replaces one marker-delimited block while
// preserving all human-authored content outside the markers.
func upsertManagedBodyBlock(body, start, end, content string) (string, bool, error) {
	if strings.TrimSpace(start) == "" || strings.TrimSpace(end) == "" {
		return body, false, errors.New("managed block markers are required")
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return body, false, errors.New("managed block content is empty")
	}
	if strings.Contains(content, start) || strings.Contains(content, end) {
		return body, false, errors.New("managed block content contains its own markers")
	}
	startIdx := strings.Index(body, start)
	endIdx := strings.Index(body, end)
	if startIdx < 0 && endIdx < 0 {
		block := start + "\n" + content + "\n" + end
		if body == "" {
			return block, true, nil
		}
		return block + "\n\n" + body, true, nil
	}
	if startIdx < 0 || endIdx < 0 || endIdx < startIdx {
		return body, false, errors.New("malformed managed block marker pair")
	}
	if strings.Count(body, start) != 1 || strings.Count(body, end) != 1 {
		return body, false, errors.New("duplicate managed block markers")
	}
	newBody := body[:startIdx+len(start)] + "\n" + content + "\n" + body[endIdx:]
	return newBody, newBody != body, nil
}

func isMarkdownHeading(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "#") {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == '#' {
		n++
	}
	return n >= 1 && n <= 6 && (n == len(trimmed) || trimmed[n] == ' ')
}

func markdownRef(label, url string) string {
	if strings.TrimSpace(url) == "" {
		return label
	}
	return "[" + label + "](" + url + ")"
}

func giteaResourceURL(project *ProjectConfig, b event.Event) string {
	if project == nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(project.GiteaURL), "/")
	repo := strings.Trim(strings.TrimSpace(project.Repo), "/")
	if base == "" || repo == "" || b.Number <= 0 {
		return ""
	}
	route := "issues"
	if b.Domain == event.DomainPR {
		route = "pulls"
	}
	return fmt.Sprintf("%s/%s/%s/%d", base, repo, route, b.Number)
}

func summaryCommentURL(baseURL string, id string) string {
	if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(id) == "" {
		return ""
	}
	return baseURL + "#issuecomment-" + id
}

// linkifySummaryReferences converts stable IDs/section refs produced by the
// prompt into deterministic Gitea links. Unknown/unavailable URLs stay as
// plain text; the model never supplies raw URLs.
func linkifySummaryReferences(section, resourceURL string, sectionURL string, isPR bool) string {
	if strings.TrimSpace(section) == "" {
		return section
	}
	out := summaryCommentRefRE.ReplaceAllStringFunc(section, func(m string) string {
		id := summaryCommentRefRE.FindStringSubmatch(m)[1]
		return markdownRef("评论 #"+id, summaryCommentURL(resourceURL, id))
	})
	out = summaryInlineRefRE.ReplaceAllStringFunc(out, func(m string) string {
		id := summaryInlineRefRE.FindStringSubmatch(m)[1]
		return markdownRef("行内 #"+id, summaryCommentURL(resourceURL, id))
	})
	out = summaryReviewRefRE.ReplaceAllStringFunc(out, func(m string) string {
		id := summaryReviewRefRE.FindStringSubmatch(m)[1]
		// Gitea review objects do not have a reliable public anchor across
		// versions; link to the PR conversation where the review is shown.
		target := ""
		if isPR {
			target = resourceURL
		}
		return markdownRef("评审 #"+id, target)
	})
	if strings.TrimSpace(sectionURL) != "" {
		out = summarySectionRefRE.ReplaceAllStringFunc(out, func(m string) string {
			return markdownRef(m, sectionURL)
		})
	}
	return out
}

// linkifySummarySection rewrites only the specified summary section of a
// canonical design/repair comment, leaving the rest of the comment untouched.
func linkifySummarySection(body, headingPrefix, resourceURL, sectionURL string, isPR bool) string {
	if strings.TrimSpace(body) == "" {
		return body
	}
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), headingPrefix) {
			start = i
			break
		}
	}
	if start < 0 {
		return body
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if isMarkdownHeading(strings.TrimSpace(lines[i])) {
			end = i
			break
		}
	}
	section := strings.Join(lines[start:end], "\n")
	linked := linkifySummaryReferences(section, resourceURL, sectionURL, isPR)
	out := make([]string, 0, len(lines))
	out = append(out, lines[:start]...)
	out = append(out, strings.Split(linked, "\n")...)
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n")
}

func appendDesignHistory(existing []state.DesignHistoryRef, round int, commentID int64) []state.DesignHistoryRef {
	if round <= 0 || commentID <= 0 {
		return existing
	}
	out := make([]state.DesignHistoryRef, 0, len(existing)+1)
	replaced := false
	for _, h := range existing {
		if h.Round == round {
			if !replaced {
				out = append(out, state.DesignHistoryRef{Round: round, CommentID: commentID})
				replaced = true
			}
			continue
		}
		out = append(out, h)
	}
	if !replaced {
		out = append(out, state.DesignHistoryRef{Round: round, CommentID: commentID})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Round < out[j].Round })
	if len(out) > maxSummaryHistory {
		out = out[len(out)-maxSummaryHistory:]
	}
	return out
}

func appendPRRepairHistory(existing []state.PRRepairHistoryRef, commentID int64, head string) []state.PRRepairHistoryRef {
	if commentID <= 0 {
		return existing
	}
	head = strings.TrimSpace(head)
	out := make([]state.PRRepairHistoryRef, 0, len(existing)+1)
	replaced := false
	for _, h := range existing {
		if h.CommentID == commentID {
			if !replaced {
				out = append(out, state.PRRepairHistoryRef{CommentID: commentID, HeadSHA: head})
				replaced = true
			}
			continue
		}
		out = append(out, h)
	}
	if !replaced {
		out = append(out, state.PRRepairHistoryRef{CommentID: commentID, HeadSHA: head})
	}
	if len(out) > maxSummaryHistory {
		out = out[len(out)-maxSummaryHistory:]
	}
	return out
}

func buildIssueDesignSummaryContent(rec *state.ResourceState, issueURL string) string {
	if rec == nil || rec.DesignRound <= 0 || rec.DesignCommentID <= 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 最新设计状态\n\n")
	approved := rec.DesignPhase == "approved" || strings.TrimSpace(rec.ApprovedAt) != "" || rec.ApprovedDesignCommentID > 0
	status := "待评审"
	if approved {
		status = "已批准"
	}
	designCommentID := fmt.Sprintf("%d", rec.DesignCommentID)
	designCommentURL := summaryCommentURL(issueURL, designCommentID)
	fmt.Fprintf(&sb, "- 当前版本：r%d（%s）%s\n",
		rec.DesignRound, status, markdownRef("#"+designCommentID, designCommentURL))
	approvedDesignID := rec.ApprovedDesignCommentID
	if approvedDesignID <= 0 && approved {
		approvedDesignID = rec.DesignCommentID
	}
	if approved && approvedDesignID > 0 && approvedDesignID != rec.DesignCommentID {
		approvedURL := summaryCommentURL(issueURL, fmt.Sprintf("%d", approvedDesignID))
		fmt.Fprintf(&sb, "- 已批准设计评论：%s\n", markdownRef("#"+fmt.Sprintf("%d", approvedDesignID), approvedURL))
	}
	if approved {
		if actor := strings.TrimSpace(rec.ApprovedBy); actor != "" {
			fmt.Fprintf(&sb, "- 批准人：@%s\n", actor)
		}
		if at := strings.TrimSpace(rec.ApprovedAt); at != "" {
			fmt.Fprintf(&sb, "- 批准时间：%s\n", at)
		}
	}
	history := appendDesignHistory(rec.DesignHistory, rec.DesignRound, rec.DesignCommentID)
	var links []string
	for _, h := range history {
		// 当前最新轮次已在状态/最新设计评论行展示，历史只列此前轮次，避免同一链接重复。
		if h.Round == rec.DesignRound || h.CommentID == rec.DesignCommentID {
			continue
		}
		if approved && approvedDesignID > 0 && h.CommentID == approvedDesignID {
			continue
		}
		url := summaryCommentURL(issueURL, fmt.Sprintf("%d", h.CommentID))
		links = append(links, fmt.Sprintf("r%d %s", h.Round, markdownRef("#"+fmt.Sprintf("%d", h.CommentID), url)))
	}
	if len(links) > 0 {
		fmt.Fprintf(&sb, "- 历史设计：%s\n", strings.Join(links, " · "))
	}
	return strings.TrimSpace(sb.String())
}

func buildPRReviewSummaryContent(rec *state.ResourceState, head, branch string, replyCommentID int64, prURL string) string {
	if rec == nil || replyCommentID <= 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 最新评审修复状态\n\n")
	if head = strings.TrimSpace(head); head != "" {
		short := head
		if len(short) > 8 {
			short = short[:8]
		}
		fmt.Fprintf(&sb, "- 当前 head：`%s`\n", short)
	}
	replyURL := summaryCommentURL(prURL, fmt.Sprintf("%d", replyCommentID))
	fmt.Fprintf(&sb, "- 最新修复回复：%s\n",
		markdownRef("#"+fmt.Sprintf("%d", replyCommentID), replyURL))
	if branch = strings.TrimSpace(branch); branch != "" {
		fmt.Fprintf(&sb, "- 分支：`%s`\n", branch)
	}
	history := appendPRRepairHistory(rec.PRRepairHistory, replyCommentID, head)
	var links []string
	for _, h := range history {
		// 最新修复回复已单独展示，历史只列此前的修复回复。
		if h.CommentID == replyCommentID {
			continue
		}
		url := summaryCommentURL(prURL, fmt.Sprintf("%d", h.CommentID))
		label := "#" + fmt.Sprintf("%d", h.CommentID)
		if short := strings.TrimSpace(h.HeadSHA); short != "" {
			if len(short) > 8 {
				short = short[:8]
			}
			label += "（" + short + "）"
		}
		links = append(links, markdownRef(label, url))
	}
	if len(links) > 0 {
		fmt.Fprintf(&sb, "- 历史修复：%s\n", strings.Join(links, " · "))
	}
	return strings.TrimSpace(sb.String())
}

func (s *Supervisor) updateManagedBodyBlock(ctx context.Context, gc *gitea.Client, b event.Event, start, end, content, kind string) {
	if gc == nil || b.Number <= 0 || strings.TrimSpace(content) == "" {
		return
	}
	issue, err := gc.GetIssue(ctx, b.Number)
	if err != nil {
		s.logf("worker: sync %s summary body failed key=%s: get resource: %v", kind, b.Key(), err)
		return
	}
	newBody, changed, err := upsertManagedBodyBlock(issue.Body, start, end, content)
	if err != nil {
		s.logf("worker: sync %s summary body skipped key=%s: %v", kind, b.Key(), err)
		return
	}
	if !changed {
		return
	}
	if err := gc.EditIssueBody(ctx, b.Number, newBody); err != nil {
		s.logf("worker: sync %s summary body failed key=%s: %v", kind, b.Key(), err)
		return
	}
	s.logf("worker: synced %s summary body key=%s bytes=%d", kind, b.Key(), len(newBody))
}

func (s *Supervisor) syncIssueDesignSummary(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, rec *state.ResourceState) {
	if rec == nil || rec.DesignRound <= 0 || rec.DesignCommentID <= 0 {
		return
	}
	content := buildIssueDesignSummaryContent(rec, giteaResourceURL(project, b))
	if content == "" {
		return
	}
	s.updateManagedBodyBlock(ctx, gc, b, issueDesignSummaryStartMarker, issueDesignSummaryEndMarker, content, "issue-design")
}

func (s *Supervisor) syncPRReviewSummary(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, rec *state.ResourceState, replyCommentID int64) {
	if rec == nil || replyCommentID <= 0 {
		return
	}
	head := strings.TrimSpace(rec.HeadSHA)
	branch := strings.TrimSpace(rec.Branch)
	if gc != nil && b.Number > 0 {
		if pr, err := gc.GetPullRequest(ctx, b.Number); err == nil && pr != nil {
			if sha := strings.TrimSpace(pr.Head.SHA); sha != "" {
				head = sha
			}
			if branch == "" {
				branch = strings.TrimSpace(pr.Head.Ref)
			}
		} else if err != nil {
			s.logf("worker: sync PR summary body preload key=%s failed: %v", b.Key(), err)
		}
	}
	rec.PRRepairHistory = appendPRRepairHistory(rec.PRRepairHistory, replyCommentID, head)
	content := buildPRReviewSummaryContent(rec, head, branch, replyCommentID, giteaResourceURL(project, b))
	if content == "" {
		return
	}
	s.updateManagedBodyBlock(ctx, gc, b, prReviewSummaryStartMarker, prReviewSummaryEndMarker, content, "pr-review")
}
