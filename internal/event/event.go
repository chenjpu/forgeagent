// Package event defines the metadata-only event envelope shared by the relay
// and workers, and the subject taxonomy used on Core NATS.
package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	// SchemaV1 is the envelope schema emitted by the relay.
	SchemaV1 = "forgeagent.v1"
	// ProviderGitea is the provider token for Gitea.
	ProviderGitea = "gitea"
	// DomainIssue covers issues.
	DomainIssue = "issue"
	// DomainPR covers pull requests and PR review comments.
	DomainPR = "pr"
)

var (
	projectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	tokenRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	delivRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	prefixRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
)

// Event is the metadata-only event envelope. It intentionally carries no
// issue/comment body, title, label list, branch name or commit SHA; workers
// fetch the authoritative conversation from Gitea on wake-up.
type Event struct {
	Schema   string `json:"schema"`
	Delivery string `json:"delivery"`
	Provider string `json:"provider"`
	Project  string `json:"project"`
	RepoID   int64  `json:"repo_id,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Domain   string `json:"domain"`
	Number   int    `json:"number"`
	Kind     string `json:"kind"`
	Action   string `json:"action"`
	Actor    string `json:"actor,omitempty"`
	URL      string `json:"url,omitempty"`
	TS       string `json:"ts,omitempty"`
	// Replay marks a synthetic event published by the control plane's manual
	// replay button. Workers treat it as an explicit request to re-run the
	// assistant turn even when no new human comments exist. Relay never sets it.
	Replay bool `json:"replay,omitempty"`
	// ReplayOf is the original delivery this manual replay is re-running.
	// Workers use it to locate and update the original bot reply comment
	// instead of appending a duplicate comment.
	ReplayOf string `json:"replay_of,omitempty"`
	// ReplyCommentID is the Gitea comment ID previously associated with
	// ReplayOf (resolved by the control plane from reply records when known).
	// Workers verify that the comment is a bot reply before editing it.
	ReplyCommentID int64 `json:"reply_comment_id,omitempty"`
	// TriggerCommentID is the Gitea comment ID that triggered this event when
	// the webhook is comment-related (metadata only). Replays carry it so the
	// worker can verify whether that comment still exists in the current Gitea
	// state; content itself is always fetched from Gitea.
	TriggerCommentID int64 `json:"trigger_comment_id,omitempty"`
}

// Key is the logical resource identity used for per-resource serialization
// and OpenCode session mapping. It deliberately excludes kind/action/actor.
func (b Event) Key() string {
	return fmt.Sprintf("%s/%s/%s/%d", b.Provider, b.Project, b.Domain, b.Number)
}

// Subject returns the Core NATS subject:
//
//	evt.<provider>.<project>.<domain>.<number>.<kind>.<action>
//
// All tokens are finite/low-cardinality and safe for NATS subjects: no label
// names, usernames, branch names, titles, bodies or delivery IDs.
func (b Event) Subject() string {
	return fmt.Sprintf("evt.%s.%s.%s.%d.%s.%s",
		b.Provider, b.Project, b.Domain, b.Number, b.Kind, b.Action)
}

// SubjectForPrefix returns the JetStream event stream subject scoped by the
// shared kv_prefix:
//
//	evt.<prefix>.<provider>.<project>.<domain>.<number>.<kind>.<action>
//
// The prefix scopes subjects so multiple event deployments can share one NATS
// account without overlapping JetStream event streams.
func (b Event) SubjectForPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = "forgeagent"
	}
	return fmt.Sprintf("evt.%s.%s.%s.%s.%d.%s.%s",
		prefix, b.Provider, b.Project, b.Domain, b.Number, b.Kind, b.Action)
}

// ValidPrefix reports whether s is safe as a NATS subject token and stream
// name fragment (kv_prefix).
func ValidPrefix(s string) bool { return prefixRe.MatchString(s) }

// Validate checks schema, token safety and required fields.
func (b Event) Validate() error {
	if b.Schema != SchemaV1 {
		return fmt.Errorf("unsupported schema %q (want %q)", b.Schema, SchemaV1)
	}
	if !delivRe.MatchString(b.Delivery) {
		return fmt.Errorf("invalid delivery %q", b.Delivery)
	}
	if b.Provider != ProviderGitea {
		return fmt.Errorf("unsupported provider %q", b.Provider)
	}
	if !projectRe.MatchString(b.Project) {
		return fmt.Errorf("invalid project %q", b.Project)
	}
	if b.Domain != DomainIssue && b.Domain != DomainPR {
		return fmt.Errorf("unsupported domain %q", b.Domain)
	}
	if b.Number <= 0 {
		return fmt.Errorf("invalid number %d", b.Number)
	}
	if !tokenRe.MatchString(b.Kind) {
		return fmt.Errorf("invalid kind %q", b.Kind)
	}
	if !tokenRe.MatchString(b.Action) {
		return fmt.Errorf("invalid action %q", b.Action)
	}
	if b.ReplayOf != "" && !delivRe.MatchString(b.ReplayOf) {
		return fmt.Errorf("invalid replay_of delivery %q", b.ReplayOf)
	}
	if b.ReplyCommentID < 0 {
		return fmt.Errorf("invalid reply_comment_id %d", b.ReplyCommentID)
	}
	if b.TriggerCommentID < 0 {
		return fmt.Errorf("invalid trigger_comment_id %d", b.TriggerCommentID)
	}
	return nil
}

// ParseEvent decodes and validates a event from JSON.
func ParseEvent(data []byte) (Event, error) {
	var b Event
	if err := json.Unmarshal(data, &b); err != nil {
		return Event{}, fmt.Errorf("decode event: %w", err)
	}
	if err := b.Validate(); err != nil {
		return Event{}, err
	}
	return b, nil
}

// ValidProject reports whether s is a safe project token for NATS subjects.
func ValidProject(s string) bool { return projectRe.MatchString(s) }

// OwnerRepo splits "owner/repo".
func OwnerRepo(full string) (string, string, error) {
	full = strings.TrimSpace(full)
	parts := strings.Split(full, "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", errors.New(`repo must be "owner/name"`)
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), nil
}
