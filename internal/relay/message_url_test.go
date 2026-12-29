package relay

import (
	"net/http"
	"testing"

	"github.com/chenjpu/forgeagent/internal/gitea"
)

func TestMessageURLPrefersCommentHTMLURL(t *testing.T) {
	payload := []byte(`{"comment":{"id":5,"html_url":"https://git.example/o/r/issues/12#issuecomment-5"}}`)
	if got := gitea.MessageURL("issue_comment", "https://git.example/o/r/issues/12", payload); got != "https://git.example/o/r/issues/12#issuecomment-5" {
		t.Fatalf("html_url fallback = %q", got)
	}
	payload = []byte(`{"comment":{"id":5,"body":"hi"}}`)
	if got := gitea.MessageURL("issue_comment", "https://git.example/o/r/issues/12", payload); got != "https://git.example/o/r/issues/12#issuecomment-5" {
		t.Fatalf("comment anchor = %q", got)
	}
	if got := gitea.MessageURL("issues", "https://git.example/o/r/issues/12", payload); got != "https://git.example/o/r/issues/12" {
		t.Fatalf("non comment event = %q", got)
	}
}

func TestHookAcceptedAuditStoresMessageAnchor(t *testing.T) {
	pub := &fakePublisher{}
	s := newTestServer(t, pub)
	rr := doHook(s, "demo", "d-anchor", "issue_comment", testSecret, commentPayload)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	events, err := s.coord.ListEvents(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || events[0].URL != "https://git.example/chenjpu/demo/issues/12#issuecomment-5" {
		t.Fatalf("audit events = %+v", events)
	}
}
