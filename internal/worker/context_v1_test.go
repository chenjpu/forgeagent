package worker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/state"
)

func TestSupervisorPromptIncludesAuthoritativeSnapshotOnReuse(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.g.seedIssue(7, gitea.Issue{
		Title: "Snapshot task", Body: "Inspect the repository.", State: "open",
		Labels:    []gitea.Label{{ID: 1, Name: "risk/M"}, {ID: 2, Name: "status/todo"}},
		Assignees: []gitea.User{{Login: "alice"}},
	})
	f.g.addHumanComment(7, "alice", "@agent first question")
	if err := f.sup.handle(ctx, issueCommentEvent("snap-1", 7)); err != nil {
		t.Fatalf("handle snap-1: %v", err)
	}
	first := f.o.prompts("ses_1")
	if len(first) != 1 {
		t.Fatalf("first prompts = %d", len(first))
	}
	for _, want := range []string{
		"Authoritative state snapshot",
		"Resource: issue #7 state=open title=Snapshot task",
		"Labels: risk/M, status/todo; Assignees: alice",
		"Last bot reply: (none)",
	} {
		if !strings.Contains(first[0], want) {
			t.Fatalf("fresh prompt missing %q:\n%s", want, first[0])
		}
	}
	rec, _ := f.resource("gitea/demo/issue/7")
	if rec.ContextStartedAt == "" || rec.ContextTurns != 1 {
		t.Fatalf("context state after first turn = %+v", rec)
	}

	// Gitea state changes and a new human comment: the reused session prompt
	// must still carry the fresh authoritative snapshot and previous reply.
	f.g.setLabels(7, "status/design-approved")
	f.g.addHumanComment(7, "bob", "@agent second question")
	if err := f.sup.handle(ctx, issueCommentEvent("snap-2", 7)); err != nil {
		t.Fatalf("handle snap-2: %v", err)
	}
	reused := f.o.prompts("ses_1")
	if len(reused) != 2 {
		t.Fatalf("reused prompts = %d, want 2", len(reused))
	}
	prompt := reused[1]
	for _, want := range []string{
		"You already have the earlier conversation",
		"Authoritative state snapshot",
		"Labels: status/design-approved; Assignees: alice",
		"Last bot reply: comment #",
		"Session context: turns=1 started_at=",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("reused prompt missing %q:\n%s", want, prompt)
		}
	}
	rec, _ = f.resource("gitea/demo/issue/7")
	if rec.SessionID != "ses_1" || rec.ContextTurns != 2 || f.o.sessionCount() != 1 {
		t.Fatalf("reused session/context state = %+v sessions=%d", rec, f.o.sessionCount())
	}
}

func TestSupervisorContextRotationMaxTurns(t *testing.T) {
	f := newFixture(t)
	logs := &logBuffer{}
	f.sup.logf = logs.logf
	f.sup.cfg.contextMaxTurns = 1
	ctx := context.Background()
	f.g.seedIssue(8, gitea.Issue{Title: "Rotate turns", Body: "Body", State: "open"})
	f.g.addHumanComment(8, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("ctx-1", 8)); err != nil {
		t.Fatalf("handle ctx-1: %v", err)
	}
	rec, _ := f.resource("gitea/demo/issue/8")
	if rec.SessionID != "ses_1" || rec.ContextTurns != 1 || rec.ContextStartedAt == "" {
		t.Fatalf("after ctx-1 = %+v", rec)
	}
	f.g.addHumanComment(8, "bob", "@agent second")
	if err := f.sup.handle(ctx, issueCommentEvent("ctx-2", 8)); err != nil {
		t.Fatalf("handle ctx-2: %v", err)
	}
	if f.o.sessionCount() != 2 {
		t.Fatalf("sessions = %d, want 2 after context_max_turns rotation", f.o.sessionCount())
	}
	prompt := f.o.prompts("ses_2")[0]
	if !strings.Contains(prompt, "Current description:") || !strings.Contains(prompt, "Authoritative state snapshot") {
		t.Fatalf("rotated session prompt is not fresh with snapshot:\n%s", prompt)
	}
	rec, _ = f.resource("gitea/demo/issue/8")
	if rec.SessionID != "ses_2" || rec.ContextTurns != 1 || rec.LastRotationReason != "context_max_turns" ||
		rec.ContextRotatedAt == "" {
		t.Fatalf("after rotation state = %+v", rec)
	}
	if !strings.Contains(logs.String(), "context rotation key=gitea/demo/issue/8 session=ses_1 reason=context_max_turns") {
		t.Fatalf("missing rotation log: %s", logs.String())
	}
}

func TestSupervisorContextRotationMaxAge(t *testing.T) {
	f := newFixture(t)
	f.sup.cfg.contextMaxAge = time.Hour
	ctx := context.Background()
	f.g.seedIssue(9, gitea.Issue{Title: "Rotate age", Body: "Body", State: "open"})
	f.g.addHumanComment(9, "alice", "@agent first")
	if err := f.sup.handle(ctx, issueCommentEvent("age-1", 9)); err != nil {
		t.Fatalf("handle age-1: %v", err)
	}
	rec, _ := f.resource("gitea/demo/issue/9")
	rec.ContextStartedAt = time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	if err := f.store.PutResource("gitea/demo/issue/9", rec); err != nil {
		t.Fatal(err)
	}
	f.g.addHumanComment(9, "bob", "@agent second")
	if err := f.sup.handle(ctx, issueCommentEvent("age-2", 9)); err != nil {
		t.Fatalf("handle age-2: %v", err)
	}
	if f.o.sessionCount() != 2 {
		t.Fatalf("sessions = %d, want 2 after context_max_age rotation", f.o.sessionCount())
	}
	rec, _ = f.resource("gitea/demo/issue/9")
	if rec.LastRotationReason != "context_max_age" || rec.ContextTurns != 1 || rec.SessionID != "ses_2" {
		t.Fatalf("after age rotation = %+v", rec)
	}
}

func TestContextRotationReasonWorkflowStageTransition(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC()
	rec := state.ResourceState{
		ContextStartedAt: now.Add(-time.Minute).Format(time.RFC3339),
		ContextTurns:     2,
		ContextStage:     "design:review",
	}
	f.sup.cfg.contextMaxTurns = 20
	f.sup.cfg.contextMaxAge = 72 * time.Hour
	if got := f.sup.contextRotationReason(rec, "design:review", now); got != "" {
		t.Fatalf("same stage rotation reason = %q, want empty", got)
	}
	if got := f.sup.contextRotationReason(rec, "design:approved", now); got != "workflow_stage_changed" {
		t.Fatalf("stage change rotation reason = %q, want workflow_stage_changed", got)
	}
	if got := f.sup.contextRotationReason(rec, "", now); got != "" {
		t.Fatalf("non-workflow stage rotation reason = %q, want empty", got)
	}
}
