package worker

import (
	"fmt"
	"strings"

	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

const maxDeferredFeedbackItems = 12

func deferredFromComment(c gitea.Comment) state.DeferredFeedback {
	return state.DeferredFeedback{
		Kind:   "comment",
		ID:     c.ID,
		Author: strings.TrimSpace(c.User.Login),
		Body:   sanitizeCheckpointText(c.Body, 1200),
	}
}

func deferredFromReview(rv gitea.Review) state.DeferredFeedback {
	return state.DeferredFeedback{
		Kind:        "review",
		ID:          rv.ID,
		Author:      strings.TrimSpace(rv.User.Login),
		Body:        sanitizeCheckpointText(rv.Body, 1200),
		ReviewState: strings.ToUpper(strings.TrimSpace(rv.State)),
	}
}

func deferredFromInline(rc gitea.ReviewComment) state.DeferredFeedback {
	return state.DeferredFeedback{
		Kind:   "inline",
		ID:     rc.ID,
		Author: strings.TrimSpace(rc.User.Login),
		Body:   sanitizeCheckpointText(rc.Body, 1200),
		Path:   strings.TrimSpace(rc.Path),
	}
}

func appendDeferredFeedback(existing []state.DeferredFeedback, add ...state.DeferredFeedback) []state.DeferredFeedback {
	if len(add) == 0 {
		return existing
	}
	out := make([]state.DeferredFeedback, 0, len(existing)+len(add))
	seen := make(map[string]int, len(existing)+len(add))
	addOne := func(item state.DeferredFeedback) {
		if item.ID == 0 || strings.TrimSpace(item.Body) == "" && strings.TrimSpace(item.Path) == "" {
			return
		}
		key := fmt.Sprintf("%s:%d", strings.ToLower(strings.TrimSpace(item.Kind)), item.ID)
		if idx, ok := seen[key]; ok {
			// Keep the latest sanitized content for the same comment/review.
			out[idx] = item
			return
		}
		seen[key] = len(out)
		out = append(out, item)
	}
	for _, item := range existing {
		addOne(item)
	}
	for _, item := range add {
		addOne(item)
	}
	if len(out) > maxDeferredFeedbackItems {
		out = out[len(out)-maxDeferredFeedbackItems:]
	}
	return out
}

func deferredFeedbackPromptLines(items []state.DeferredFeedback, resourceLabel string) []string {
	if len(items) == 0 {
		return nil
	}
	resourceLabel = strings.TrimSpace(resourceLabel)
	if resourceLabel == "" {
		resourceLabel = "PR"
	}
	out := []string{
		fmt.Sprintf("Earlier unaddressed %s feedback below is context only and did not trigger a turn by itself; use it to understand the current addressed request, but do not treat it as a new explicit command.", resourceLabel),
	}
	for _, item := range items {
		body := excerpt(item.Body, 1200)
		author := item.Author
		if author == "" {
			author = "unknown"
		}
		switch strings.ToLower(strings.TrimSpace(item.Kind)) {
		case "review":
			out = append(out, fmt.Sprintf("- Earlier %s review #%d by @%s state=%s: %s", resourceLabel, item.ID, author, item.ReviewState, body))
		case "inline":
			loc := strings.TrimSpace(item.Path)
			if loc == "" {
				loc = "(inline)"
			}
			out = append(out, fmt.Sprintf("- Earlier %s inline comment #%d by @%s at %s: %s", resourceLabel, item.ID, author, loc, body))
		default:
			out = append(out, fmt.Sprintf("- Earlier %s comment #%d by @%s: %s", resourceLabel, item.ID, author, body))
		}
	}
	return out
}
