package worker

import (
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
)

func testProject() *ProjectConfig {
	p := &ProjectConfig{
		ID:          "demo",
		Name:        "Demo",
		Repo:        "o/r",
		BotUsername: "agent-bot",
		Triggers: Triggers{
			MentionNames:    []string{"@agent"},
			SlashCommands:   []string{"/agent"},
			Labels:          []string{"ai-assist"},
			LabelPrompts:    map[string]string{"ai-assist": "Assist with this issue."},
			OnAssign:        true,
			OnReviewRequest: true,
		},
	}
	normalizeTriggers(&p.Triggers)
	return p
}

func humanComment(id int64, body string) gitea.Comment {
	return gitea.Comment{ID: id, Body: body, User: gitea.User{Login: "alice"}}
}

func botComment(id int64, body string) gitea.Comment {
	return gitea.Comment{ID: id, Body: body, User: gitea.User{Login: "agent-bot"}}
}

func eventEvent(domain, kind, action string) event.Event {
	return event.Event{
		Schema: event.SchemaV1, Delivery: "d-1", Provider: event.ProviderGitea,
		Project: "demo", Repo: "o/r", Domain: domain, Number: 7,
		Kind: kind, Action: action, Actor: "alice",
	}
}

func TestBotUsernameAutomaticallyTriggersGiteaMention(t *testing.T) {
	// No explicit mention_names configured: @<bot_username> must work directly.
	p := &ProjectConfig{
		ID: "demo", GiteaURL: "https://git.example", Repo: "o/r",
		BotUsername: "@Agent-Bot", Token: "t",
	}
	normalizeTriggers(&p.Triggers)
	issue := &gitea.Issue{Number: 7, Title: "title"}
	b := eventEvent(event.DomainIssue, "comment", "created")
	d := evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(1, "hey @AGENT-BOT please check")}, 0, false)
	if !d.Triggered || len(d.MatchedCommands) != 1 || d.MatchedCommands[0] != "@agent-bot" {
		t.Fatalf("auto bot mention decision = %+v", d)
	}
	if len(d.Reasons) == 0 || d.Reasons[0] != "comment (@agent-bot)" {
		t.Fatalf("reasons = %v", d.Reasons)
	}
	// Boundary safety: @agent-bots must not wake @agent-bot.
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(1, "@agent-bots hi")}, 0, false)
	if d.Triggered {
		t.Fatalf("@agent-bots unexpectedly triggered: %+v", d)
	}
	// Explicitly listing @<bot_username> must not duplicate the match.
	p.Triggers.MentionNames = []string{"@agent-bot"}
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(1, "@agent-bot hi")}, 0, false)
	if !d.Triggered || len(d.MatchedCommands) != 1 {
		t.Fatalf("duplicate bot mention decision = %+v", d)
	}
}

func TestContainsMentionBoundaries(t *testing.T) {
	yes := []string{"@agent hi", "hi @agent", "hello @agent.", "(@agent)", "line\n@agent: do it", "@AGENT please"}
	no := []string{"@agents hi", "x@agent", "user@agent.com", "@agent-bot hi", "forgeagent", "", "@agent_x"}
	for _, s := range yes {
		if !containsMention(s, "@agent") {
			t.Errorf("containsMention(%q) = false, want true", s)
		}
	}
	for _, s := range no {
		if containsMention(s, "@agent") {
			t.Errorf("containsMention(%q) = true, want false", s)
		}
	}
}

func TestContainsSlashCommandBoundaries(t *testing.T) {
	yes := []string{"/agent", "/agent do this", "please /agent do", "first line\n/agent now", "\t/agent?"}
	no := []string{"/agents", "x/agent", "path/agent do", "/agent-bot", "", "/AGENTx"}
	for _, s := range yes {
		if !containsSlashCommand(s, "/agent") {
			t.Errorf("containsSlashCommand(%q) = false, want true", s)
		}
	}
	for _, s := range no {
		if containsSlashCommand(s, "/agent") {
			t.Errorf("containsSlashCommand(%q) = true, want false", s)
		}
	}
}

func TestEvaluateCommentTriggers(t *testing.T) {
	p := testProject()
	issue := &gitea.Issue{Number: 7, Title: "title"}
	b := eventEvent(event.DomainIssue, "comment", "created")

	// No mention, no command: no trigger.
	d := evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(1, "@agents hi")}, 0, false)
	if d.Triggered {
		t.Fatalf("unexpected trigger: %+v", d)
	}

	// Mention in a new human comment.
	comments := []gitea.Comment{humanComment(1, "hello"), humanComment(2, "@agent please explain")}
	d = evaluateTriggers(p, b, issue, nil, comments, 1, false)
	if !d.Triggered || len(d.NewComments) != 1 || d.NewComments[0].ID != 2 || d.MaxCommentID != 2 {
		t.Fatalf("mention decision = %+v", d)
	}
	if len(d.Reasons) == 0 || !strings.Contains(d.Reasons[0], "comment") {
		t.Fatalf("reasons = %v", d.Reasons)
	}

	// Slash command in a new human comment.
	comments = append(comments, humanComment(3, "/agent summarize this"))
	d = evaluateTriggers(p, b, issue, nil, comments, 2, false)
	if !d.Triggered {
		t.Fatalf("slash command not triggered: %+v", d)
	}

	// Bot-authored comments (by username or hidden marker) never trigger.
	botByMarker := gitea.Comment{ID: 4, Body: "loop @agent\n\n<!-- forgeagent:v1 delivery=x msg=y -->", User: gitea.User{Login: "someone"}}
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{botComment(3, "@agent loop"), botByMarker}, 2, false)
	if d.Triggered || len(d.NewComments) != 0 {
		t.Fatalf("bot comment triggered: %+v", d)
	}

	// Comments at or before the cursor are ignored.
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(1, "@agent old")}, 1, false)
	if d.Triggered {
		t.Fatalf("old comment triggered: %+v", d)
	}
}

func TestEvaluateReplyWithoutMention(t *testing.T) {
	p := testProject()
	p.Triggers.ReplyWithoutMention = true
	issue := &gitea.Issue{Number: 7}
	b := eventEvent(event.DomainIssue, "comment", "created")
	comments := []gitea.Comment{botComment(1, "earlier reply"), humanComment(2, "follow up question")}

	d := evaluateTriggers(p, b, issue, nil, comments, 1, false)
	if !d.Triggered {
		t.Fatalf("thread reply should trigger: %+v", d)
	}
	if len(d.Reasons) != 1 || d.Reasons[0] != "thread_reply" {
		t.Fatalf("reasons = %v", d.Reasons)
	}

	// Without bot participation (no bot comment, no session) it must not.
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(2, "follow up question")}, 1, false)
	if d.Triggered {
		t.Fatalf("thread reply without bot participation triggered: %+v", d)
	}
	// A session also counts as bot participation.
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(2, "follow up question")}, 1, true)
	if !d.Triggered {
		t.Fatalf("thread reply with session should trigger: %+v", d)
	}
	// Disabled by default.
	p.Triggers.ReplyWithoutMention = false
	d = evaluateTriggers(p, b, issue, nil, comments, 1, true)
	if d.Triggered {
		t.Fatalf("thread reply triggered while disabled: %+v", d)
	}
}

func TestEvaluateLabelTrigger(t *testing.T) {
	p := testProject()
	issue := &gitea.Issue{Number: 7, Labels: []gitea.Label{{ID: 1, Name: "AI-Assist"}}}
	b := eventEvent(event.DomainIssue, "label", "label_updated")

	d := evaluateTriggers(p, b, issue, nil, nil, 0, false)
	if !d.Triggered || len(d.MatchedLabels) != 1 || d.MatchedLabels[0] != "AI-Assist" {
		t.Fatalf("label decision = %+v", d)
	}
	if len(d.Instructions) != 1 || d.Instructions[0] != "Assist with this issue." {
		t.Fatalf("instructions = %v", d.Instructions)
	}

	// Missing label: no trigger.
	d = evaluateTriggers(p, b, &gitea.Issue{Number: 7}, nil, nil, 0, false)
	if d.Triggered {
		t.Fatalf("unexpected trigger without label: %+v", d)
	}

	// label_cleared never triggers, even if a label is still present.
	b.Action = "label_cleared"
	d = evaluateTriggers(p, b, issue, nil, nil, 0, false)
	if d.Triggered {
		t.Fatalf("label_cleared triggered: %+v", d)
	}

	// Labels only trigger on label events, not on unrelated comments.
	b = eventEvent(event.DomainIssue, "comment", "created")
	d = evaluateTriggers(p, b, issue, nil, []gitea.Comment{humanComment(1, "no mention")}, 0, false)
	if d.Triggered {
		t.Fatalf("label triggered on comment event: %+v", d)
	}

	// Without a configured prompt, a generic label instruction is produced.
	p.Triggers.LabelPrompts = nil
	b = eventEvent(event.DomainIssue, "label", "label_updated")
	d = evaluateTriggers(p, b, issue, nil, nil, 0, false)
	if !d.Triggered || len(d.Instructions) != 1 || !strings.Contains(d.Instructions[0], "AI-Assist") {
		t.Fatalf("default label instruction = %+v", d)
	}
}

func TestEvaluateAssignTrigger(t *testing.T) {
	p := testProject()
	b := eventEvent(event.DomainIssue, "assign", "assigned")

	assigned := &gitea.Issue{Number: 7, Assignees: []gitea.User{{Login: "AGENT-BOT"}}}
	d := evaluateTriggers(p, b, assigned, nil, nil, 0, false)
	if !d.Triggered || len(d.Reasons) != 1 || d.Reasons[0] != "assigned" {
		t.Fatalf("assign decision = %+v", d)
	}

	// Assigned to somebody else.
	d = evaluateTriggers(p, b, &gitea.Issue{Number: 7, Assignees: []gitea.User{{Login: "alice"}}}, nil, nil, 0, false)
	if d.Triggered {
		t.Fatalf("assigned to other user triggered: %+v", d)
	}
	// Unassigned action does not trigger.
	b.Action = "unassigned"
	d = evaluateTriggers(p, b, assigned, nil, nil, 0, false)
	if d.Triggered {
		t.Fatalf("unassigned triggered: %+v", d)
	}
	// Disabled by config.
	p.Triggers.OnAssign = false
	b.Action = "assigned"
	d = evaluateTriggers(p, b, assigned, nil, nil, 0, false)
	if d.Triggered {
		t.Fatalf("assign triggered while disabled: %+v", d)
	}
}

func TestEvaluateReviewRequestAndPROpens(t *testing.T) {
	p := testProject()
	pr := &gitea.PullRequest{Number: 8, RequestedReviewers: []gitea.User{{Login: "agent-bot"}}}

	b := eventEvent(event.DomainPR, "review_request", "review_requested")
	d := evaluateTriggers(p, b, &gitea.Issue{Number: 8}, pr, nil, 0, false)
	if !d.Triggered || d.Reasons[0] != "review_requested" {
		t.Fatalf("review request decision = %+v", d)
	}
	b.Action = "review_request_removed"
	d = evaluateTriggers(p, b, &gitea.Issue{Number: 8}, pr, nil, 0, false)
	if d.Triggered {
		t.Fatalf("removed review request triggered: %+v", d)
	}
	b.Action = "review_requested"
	d = evaluateTriggers(p, b, &gitea.Issue{Number: 8}, &gitea.PullRequest{Number: 8, RequestedReviewers: []gitea.User{{Login: "alice"}}}, nil, 0, false)
	if d.Triggered {
		t.Fatalf("review requested from somebody else triggered: %+v", d)
	}

	// PR opened / sync are opt-in.
	opened := eventEvent(event.DomainPR, "state", "opened")
	d = evaluateTriggers(p, opened, &gitea.Issue{Number: 8}, pr, nil, 0, false)
	if d.Triggered {
		t.Fatalf("pr opened triggered while disabled: %+v", d)
	}
	p.Triggers.OnPROpen = true
	d = evaluateTriggers(p, opened, &gitea.Issue{Number: 8}, pr, nil, 0, false)
	if !d.Triggered {
		t.Fatalf("pr opened should trigger: %+v", d)
	}

	sync := eventEvent(event.DomainPR, "sync", "synchronized")
	d = evaluateTriggers(p, sync, &gitea.Issue{Number: 8}, pr, nil, 0, false)
	if d.Triggered {
		t.Fatalf("pr sync triggered while disabled: %+v", d)
	}
	p.Triggers.OnPRSync = true
	d = evaluateTriggers(p, sync, &gitea.Issue{Number: 8}, pr, nil, 0, false)
	if !d.Triggered {
		t.Fatalf("pr sync should trigger: %+v", d)
	}
}
