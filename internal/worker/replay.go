package worker

import (
	"strings"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
)

// replayOfForEvent returns the original delivery recorded on a manual replay
// event. Non-replay events never carry replay metadata.
func replayOfForEvent(b event.Event) string {
	if !b.Replay {
		return ""
	}
	return strings.TrimSpace(b.ReplayOf)
}

// commentHasMarkerForDelivery reports whether a bot comment marker belongs to
// the given delivery, either as the comment's own delivery or as the root
// original delivery recorded in a previous in-place replay update.
func commentHasMarkerForDelivery(body, delivery string) bool {
	delivery = strings.TrimSpace(delivery)
	if delivery == "" {
		return false
	}
	if strings.Contains(body, "<!-- forgeagent:v1 delivery="+delivery+" ") {
		return true
	}
	if strings.Contains(body, " replay_of="+delivery+" ") {
		return true
	}
	return false
}

// isReplayTargetComment verifies that c is a ForgeAgent bot reply comment. A
// comment that merely quotes a forgeagent marker is not eligible when a bot
// username is configured: the author must match that bot account.
func isReplayTargetComment(c gitea.Comment, botUsername string) bool {
	if !strings.Contains(c.Body, ReplyMarkerPrefix) {
		return false
	}
	bot := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(botUsername)), "@")
	if bot == "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(c.User.Login), bot)
}

// findReplayTargetComment returns the original bot comment that a manual
// replay should edit in place. It only considers bot-authored comments with a
// ForgeAgent marker; human comments and invalid targets are never returned.
// An explicit ReplyCommentID takes precedence; otherwise the replay_of root
// delivery is matched against comment markers.
func findReplayTargetComment(comments []gitea.Comment, b event.Event, botUsername string) (gitea.Comment, bool) {
	if !b.Replay {
		return gitea.Comment{}, false
	}
	if b.ReplyCommentID > 0 {
		for _, c := range comments {
			if c.ID != b.ReplyCommentID {
				continue
			}
			if isReplayTargetComment(c, botUsername) {
				return c, true
			}
			return gitea.Comment{}, false
		}
		return gitea.Comment{}, false
	}
	root := strings.TrimSpace(b.ReplayOf)
	if root == "" {
		return gitea.Comment{}, false
	}
	// Prefer the newest matching bot comment if multiple exist.
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if commentHasMarkerForDelivery(c.Body, root) && isReplayTargetComment(c, botUsername) {
			return c, true
		}
	}
	return gitea.Comment{}, false
}

// replayTargetInvalid reports whether an explicit target comment exists but is
// not an eligible bot reply (for example a human comment that quotes a marker).
func replayTargetInvalid(comments []gitea.Comment, b event.Event, botUsername string) bool {
	if !b.Replay || b.ReplyCommentID <= 0 {
		return false
	}
	for _, c := range comments {
		if c.ID == b.ReplyCommentID {
			return !isReplayTargetComment(c, botUsername)
		}
	}
	return false
}
