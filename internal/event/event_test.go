package event

import (
	"encoding/json"
	"testing"
)

func validEvent() Event {
	return Event{
		Schema: SchemaV1, Delivery: "delivery-1", Provider: ProviderGitea,
		Project: "demo", RepoID: 42, Repo: "chenjpu/demo",
		Domain: DomainIssue, Number: 165, Kind: "comment", Action: "created",
	}
}

func TestEventValidateKeySubject(t *testing.T) {
	b := validEvent()
	if err := b.Validate(); err != nil {
		t.Fatalf("valid event rejected: %v", err)
	}
	if got, want := b.Key(), "gitea/demo/issue/165"; got != want {
		t.Fatalf("Key() = %q, want %q", got, want)
	}
	if got, want := b.Subject(), "evt.gitea.demo.issue.165.comment.created"; got != want {
		t.Fatalf("Subject() = %q, want %q", got, want)
	}
}

func TestEventRejectsBadTokens(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Event)
	}{
		{"schema", func(b *Event) { b.Schema = "ronglabel.event/v1" }},
		{"delivery", func(b *Event) { b.Delivery = "has space" }},
		{"provider", func(b *Event) { b.Provider = "github" }},
		{"project uppercase", func(b *Event) { b.Project = "Demo" }},
		{"project dot", func(b *Event) { b.Project = "a.b" }},
		{"domain", func(b *Event) { b.Domain = "wiki" }},
		{"number", func(b *Event) { b.Number = 0 }},
		{"kind", func(b *Event) { b.Kind = "comment.created" }},
		{"action", func(b *Event) { b.Action = "created by chenjpu" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := validEvent()
			tc.mutate(&b)
			if err := b.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestParseEventRoundTrip(t *testing.T) {
	b := validEvent()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseEvent(raw)
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if got.Subject() != b.Subject() || got.Delivery != b.Delivery {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if _, err := ParseEvent([]byte(`{"schema":"forgeagent.v1"}`)); err == nil {
		t.Fatal("expected validation error for incomplete event")
	}
}

func TestOwnerRepo(t *testing.T) {
	owner, repo, err := OwnerRepo("chenjpu/demo")
	if err != nil || owner != "chenjpu" || repo != "demo" {
		t.Fatalf("OwnerRepo = %q, %q, %v", owner, repo, err)
	}
	for _, bad := range []string{"", "demo", "a/b/c", "/b", "a/"} {
		if _, _, err := OwnerRepo(bad); err == nil {
			t.Fatalf("OwnerRepo(%q) should fail", bad)
		}
	}
}
