package worker

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

const checkpointVersion = 1

var checkpointSecretRe = regexp.MustCompile(`(?i)\b(token|secret|password|passwd|authorization|api[_-]?key)\b\s*[:=]\s*[^\s,;]+`)

// sanitizeCheckpointText strips transport markers/secrets and bounds a
// checkpoint field to max runes.
func sanitizeCheckpointText(raw string, max int) string {
	s := stripHiddenMarkers(raw)
	s = strings.Join(strings.Fields(s), " ")
	s = checkpointSecretRe.ReplaceAllString(s, "$1=<redacted>")
	if max > 0 {
		r := []rune(s)
		if len(r) > max {
			s = string(r[:max]) + "…"
		}
	}
	return strings.TrimSpace(s)
}

func boundCheckpointList(items []string, maxItems, maxRunes int) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(items), maxItems))
	for _, item := range items {
		if len(out) >= maxItems {
			break
		}
		if s := sanitizeCheckpointText(item, maxRunes); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// updateCheckpoint deterministically merges the current turn/workflow facts
// into ResourceState.Checkpoint. It never calls a model and preserves any
// manually/future-populated structured lists (with size bounds).
func updateCheckpoint(rec *state.ResourceState, title, stage string, replyID int64, replyText, delivery, source, now string) {
	if rec == nil {
		return
	}
	cp := state.ResourceCheckpoint{Version: checkpointVersion}
	if rec.Checkpoint != nil {
		cp = *rec.Checkpoint
		cp.Version = checkpointVersion
	}
	if s := sanitizeCheckpointText(title, 240); s != "" {
		cp.Goal = s
	}
	cp.Stage = sanitizeCheckpointText(stage, 120)
	cp.Branch = sanitizeCheckpointText(rec.Branch, 200)
	cp.PullRequestURL = sanitizeCheckpointText(rec.PullRequestURL, 500)
	if replyID > 0 {
		cp.LastReplyID = replyID
		cp.LastReplyExcerpt = sanitizeCheckpointText(replyText, 800)
	}
	cp.Confirmed = boundCheckpointList(cp.Confirmed, 12, 240)
	cp.OpenQuestions = boundCheckpointList(cp.OpenQuestions, 12, 240)
	cp.KeyFiles = boundCheckpointList(cp.KeyFiles, 20, 240)
	cp.Verification = boundCheckpointList(cp.Verification, 12, 240)
	cp.NextSteps = boundCheckpointList(cp.NextSteps, 12, 240)
	cp.UpdatedAt = now
	cp.UpdatedByDelivery = sanitizeCheckpointText(delivery, 120)
	cp.Source = sanitizeCheckpointText(source, 40)
	rec.Checkpoint = &cp
}

func commentWithDelivery(comments []gitea.Comment, delivery string) (int64, string) {
	needle := fmt.Sprintf("<!-- forgeagent:v1 delivery=%s ", delivery)
	for i := len(comments) - 1; i >= 0; i-- {
		if strings.Contains(comments[i].Body, needle) {
			return comments[i].ID, comments[i].Body
		}
	}
	return 0, ""
}

func resourceDisplayTitle(res *resourceData) string {
	if res == nil {
		return ""
	}
	if res.issue != nil {
		return strings.TrimSpace(res.issue.Title)
	}
	if res.pr != nil {
		return strings.TrimSpace(res.pr.Title)
	}
	return ""
}
