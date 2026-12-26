package worker

import (
	"strings"
	"testing"

	"github.com/chenjpu/forgeagent/internal/gitea"
)

func TestBuildReplyBodyIncludesVirtualEmployeeAttribution(t *testing.T) {
	body := buildReplyBody("hello", "0001", "committer", "d-1", "m-1")
	if !strings.HasPrefix(body, "> 🤖 虚拟员工：`0001`（committer）\n\nhello") {
		t.Fatalf("unexpected attribution prefix: %q", body)
	}
	if !strings.Contains(body, "<!-- forgeagent:v1 delivery=d-1 msg=m-1 worker_id=0001 -->") {
		t.Fatalf("missing hidden marker: %q", body)
	}
	if !hasCommentWithDelivery([]gitea.Comment{{Body: body}}, "d-1") {
		t.Fatal("delivery duplicate detection must keep working with worker_id in marker")
	}
}

func TestMarkerSafeWorkerIDKeepsCommentWellFormed(t *testing.T) {
	body := buildReplyBody("hi", "a--><b>", "", "d-2", "m-2")
	if strings.Count(body, "-->") != 1 {
		t.Fatalf("worker id must not close hidden marker early: %q", body)
	}
	if !hasCommentWithDelivery([]gitea.Comment{{Body: body}}, "d-2") {
		t.Fatal("delivery duplicate detection failed for sanitized worker id")
	}
}
