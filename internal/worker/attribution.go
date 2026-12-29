package worker

import (
	"fmt"
	"strings"
)

// Attribution helpers annotate Gitea artifacts with the virtual employee
// (Agent ID / worker_id) that actually performed the operation. A project still
// uses one shared Gitea bot account, so these labels are the human-visible way
// to tell multiple Agents apart while the hidden marker keeps machine
// attribution and idempotency.

func sanitizeAttributionValue(raw string) string {
	s := strings.NewReplacer(
		"\r", " ",
		"\n", " ",
		"\t", " ",
		"`", "'",
		"<", "&lt;",
		">", "&gt;",
	).Replace(strings.TrimSpace(raw))
	return s
}

func attributionWorkerID(workerID string) string {
	id := sanitizeAttributionValue(workerID)
	if id == "" {
		return "unknown"
	}
	return id
}

func attributionRole(role string) string {
	return sanitizeAttributionValue(role)
}

func (s *Supervisor) agentRole() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.workerSettings.Role)
}

// workerAttributionLine renders the visible label shown at the top of a Gitea
// reply comment, e.g. "> 🤖 虚拟员工：`0001`（committer）".
func workerAttributionLine(workerID, role string) string {
	line := fmt.Sprintf("> 🤖 虚拟员工：`%s`", attributionWorkerID(workerID))
	if r := attributionRole(role); r != "" {
		line += fmt.Sprintf("（%s）", r)
	}
	return line
}

// buildReplyBody combines the virtual employee label, the assistant reply and
// the hidden marker. The marker keeps delivery/msg first for backward
// compatible duplicate detection and appends worker_id for audit correlation.
func buildReplyBody(reply, workerID, role, delivery, msgID string) string {
	return buildReplyBodyWithReplay(reply, workerID, role, delivery, msgID, "")
}

// buildReplyBodyWithReplay additionally records replay_of=<root> in the hidden
// marker so repeated manual replays can still find the edited bot comment even
// after its delivery token has been updated.
func buildReplyBodyWithReplay(reply, workerID, role, delivery, msgID, replayOf string) string {
	var marker string
	if replayOf = strings.TrimSpace(replayOf); replayOf != "" {
		marker = fmt.Sprintf(replyReplayMarkerFmt, delivery, msgID, markerSafeWorkerID(workerID), replayOf)
	} else {
		marker = fmt.Sprintf(replyMarkerFmt, delivery, msgID, markerSafeWorkerID(workerID))
	}
	return workerAttributionLine(workerID, role) + "\n\n" + reply + marker
}

// markerSafeWorkerID keeps the hidden HTML comment well-formed even if an
// explicit worker id contains characters that could close the comment.
func markerSafeWorkerID(workerID string) string {
	id := attributionWorkerID(workerID)
	return strings.ReplaceAll(id, "--", "- -")
}
