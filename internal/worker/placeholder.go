package worker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
)

func replyPlaceholderMarker(delivery string) string {
	return "<!-- forgeagent:placeholder delivery=" + strings.TrimSpace(delivery) + " -->"
}

func replyPlaceholderBody(workerID, role, delivery string) string {
	return workerAttributionLine(workerID, role) +
		"\n\n⏳ 已收到指令，正在处理中，完成后将原地更新本评论。\n\n" +
		replyPlaceholderMarker(delivery)
}

func processingFailureBody(workerID, role, delivery string) string {
	return workerAttributionLine(workerID, role) +
		"\n\n❌ 处理失败，请稍后重试或查看 ForgeAgent 控制台/DLQ。\n\n" +
		replyPlaceholderMarker(delivery)
}

// cleanupFailedProcessingPlaceholder best-effort updates the generic
// processing placeholder to a failure notice so it does not stay in the
// "processing" state forever. The placeholder marker is kept so a retry reuses
// the same comment instead of posting a duplicate.
func (s *Supervisor) cleanupFailedProcessingPlaceholder(ctx context.Context, gc *gitea.Client, b event.Event, rec *stateResource) {
	_ = ctx
	if rec == nil || rec.ReplyPlaceholderID == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	body := processingFailureBody(s.cfg.WorkerID, s.agentRole(), b.Delivery)
	if _, err := gc.EditComment(cctx, rec.ReplyPlaceholderID, body); err != nil {
		s.logf("worker: processing failure comment update failed key=%s comment=%d: %v", b.Key(), rec.ReplyPlaceholderID, err)
	}
}

func findReplyPlaceholder(comments []gitea.Comment, botUsername, delivery string) int64 {
	marker := replyPlaceholderMarker(delivery)
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if strings.Contains(c.Body, marker) && isBotComment(c, botUsername) {
			return c.ID
		}
	}
	return 0
}

func findCommentByID(comments []gitea.Comment, id int64) bool {
	for _, c := range comments {
		if c.ID == id {
			return true
		}
	}
	return false
}

// ensureProcessingPlaceholder creates (or reuses) the generic processing
// placeholder comment for a model turn. The final reply edits this same comment
// in place; retries/replays reuse the marker/ID instead of posting duplicates.
func (s *Supervisor) ensureProcessingPlaceholder(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource) error {
	if rec == nil {
		return nil
	}
	if rec.ReplyPlaceholderID > 0 {
		if res != nil && findCommentByID(res.comments, rec.ReplyPlaceholderID) {
			return nil
		}
		rec.ReplyPlaceholderID = 0
	}
	if res != nil {
		if id := findReplyPlaceholder(res.comments, project.BotUsername, b.Delivery); id > 0 {
			rec.ReplyPlaceholderID = id
			return nil
		}
	}
	body := replyPlaceholderBody(s.cfg.WorkerID, s.agentRole(), b.Delivery)
	created, err := gc.CreateComment(ctx, b.Number, body)
	if err != nil {
		return fmt.Errorf("post processing placeholder comment: %w", err)
	}
	rec.ReplyPlaceholderID = created.ID
	s.logf("worker: processing placeholder posted key=%s delivery=%s comment=%d", b.Key(), b.Delivery, created.ID)
	return nil
}
