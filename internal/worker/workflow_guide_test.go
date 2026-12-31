package worker

import (
	"context"
	"testing"

	"github.com/chenjpu/forgeagent/internal/event"
	"github.com/chenjpu/forgeagent/internal/gitea"
	"github.com/chenjpu/forgeagent/internal/settings"
)

func TestWorkflowIgnoresWorkflowGuideIssue(t *testing.T) {
	g, o, sup, store := newWorkflowFixture(t)
	ctx := context.Background()
	g.seedIssue(70, gitea.Issue{
		Title: "[ForgeAgent] 研发流程与指令指南（demo）",
		Body:  settings.WorkflowGuideMarkerPrefix + "project=demo template=v1 -->\n\n# 指南\n",
		State: "open", User: gitea.User{Login: "opencode"},
	})
	c := g.addComment(70, "alice", "@agent 开始设计")
	ev := workflowEvent(event.DomainIssue, "comment", "created", "guide-1", 70, "alice")
	ev.TriggerCommentID = c.ID
	if err := sup.handle(ctx, ev); err != nil {
		t.Fatalf("handle guide comment: %v", err)
	}
	if comments := g.commentsFor(70); len(comments) != 1 {
		t.Fatalf("guide issue must not receive bot replies: %#v", comments)
	}
	issue := g.issue(70)
	if hasLabel(issue.Labels, "status/design-in-progress") || hasLabel(issue.Labels, "status/needs-design-review") {
		t.Fatalf("guide issue must not enter design workflow: %v", issue.Labels)
	}
	if prompts := o.prompts("ses_1"); len(prompts) != 0 {
		t.Fatalf("guide issue must not invoke model: %v", prompts)
	}
	if ok, err := store.IsProcessed("demo:guide-1"); err != nil || !ok {
		t.Fatalf("guide delivery processed = %v, err=%v", ok, err)
	}
}
