package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/eventstream"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
	"github.com/chenjpu/forgeagent/internal/state"
)

const mergePendingMarkerFmt = "<!-- forgeagent:merge-pending pr=%d -->"

func parseAutoMergeDelay(cfg *settings.PRWorkflowConfig) (time.Duration, error) {
	raw := strings.TrimSpace(cfg.AutoMergeDelay)
	if raw == "" {
		raw = settings.DefaultPRAutoMergeDelay
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 || d > 24*time.Hour {
		return 0, fmt.Errorf("invalid workflow.pr.auto_merge_delay %q", raw)
	}
	return d, nil
}

func mergePendingMarker(number int) string {
	return fmt.Sprintf(mergePendingMarkerFmt, number)
}

func findMergePendingComment(comments []gitea.Comment, botUsername string, number int) (int64, string) {
	marker := mergePendingMarker(number)
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if strings.Contains(c.Body, marker) && isBotComment(c, botUsername) {
			return c.ID, c.Body
		}
	}
	return 0, ""
}

func mergeDelayLabel(d time.Duration) string {
	if d >= time.Hour {
		hours := int(d / time.Hour)
		rest := d % time.Hour
		if rest == 0 {
			return fmt.Sprintf("%d 小时", hours)
		}
		return fmt.Sprintf("%d 小时 %d 分钟", hours, int(rest/time.Minute))
	}
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	if d >= time.Minute {
		return fmt.Sprintf("%d 分 %d 秒", int(d/time.Minute), int((d%time.Minute)/time.Second))
	}
	if d >= time.Second {
		return fmt.Sprintf("%d 秒", int(d/time.Second))
	}
	if ms := d.Milliseconds(); ms > 0 {
		return fmt.Sprintf("%d 毫秒", ms)
	}
	return "不足 1 毫秒"
}

func mergePendingScheduleText(deadline time.Time, delay time.Duration, head, reviewLabel string) string {
	shortHead := head
	if len(shortHead) > 8 {
		shortHead = shortHead[:8]
	}
	reviewLabel = strings.TrimSpace(reviewLabel)
	if reviewLabel == "" {
		reviewLabel = settings.DefaultPRReviewLabel
	}
	return fmt.Sprintf(
		"⏳ 自动合并已排期\n\n当前 head `%s` 已满足自动合并条件，将于 **%s** 自动合并（等待 %s）。\n\n"+
			"如需暂缓合并，请在截止前评论任意内容，或添加 `%s` 标签。\n"+
			"出现新提交、CI 失败、冲突、Request changes 或 PR 关闭时也会自动取消本次合并。",
		shortHead, deadline.UTC().Format("2006-01-02 15:04:05 UTC"), mergeDelayLabel(delay), reviewLabel,
	)
}

func mergePendingCanceledText(head, reason string) string {
	shortHead := head
	if len(shortHead) > 8 {
		shortHead = shortHead[:8]
	}
	return fmt.Sprintf("⏹ 已取消自动合并（head `%s`）\n原因：%s。", shortHead, strings.TrimSpace(reason))
}

func mergePendingMergedText(head, method string) string {
	shortHead := head
	if len(shortHead) > 8 {
		shortHead = shortHead[:8]
	}
	if strings.TrimSpace(method) == "" {
		method = settings.DefaultPRMergeMethod
	}
	return fmt.Sprintf("✅ 已自动合并（head `%s`，%s）", shortHead, method)
}

func mergePendingBody(body, marker, workerID, role string) string {
	return workerAttributionLine(workerID, role) + "\n\n" + body + "\n\n" + marker
}

// upsertMergePendingNotice edits the single persistent pending-merge notice
// comment in place, falling back to creating a new comment when missing.
func (s *Supervisor) upsertMergePendingNotice(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, commentID int64, text string) (int64, error) {
	marker := mergePendingMarker(b.Number)
	body := mergePendingBody(text, marker, s.cfg.WorkerID, s.agentRole())
	id, existingBody := int64(0), ""
	if res != nil {
		id, existingBody = findMergePendingComment(res.comments, project.BotUsername, b.Number)
	}
	if id == 0 && commentID > 0 {
		id = commentID
	}
	if id > 0 {
		if existingBody == body {
			return id, nil
		}
		if _, err := gc.EditComment(ctx, id, body); err == nil {
			return id, nil
		} else if !gitea.IsNotFound(err) {
			return 0, fmt.Errorf("edit merge-pending comment: %w", err)
		}
	}
	created, err := gc.CreateComment(ctx, b.Number, body)
	if err != nil {
		return 0, fmt.Errorf("create merge-pending comment: %w", err)
	}
	s.logf("worker: merge-pending comment posted key=%s comment=%d", b.Key(), created.ID)
	return created.ID, nil
}

func (s *Supervisor) cancelMergePending(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource, reason string) {
	if rec == nil || rec.MergePending == nil {
		return
	}
	pending := rec.MergePending
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "自动合并条件不再满足"
	}
	// Clear and persist the authoritative KV state first. The scheduled NATS
	// message is only a wake-up hint: if deletion fails or races with delivery,
	// the due handler must already observe either no pending or a new PendingID.
	rec.MergePending = nil
	rec.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	persisted := true
	if err := s.store.PutResource(b.Key(), *rec); err != nil {
		persisted = false
		s.logf("worker: persist canceled merge-pending state failed key=%s: %v", b.Key(), err)
	}
	if _, err := s.upsertMergePendingNotice(ctx, gc, project, b, res, pending.NoticeCommentID,
		mergePendingCanceledText(pending.HeadSHA, reason)); err != nil {
		s.logf("worker: cancel merge-pending notice failed key=%s: %v", b.Key(), err)
	}
	s.logf("worker: auto-merge pending canceled key=%s head=%s reason=%s", b.Key(), pending.HeadSHA, reason)
	if persisted {
		s.deleteMergeSchedule(ctx, pending)
	}
}

func (s *Supervisor) completeMergePending(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource, head, method string) {
	if rec != nil && rec.MergePending != nil {
		pending := rec.MergePending
		if _, err := s.upsertMergePendingNotice(ctx, gc, project, b, res, pending.NoticeCommentID,
			mergePendingMergedText(head, method)); err != nil {
			s.logf("worker: update merged pending notice failed key=%s: %v", b.Key(), err)
		}
		rec.MergePending = nil
		return
	}
	// A human-review merge may follow a canceled pending notice on the same PR;
	// update the single notice to the merged state when present.
	if res != nil {
		if id, body := findMergePendingComment(res.comments, project.BotUsername, b.Number); id > 0 {
			newBody := mergePendingBody(mergePendingMergedText(head, method), mergePendingMarker(b.Number), s.cfg.WorkerID, s.agentRole())
			if body != newBody {
				if _, err := gc.EditComment(ctx, id, newBody); err != nil && !gitea.IsNotFound(err) {
					s.logf("worker: update merged notice failed key=%s comment=%d: %v", b.Key(), id, err)
				}
			}
		}
	}
}

func parseMergePendingDeadline(p *state.MergePendingState) time.Time {
	if p == nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, strings.TrimSpace(p.DeadlineAt))
	return t.UTC()
}

func mergePendingID(projectID string, number int, headSHA string, deadline time.Time) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s:%s", projectID, number, headSHA, deadline.UTC().Format(time.RFC3339Nano))))
	return hex.EncodeToString(sum[:10])
}

func isMergeDueEvent(b event.Event) bool {
	return b.Domain == event.DomainPR && b.Kind == "merge" && b.Action == "due"
}

func mergeDueDelivery(pendingID string) string {
	return "merge-due-" + pendingID
}

func mergeDuePendingID(b event.Event) string {
	if !isMergeDueEvent(b) {
		return ""
	}
	id, ok := strings.CutPrefix(strings.TrimSpace(b.Delivery), "merge-due-")
	if !ok {
		return ""
	}
	return id
}

// mergePendingIntervention detects human activity newer than the armed
// snapshot that must cancel the countdown before merging.
func mergePendingIntervention(pending *state.MergePendingState, project *ProjectConfig, comments []gitea.Comment, reviews []gitea.Review, inline []gitea.ReviewComment) string {
	if pending == nil {
		return ""
	}
	for _, c := range comments {
		if c.ID > pending.ArmedCommentID && !isBotComment(c, project.BotUsername) {
			return "检测到新的参与人评论"
		}
	}
	for _, rv := range reviews {
		if rv.ID > pending.ArmedReviewID && !isBotReview(rv, project.BotUsername) {
			return "检测到新的评审反馈"
		}
	}
	for _, rc := range inline {
		if rc.ID > pending.ArmedReviewCommentID && !isBotUser(rc.User, project.BotUsername) {
			return "检测到新的行内评审评论"
		}
	}
	return ""
}

// publishMergeDue sends the NATS scheduled wake-up or calls the test hook.
func (s *Supervisor) publishMergeDue(ctx context.Context, due eventstream.MergeDue, deadline time.Time) (eventstream.ScheduleRef, error) {
	if s.mergeScheduleHook != nil {
		return s.mergeScheduleHook(ctx, due, deadline)
	}
	s.subMu.Lock()
	jss := s.schedJS
	s.subMu.Unlock()
	if jss == nil {
		return eventstream.ScheduleRef{}, errors.New("jetstream schedule publisher is not initialized")
	}
	return eventstream.PublishMergeDue(ctx, jss, s.cfg.KVPrefix, due, deadline)
}

// deleteMergeSchedule best-effort deletes the still-pending NATS scheduled
// source message. Failures are logged only: stale due messages remain safe
// because PendingID/guard rechecks reject them on delivery.
func (s *Supervisor) deleteMergeSchedule(ctx context.Context, pending *state.MergePendingState) {
	if pending == nil || pending.ScheduleSeq == 0 {
		return
	}
	ref := eventstream.ScheduleRef{Stream: pending.ScheduleStream, Sequence: pending.ScheduleSeq}
	if ref.Empty() {
		return
	}
	if s.mergeDeleteScheduleHook != nil {
		if err := s.mergeDeleteScheduleHook(ctx, ref); err != nil {
			s.logf("worker: delete scheduled merge due failed pending=%s seq=%d: %v; stale due will no-op",
				pending.PendingID, pending.ScheduleSeq, err)
		}
		return
	}
	s.subMu.Lock()
	jss := s.schedJS
	s.subMu.Unlock()
	if jss == nil {
		s.logf("worker: delete scheduled merge due skipped pending=%s seq=%d: publisher not initialized",
			pending.PendingID, pending.ScheduleSeq)
		return
	}
	delCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := eventstream.DeleteScheduledMessage(delCtx, jss, ref); err != nil {
		s.logf("worker: delete scheduled merge due failed pending=%s seq=%d: %v; stale due will no-op",
			pending.PendingID, pending.ScheduleSeq, err)
		return
	}
	s.logf("worker: deleted scheduled merge due pending=%s stream=%s seq=%d",
		pending.PendingID, ref.Stream, ref.Sequence)
}

// armMergePending persists a new countdown and publishes the NATS schedule.
// It returns the armed pending state; the caller persists rec via the normal
// workflow handled path.
func (s *Supervisor) armMergePending(ctx context.Context, gc *gitea.Client, project *ProjectConfig, b event.Event, res *resourceData, rec *stateResource, cfg *settings.PRWorkflowConfig, head string, delay time.Duration, reviews []gitea.Review, inline []gitea.ReviewComment) (*state.MergePendingState, error) {
	now := s.now().UTC()
	deadline := now.Add(delay).UTC()
	pendingID := mergePendingID(project.ID, b.Number, head, deadline)
	pending := &state.MergePendingState{
		PendingID:            pendingID,
		HeadSHA:              head,
		ArmedAt:              now.Format(time.RFC3339Nano),
		DeadlineAt:           deadline.Format(time.RFC3339Nano),
		ArmedByDelivery:      b.Delivery,
		ArmedReason:          "auto_merge",
		ArmedCommentID:       maxCommentID(res.comments),
		ArmedReviewID:        reviewRevisionBaseline(reviews),
		ArmedReviewCommentID: inlineBaseline(inline),
	}
	existingID := int64(0)
	if rec != nil && rec.MergePending != nil {
		existingID = rec.MergePending.NoticeCommentID
	}
	text := mergePendingScheduleText(deadline, delay, head, cfg.ReviewLabel)
	noticeID, err := s.upsertMergePendingNotice(ctx, gc, project, b, res, existingID, text)
	if err != nil {
		return nil, err
	}
	pending.NoticeCommentID = noticeID
	if rec != nil {
		rec.MergePending = pending
	}
	due := eventstream.MergeDue{
		Schema: mergeDueSchemaForEvent(), Project: project.ID, PrNumber: b.Number,
		HeadSHA: head, PendingID: pendingID, Deadline: pending.DeadlineAt,
	}
	ref, err := s.publishMergeDue(ctx, due, deadline)
	if err != nil {
		if rec != nil {
			rec.MergePending = nil
			// Persist the cleared pending state immediately: the workflow
			// handler returns an error and retries from persisted state.
			s.persistWorkflowResource(b.Key(), *rec)
		}
		if _, nerr := s.upsertMergePendingNotice(ctx, gc, project, b, res, noticeID,
			mergePendingCanceledText(head, "创建定时调度失败，稍后重试")); nerr != nil {
			s.logf("worker: mark merge-pending schedule failure failed key=%s: %v", b.Key(), nerr)
		}
		return nil, fmt.Errorf("schedule merge due: %w", err)
	}
	pending.ScheduleStream = ref.Stream
	pending.ScheduleSeq = ref.Sequence
	s.logf("worker: auto-merge pending armed key=%s pending=%s head=%s deadline=%s comment=%d schedule_stream=%s schedule_seq=%d",
		b.Key(), pendingID, head, pending.DeadlineAt, noticeID, pending.ScheduleStream, pending.ScheduleSeq)
	return pending, nil
}

func mergeDueSchemaForEvent() string { return eventstream.MergeDueSchema }

func reviewRevisionBaseline(reviews []gitea.Review) int64 {
	var max int64
	for _, rv := range reviews {
		if rv.ID > max {
			max = rv.ID
		}
	}
	return max
}

func inlineBaseline(inline []gitea.ReviewComment) int64 {
	var max int64
	for _, rc := range inline {
		if rc.ID > max {
			max = rc.ID
		}
	}
	return max
}

func (s *Supervisor) pullScheduleLoop(ctx context.Context, cons natsjs.Consumer, consumer, projectID string) {
	defer s.subWg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		// New jetstream API rejects FetchContext together with FetchMaxWait;
		// bound the fetch with a per-iteration context deadline instead.
		fetchCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		batch, err := cons.Fetch(16, natsjs.FetchContext(fetchCtx))
		if err != nil {
			cancel()
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return
			}
			if errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			s.logf("worker: schedule fetch project=%s consumer=%s failed: %v", projectID, consumer, err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		for msg := range batch.Messages() {
			if ctx.Err() != nil {
				cancel()
				return
			}
			s.onScheduleMessage(msg)
		}
		batchErr := batch.Error()
		cancel()
		if batchErr != nil && ctx.Err() == nil &&
			!errors.Is(batchErr, context.DeadlineExceeded) && !errors.Is(batchErr, nats.ErrTimeout) {
			s.logf("worker: schedule batch project=%s consumer=%s failed: %v", projectID, consumer, batchErr)
		}
	}
}

func (s *Supervisor) onScheduleMessage(msg natsjs.Msg) {
	due, err := eventstream.ParseMergeDue(msg.Data())
	if err != nil {
		s.logf("worker: rejecting invalid merge due subject=%s: %v; terminating", msg.Subject(), err)
		_ = msg.Term()
		return
	}
	project, _ := s.project(due.Project)
	if project == nil {
		s.logf("worker: rejecting merge due for unconfigured project=%s pending=%s; terminating", due.Project, due.PendingID)
		_ = msg.Term()
		return
	}
	if deadline, err := time.Parse(time.RFC3339, strings.TrimSpace(due.Deadline)); err == nil {
		if remaining := deadline.Sub(s.now()); remaining > 0 {
			// NATS scheduler fired according to server clock but the worker
			// clock says the deadline is still in the future (clock skew).
			// Wait out the remaining time and redeliver instead of merging early.
			s.logf("worker: merge due arrived early key=%s pending=%s remaining=%s; delaying redelivery", due.Project, due.PendingID, remaining)
			if err := msg.NakWithDelay(remaining); err != nil {
				s.logf("worker: nak early merge due failed pending=%s: %v", due.PendingID, err)
			}
			return
		}
	}
	b := event.Event{
		Schema: event.SchemaV1, Delivery: mergeDueDelivery(due.PendingID), Provider: event.ProviderGitea,
		Project: due.Project, Repo: project.Repo, Domain: event.DomainPR, Number: due.PrNumber,
		Kind: "merge", Action: "due", Actor: "forgeagent-scheduler",
		TS: s.now().UTC().Format(time.RFC3339),
	}
	if err := b.Validate(); err != nil {
		s.logf("worker: invalid merge due event pending=%s: %v; terminating", due.PendingID, err)
		_ = msg.Term()
		return
	}
	if !s.beginInflightDelivery(b) {
		s.logf("worker: duplicate in-flight merge due pending=%s ignored; extending ack wait", due.PendingID)
		_ = msg.InProgress()
		return
	}
	s.logf("worker: merge due received key=%s delivery=%s head=%s", b.Key(), b.Delivery, due.HeadSHA)
	s.sched.SubmitWithResult(b, func(_ event.Event, resultErr error) {
		s.endInflightDelivery(b)
		s.completeScheduleMessage(msg, b, resultErr)
	})
}

func (s *Supervisor) completeScheduleMessage(msg natsjs.Msg, b event.Event, resultErr error) {
	if s.runCtx != nil && s.runCtx.Err() != nil {
		s.logf("worker: shutdown; leaving merge due delivery=%s unacknowledged for redelivery", b.Delivery)
		return
	}
	if resultErr == nil {
		if err := msg.Ack(); err != nil {
			s.logf("worker: ack merge due failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
		}
		return
	}
	var delivered uint64
	if md, err := msg.Metadata(); err == nil && md != nil {
		delivered = md.NumDelivered
	}
	maxDeliver := uint64(s.cfg.EventStreamConfig().MaxDeliver)
	if delivered >= maxDeliver && delivered > 0 {
		s.logf("worker: merge due delivery=%s failed permanently after %d attempts: %v; terminating", b.Delivery, delivered, resultErr)
		_ = msg.Term()
		return
	}
	delay := s.cfg.RetryBackoff()
	if delay <= 0 {
		delay = time.Second
	}
	if err := msg.NakWithDelay(delay); err != nil {
		s.logf("worker: nak merge due failed key=%s delivery=%s: %v", b.Key(), b.Delivery, err)
	}
}
