package worker

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
)

const (
	// ReplyMarkerPrefix starts the hidden marker appended to every bot reply.
	ReplyMarkerPrefix    = "<!-- forgeagent:v1"
	replyMarkerFmt       = "\n\n<!-- forgeagent:v1 delivery=%s msg=%s worker_id=%s -->"
	replyReplayMarkerFmt = "\n\n<!-- forgeagent:v1 delivery=%s msg=%s worker_id=%s replay_of=%s -->"
)

// Decision is the outcome of trigger evaluation for one event.
type Decision struct {
	Triggered       bool
	Reasons         []string
	Instructions    []string
	NewComments     []gitea.Comment
	MaxCommentID    int64
	MatchedLabels   []string
	MatchedCommands []string
}

func isBotComment(c gitea.Comment, botUsername string) bool {
	if strings.Contains(c.Body, ReplyMarkerPrefix) {
		return true
	}
	return botUsername != "" && strings.EqualFold(strings.TrimSpace(c.User.Login), botUsername)
}

func botParticipated(botUsername string, comments []gitea.Comment, hasSession bool) bool {
	if hasSession {
		return true
	}
	for _, c := range comments {
		if isBotComment(c, botUsername) {
			return true
		}
	}
	return false
}

func containsLogin(list []gitea.User, login string) bool {
	if login == "" {
		return false
	}
	for _, u := range list {
		if strings.EqualFold(strings.TrimSpace(u.Login), login) {
			return true
		}
	}
	return false
}

func hasCommentWithDelivery(comments []gitea.Comment, delivery string) bool {
	needle := fmt.Sprintf("<!-- forgeagent:v1 delivery=%s ", delivery)
	for _, c := range comments {
		if strings.Contains(c.Body, needle) {
			return true
		}
	}
	return false
}

// evaluateTriggers applies generic human-AI collaboration rules to a event.
// It never mutates state; the caller advances cursors and persists results.
func evaluateTriggers(project *ProjectConfig, b event.Event, issue *gitea.Issue, pr *gitea.PullRequest, comments []gitea.Comment, lastCommentID int64, hasSession bool) Decision {
	t := &project.Triggers
	d := Decision{}
	for _, c := range comments {
		if c.ID > d.MaxCommentID {
			d.MaxCommentID = c.ID
		}
	}
	var newHuman []gitea.Comment
	for _, c := range comments {
		if c.ID > lastCommentID && !isBotComment(c, project.BotUsername) {
			newHuman = append(newHuman, c)
		}
	}
	d.NewComments = newHuman

	// 1. Mentions and slash commands in new human comments. This check runs
	// for every event kind so a event coalesced into a later event still wakes
	// the assistant. The configured Gitea bot account is always mentionable via
	// its native @username syntax, even when mention_names omits it.
	mentionNames := append([]string(nil), t.MentionNames...)
	if bot := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(project.BotUsername)), "@"); bot != "" {
		if _, ok := splitMentionName(mentionNames, "@"+bot); !ok {
			mentionNames = append(mentionNames, "@"+bot)
		}
	}
	commentTriggered := false
	for _, c := range newHuman {
		var matched []string
		for _, name := range mentionNames {
			if containsMention(c.Body, name) {
				matched = append(matched, name)
			}
		}
		for _, cmd := range t.SlashCommands {
			if containsSlashCommand(c.Body, cmd) {
				matched = append(matched, cmd)
			}
		}
		for _, m := range matched {
			if !containsFold(d.MatchedCommands, m) {
				d.MatchedCommands = append(d.MatchedCommands, m)
			}
		}
	}
	if len(d.MatchedCommands) > 0 {
		commentTriggered = true
		d.Triggered = true
		d.Reasons = append(d.Reasons, "comment ("+strings.Join(d.MatchedCommands, ", ")+")")
	}

	// 2. Continue an active human-AI thread without requiring a mention.
	if t.ReplyWithoutMention && len(newHuman) > 0 && !commentTriggered && botParticipated(project.BotUsername, comments, hasSession) {
		d.Triggered = true
		d.Reasons = append(d.Reasons, "thread_reply")
	}

	// 3. Label trigger (only on label events and when a configured label is
	// still present on the resource).
	if b.Kind == "label" && b.Action != "label_cleared" && issue != nil {
		labels := issue.Labels
		for _, want := range t.Labels {
			for _, got := range labels {
				if strings.EqualFold(strings.TrimSpace(got.Name), want) {
					if !containsFold(d.MatchedLabels, got.Name) {
						d.MatchedLabels = append(d.MatchedLabels, got.Name)
					}
				}
			}
		}
		if len(d.MatchedLabels) > 0 {
			d.Triggered = true
			d.Reasons = append(d.Reasons, "label ("+strings.Join(d.MatchedLabels, ", ")+")")
			var prompts []string
			for _, label := range d.MatchedLabels {
				if p := t.LabelPrompts[strings.ToLower(label)]; p != "" {
					prompts = append(prompts, p)
				}
			}
			if len(prompts) > 0 {
				d.Instructions = append(d.Instructions, strings.Join(prompts, "\n"))
			} else {
				d.Instructions = append(d.Instructions,
					fmt.Sprintf("The label(s) %s were applied by %s. Carry out the task this label represents for this %s.",
						strings.Join(d.MatchedLabels, ", "), actorOrUnknown(b.Actor), domainWord(b.Domain)))
			}
		}
	}

	// 4. Assignment to the bot account.
	if b.Kind == "assign" && t.OnAssign && b.Action == "assigned" && project.BotUsername != "" && issue != nil &&
		containsLogin(issue.Assignees, project.BotUsername) {
		d.Triggered = true
		d.Reasons = append(d.Reasons, "assigned")
		d.Instructions = append(d.Instructions,
			fmt.Sprintf("You were assigned to this %s by %s. Analyze the request and carry out the work.",
				domainWord(b.Domain), actorOrUnknown(b.Actor)))
	}

	// 5. Pull request review requested from the bot account.
	if b.Kind == "review_request" && t.OnReviewRequest && b.Action == "review_requested" &&
		project.BotUsername != "" && pr != nil && containsLogin(pr.RequestedReviewers, project.BotUsername) {
		d.Triggered = true
		d.Reasons = append(d.Reasons, "review_requested")
		d.Instructions = append(d.Instructions,
			fmt.Sprintf("A review was requested from you for this pull request by %s. Provide a concise, actionable review of the changes.",
				actorOrUnknown(b.Actor)))
	}

	// 6. New or updated pull requests, when enabled.
	if b.Domain == event.DomainPR && b.Kind == "state" && t.OnPROpen && (b.Action == "opened" || b.Action == "reopened") {
		d.Triggered = true
		d.Reasons = append(d.Reasons, "pr_"+b.Action)
		d.Instructions = append(d.Instructions,
			fmt.Sprintf("This pull request was %s by %s. Review the changes and post your findings.", b.Action, actorOrUnknown(b.Actor)))
	}
	if b.Domain == event.DomainPR && b.Kind == "sync" && t.OnPRSync {
		d.Triggered = true
		d.Reasons = append(d.Reasons, "pr_synchronized")
		d.Instructions = append(d.Instructions,
			fmt.Sprintf("New commits were pushed to this pull request by %s. Review the updated changes.", actorOrUnknown(b.Actor)))
	}

	// 7. Manual replay from the control plane forces a turn even when the
	// comment cursor is already up to date (no new comments).
	if b.Replay {
		d.Triggered = true
		d.Reasons = append(d.Reasons, "manual_replay")
		d.Instructions = append(d.Instructions,
			"A manual replay of this event was requested from the control plane. Re-check the current Gitea state and post an updated, useful reply even if there are no new human comments.")
	}
	return d
}

func actorOrUnknown(actor string) string {
	if strings.TrimSpace(actor) == "" {
		return "a collaborator"
	}
	return "@" + actor
}

func domainWord(domain string) string {
	if domain == event.DomainPR {
		return "pull request"
	}
	return "issue"
}

func containsFold(list []string, v string) bool {
	for _, item := range list {
		if strings.EqualFold(item, v) {
			return true
		}
	}
	return false
}

func splitMentionName(list []string, name string) (string, bool) {
	for _, item := range list {
		if strings.EqualFold(item, name) {
			return item, true
		}
	}
	return "", false
}

// containsMention reports whether text mentions name (e.g. "@agent") as a
// standalone token. Case-insensitive. "@agent" must not match "@agents" or
// "user@agent".
func containsMention(text, name string) bool {
	if name == "" {
		return false
	}
	return containsBoundedToken(strings.ToLower(text), strings.ToLower(name), func(r rune) bool {
		// Left boundary: not a word character / '-' / '@'.
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '@')
	}, func(r rune) bool {
		// Right boundary: not a word character / '-'.
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
	})
}

// containsSlashCommand reports whether text contains cmd (e.g. "/agent") at
// the start of a line or after whitespace, as a standalone token.
func containsSlashCommand(text, cmd string) bool {
	if cmd == "" {
		return false
	}
	return containsBoundedToken(strings.ToLower(text), strings.ToLower(cmd), func(r rune) bool {
		return unicode.IsSpace(r)
	}, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
	})
}

func containsBoundedToken(text, token string, leftOK, rightOK func(rune) bool) bool {
	if token == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(text[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		left := true
		if start > 0 {
			r, _ := utf8.DecodeLastRuneInString(text[:start])
			left = leftOK(r)
		}
		right := true
		if end < len(text) {
			r, _ := utf8.DecodeRuneInString(text[end:])
			right = rightOK(r)
		}
		if left && right {
			return true
		}
		offset = start + 1
		if offset >= len(text) {
			return false
		}
	}
}
