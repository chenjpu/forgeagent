package worker

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

func TestSupervisorCheckpointPersistedAndInjectedAfterRotation(t *testing.T) {
	f := newFixture(t)
	f.sup.cfg.contextMaxTurns = 1
	ctx := context.Background()
	f.g.seedIssue(10, gitea.Issue{Title: "Checkpoint task", Body: "Body", State: "open"})
	f.g.addHumanComment(10, "alice", "@agent first")
	f.o.queueReplies("Design conclusion: use option A.\nOpen question: confirm timeline.")
	if err := f.sup.handle(ctx, issueCommentEvent("cp-1", 10)); err != nil {
		t.Fatalf("handle cp-1: %v", err)
	}
	rec, _ := f.resource("gitea/demo/issue/10")
	if rec.Checkpoint == nil {
		t.Fatal("checkpoint was not persisted")
	}
	cp := rec.Checkpoint
	if cp.Version != checkpointVersion || cp.Goal != "Checkpoint task" ||
		cp.LastReplyID == 0 || !strings.Contains(cp.LastReplyExcerpt, "Design conclusion: use option A.") ||
		strings.Contains(cp.LastReplyExcerpt, "<!-- forgeagent") ||
		cp.UpdatedByDelivery != "cp-1" || cp.Source != "turn" || cp.UpdatedAt == "" {
		t.Fatalf("checkpoint after cp-1 = %+v", cp)
	}

	// Next turn rotates due to context_max_turns and the fresh prompt must
	// include the persisted checkpoint even though session memory is gone.
	f.g.addHumanComment(10, "bob", "@agent second")
	if err := f.sup.handle(ctx, issueCommentEvent("cp-2", 10)); err != nil {
		t.Fatalf("handle cp-2: %v", err)
	}
	if f.o.sessionCount() != 2 {
		t.Fatalf("sessions = %d, want 2 after rotation", f.o.sessionCount())
	}
	prompt := f.o.prompts("ses_2")[0]
	for _, want := range []string{
		"Persisted working checkpoint",
		"- Goal: Checkpoint task",
		"- Last saved reply: comment #",
		"Design conclusion: use option A.",
		"Checkpoint updated:",
		"source=turn",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("rotated fresh prompt missing %q:\n%s", want, prompt)
		}
	}
	rec, _ = f.resource("gitea/demo/issue/10")
	if rec.Checkpoint == nil || rec.Checkpoint.UpdatedByDelivery != "cp-2" {
		t.Fatalf("checkpoint after cp-2 = %+v", rec.Checkpoint)
	}
}

func TestUpdateCheckpointSanitizesBoundsAndPreservesLists(t *testing.T) {
	rec := state.ResourceState{
		Branch: "forgeagent/issue-10", PullRequestURL: "https://git.example/o/r/pulls/5",
		Checkpoint: &state.ResourceCheckpoint{
			Version:          1,
			Confirmed:        []string{"Scope confirmed"},
			OpenQuestions:    []string{"Confirm rollout window"},
			KeyFiles:         []string{"internal/worker/supervisor.go"},
			Verification:     []string{"go test ./internal/worker"},
			NextSteps:        []string{"Implement option A"},
			LastReplyID:      42,
			LastReplyExcerpt: "previous reply",
		},
	}
	longReply := "Use token=supersecret123 and password: hunter2. " + strings.Repeat("x", 2000) +
		"\n<!-- forgeagent:v1 delivery=x msg=y worker_id=z -->"
	updateCheckpoint(&rec, "Title with secret token=abcdef123456", "design:review", 77, longReply, "d-77", "turn", "2026-12-29T10:00:00Z")
	cp := rec.Checkpoint
	if cp == nil || cp.Version != checkpointVersion || cp.LastReplyID != 77 ||
		cp.UpdatedByDelivery != "d-77" || cp.Source != "turn" || cp.UpdatedAt != "2026-12-29T10:00:00Z" {
		t.Fatalf("checkpoint = %+v", cp)
	}
	if strings.Contains(cp.Goal, "abcdef123456") || !strings.Contains(cp.Goal, "token=<redacted>") {
		t.Fatalf("goal secret not redacted: %q", cp.Goal)
	}
	if strings.Contains(cp.LastReplyExcerpt, "supersecret123") || strings.Contains(cp.LastReplyExcerpt, "hunter2") ||
		!strings.Contains(cp.LastReplyExcerpt, "token=<redacted>") ||
		!strings.Contains(cp.LastReplyExcerpt, "password=<redacted>") ||
		strings.Contains(cp.LastReplyExcerpt, "<!-- forgeagent") {
		t.Fatalf("reply excerpt not sanitized: %q", cp.LastReplyExcerpt)
	}
	if utf8.RuneCountInString(cp.LastReplyExcerpt) > 801 || utf8.RuneCountInString(cp.Goal) > 241 {
		t.Fatalf("checkpoint bounds exceeded goal=%d reply=%d", utf8.RuneCountInString(cp.Goal), utf8.RuneCountInString(cp.LastReplyExcerpt))
	}
	if cp.Stage != "design:review" || cp.Branch != "forgeagent/issue-10" ||
		cp.PullRequestURL != "https://git.example/o/r/pulls/5" {
		t.Fatalf("checkpoint metadata = %+v", cp)
	}
	if len(cp.Confirmed) != 1 || cp.Confirmed[0] != "Scope confirmed" ||
		len(cp.OpenQuestions) != 1 || len(cp.KeyFiles) != 1 || len(cp.Verification) != 1 || len(cp.NextSteps) != 1 {
		t.Fatalf("structured lists lost: %+v", cp)
	}

	// A workflow-only update without a new reply preserves the last reply.
	updateCheckpoint(&rec, "Title", "design:approved", 0, "", "d-78", "workflow", "2026-12-29T10:01:00Z")
	cp = rec.Checkpoint
	if cp.LastReplyID != 77 || cp.LastReplyExcerpt == "" || cp.Stage != "design:approved" ||
		cp.Source != "workflow" || cp.UpdatedByDelivery != "d-78" {
		t.Fatalf("workflow checkpoint update = %+v", cp)
	}
}
