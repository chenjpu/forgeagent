package worker

import (
	"strings"
	"testing"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
)

func TestBuildPromptFreshAndIncremental(t *testing.T) {
	p := testProject()
	issue := &gitea.Issue{Number: 7, Title: "Fix the widget", Body: "The widget fails on startup.", State: "open"}
	b := eventEvent(event.DomainIssue, "comment", "created")
	b.TS = "2026-12-25T10:00:00Z"
	comments := []gitea.Comment{
		{ID: 1, Body: "first message", User: gitea.User{Login: "alice"}, CreatedAt: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)},
		{ID: 2, Body: "assistant previous reply\n\n<!-- forgeagent:v1 delivery=old msg=m -->", User: gitea.User{Login: "agent-bot"}},
		{ID: 3, Body: "@agent please explain", User: gitea.User{Login: "bob"}},
	}
	decision := Decision{
		Triggered: true, Reasons: []string{"comment (@agent)"},
		NewComments: []gitea.Comment{comments[2]}, MaxCommentID: 3,
		Instructions: []string{"Be extra careful."},
	}

	fresh := buildPrompt(promptInput{
		Project: p, Event: b, Issue: issue, Comments: comments, Decision: decision,
		Diff: "diff --git a/x b/x\n+fixed", Fresh: true, BotUsername: "agent-bot",
	})
	for _, want := range []string{
		"o/r", "issue #7: Fix the widget", "state=open", "Project: Demo (demo)",
		"@agent-bot", "comment (@agent)", "@bob", "@agent please explain",
		"Current description:", "The widget fails on startup.",
		"first message", "assistant previous reply", "as a new Gitea comment",
		"diff --git a/x b/x", "Be extra careful.",
		"Do not use tools", "tool-call markup",
	} {
		if !strings.Contains(fresh, want) {
			t.Errorf("fresh prompt missing %q\n%s", want, fresh)
		}
	}
	if strings.Contains(fresh, "<!-- forgeagent:v1") {
		t.Errorf("prompt leaked hidden marker:\n%s", fresh)
	}
	if !strings.Contains(fresh, "Trigger: comment (@agent)") {
		t.Errorf("trigger missing:\n%s", fresh)
	}

	inc := buildPrompt(promptInput{
		Project: p, Event: b, Issue: issue, Comments: comments, Decision: decision,
		Fresh: false, BotUsername: "agent-bot",
	})
	if !strings.Contains(inc, "already have the earlier conversation") {
		t.Errorf("incremental prompt missing handoff:\n%s", inc)
	}
	if strings.Contains(inc, "Current description:") {
		t.Errorf("incremental prompt should not repeat the description:\n%s", inc)
	}
	if strings.Contains(inc, "first message") {
		t.Errorf("incremental prompt should not repeat old thread:\n%s", inc)
	}
	if !strings.Contains(inc, "@agent please explain") {
		t.Errorf("incremental prompt missing new comment:\n%s", inc)
	}
}

func TestBuildPromptTruncatesLargeInputs(t *testing.T) {
	p := testProject()
	big := strings.Repeat("x", 50000)
	issue := &gitea.Issue{Number: 1, Title: "T", Body: big, State: "open"}
	b := eventEvent(event.DomainIssue, "comment", "created")
	comments := []gitea.Comment{humanComment(1, big)}
	d := Decision{Triggered: true, Reasons: []string{"comment"}, NewComments: comments, MaxCommentID: 1}

	out := buildPrompt(promptInput{
		Project: p, Event: b, Issue: issue, Comments: comments, Decision: d,
		Diff: strings.Repeat("y", 50000), Fresh: true, MaxThreadLen: 500, MaxDiffLen: 300,
	})
	if !strings.Contains(out, "(truncated)") {
		t.Errorf("expected truncation marker in prompt")
	}
	if len(out) > 40000 {
		t.Errorf("prompt unexpectedly large: %d bytes", len(out))
	}
}

func TestBuildPromptPublishWorkspace(t *testing.T) {
	p := testProject()
	issue := &gitea.Issue{Number: 7, Title: "Fix", Body: "Body", State: "open"}
	b := eventEvent(event.DomainIssue, "comment", "created")
	d := Decision{Triggered: true, Reasons: []string{"comment (@agent)"}}
	out := buildPrompt(promptInput{Project: p, Event: b, Issue: issue, Decision: d, Fresh: true, WorkspaceDir: "/ws", Publish: true})
	if !strings.Contains(out, "will be committed, pushed") || !strings.Contains(out, "do not run git commit/push") {
		t.Fatalf("publish instructions missing:\n%s", out)
	}
	without := buildPrompt(promptInput{Project: p, Event: b, Issue: issue, Decision: d, Fresh: true, WorkspaceDir: "/ws"})
	if strings.Contains(without, "will be committed, pushed") {
		t.Fatalf("publish instructions present without publish:\n%s", without)
	}
}


func TestBuildPromptMCPModeUsesCompactContext(t *testing.T) {
	p := testProject()
	p.GiteaURL = "https://git.example"
	issue := &gitea.Issue{Number: 102, Title: "MCP design", Body: "BIG ISSUE BODY SHOULD NOT BE INLINED", State: "open"}
	b := eventEvent(event.DomainIssue, "comment", "edited")
	b.Number = 102
	b.TriggerCommentID = 4002
	comments := []gitea.Comment{
		humanComment(4001, "old thread message"),
		humanComment(4002, "@agent please compare related issues"),
		humanComment(4003, "recent follow up"),
	}
	d := Decision{Triggered: true, Reasons: []string{"comment"}, NewComments: []gitea.Comment{comments[1], comments[2]}, MaxCommentID: 4003}
	out := buildPrompt(promptInput{
		Project: p, Event: b, Issue: issue, Comments: comments, Decision: d,
		Diff: "diff --git a/x b/x\n+big diff", Fresh: true, BotUsername: "agent-bot",
		WorkspaceDir: "/ws", MCPEnabled: true, MCPServerName: "forgeagent-gitea",
		MCPAllowedTools: []string{"issue_read", "list_issues"},
	})
	for _, want := range []string{
		"MCP context mode", "forgeagent-gitea", "issue_read", "list_issues",
		"Gitea resource URL:", "/issues/102", "Trigger comment URL:", "#issuecomment-4002",
		"@agent please compare related issues", "recent follow up",
		"read the complete Issue/PR description",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("mcp prompt missing %q\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"BIG ISSUE BODY SHOULD NOT BE INLINED", "old thread message", "big diff", "Current description:", "Conversation thread so far:"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("mcp prompt should not include %q\n%s", unwanted, out)
		}
	}
	if strings.Contains(out, "Do not use tools") {
		t.Errorf("mcp prompt must allow tools:\n%s", out)
	}
}
