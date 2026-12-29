package gitea

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/event"
)

// Normalize converts a Gitea webhook payload into a metadata-only event.
//
// It returns (zero, "", err) for malformed payloads, and (zero, reason, nil)
// for events that are intentionally ignored (bot sender, unsupported event).
func Normalize(projectID, giteaBaseURL, botUsername, eventType, delivery string, payload []byte, now time.Time) (event.Event, string, error) {
	var root map[string]any
	if err := json.Unmarshal(payload, &root); err != nil {
		return event.Event{}, "", fmt.Errorf("decode webhook payload: %w", err)
	}
	eventType = strings.ToLower(strings.TrimSpace(eventType))
	if eventType == "" {
		return event.Event{}, "missing event type", nil
	}
	if delivery == "" {
		return event.Event{}, "", fmt.Errorf("missing delivery id")
	}

	repoObj := asMap(root["repository"])
	repo := str(repoObj, "full_name")
	if repo == "" {
		return event.Event{}, "", fmt.Errorf("payload has no repository.full_name")
	}
	sender := str(asMap(root["sender"]), "login")
	if botUsername != "" && strings.EqualFold(sender, botUsername) {
		return event.Event{}, "ignored: event sent by bot account", nil
	}

	issueObj := asMap(root["issue"])
	prObj := asMap(root["pull_request"])
	hasPRPayload := root["pull_request"] != nil

	domain := event.DomainIssue
	kind := ""
	action := strings.ToLower(strings.TrimSpace(str(root, "action")))

	switch eventType {
	case "issue_comment", "pull_request_comment":
		kind = "comment"
		if eventType == "pull_request_comment" || issueObj["pull_request"] != nil || hasPRPayload {
			domain = event.DomainPR
		}
		action = normalizeAction(action, "created")
		if !isOneOf(action, "created", "edited", "deleted") {
			return event.Event{}, "ignored: unsupported comment action " + action, nil
		}

	case "pull_request_review":
		domain = event.DomainPR
		kind = "review"
		action = normalizeAction(action, "submitted")
		if !isOneOf(action, "submitted", "edited", "dismissed") {
			return event.Event{}, "ignored: unsupported review action " + action, nil
		}

	case "pull_request_review_comment":
		domain = event.DomainPR
		kind = "review_comment"
		action = normalizeAction(action, "created")
		if !isOneOf(action, "created", "edited", "deleted") {
			return event.Event{}, "ignored: unsupported review comment action " + action, nil
		}

	case "pull_request_review_request":
		domain = event.DomainPR
		kind = "review_request"
		action = normalizeAction(action, "review_requested")
		if action == "review_request_removed" || action == "removed" {
			action = "review_request_removed"
		} else {
			action = "review_requested"
		}

	case "pull_request_sync":
		domain = event.DomainPR
		kind = "sync"
		action = "synchronized"

	case "issue_label", "pull_request_label":
		if eventType == "pull_request_label" {
			domain = event.DomainPR
		}
		kind = "label"
		action = normalizeAction(action, "label_updated")
		if !isOneOf(action, "label_updated", "label_cleared", "label_added") {
			return event.Event{}, "ignored: unsupported label action " + action, nil
		}

	case "issue_assign", "pull_request_assign":
		if eventType == "pull_request_assign" {
			domain = event.DomainPR
		}
		kind = "assign"
		action = normalizeAction(action, "assigned")
		if action != "assigned" && action != "unassigned" {
			return event.Event{}, "ignored: unsupported assign action " + action, nil
		}

	case "issues":
		kind, action = classifyIssueAction(action)
		if kind == "" {
			return event.Event{}, "ignored: unsupported issue action " + action, nil
		}

	case "pull_request":
		domain = event.DomainPR
		kind, action = classifyPRAction(action)
		if kind == "" {
			return event.Event{}, "ignored: unsupported pull_request action " + action, nil
		}

	default:
		return event.Event{}, "ignored: unsupported event type " + eventType, nil
	}

	number := asInt(root["number"])
	if number == 0 {
		number = asInt(issueObj["number"])
	}
	if number == 0 {
		number = asInt(prObj["number"])
	}
	if number == 0 {
		number = asInt(prObj["index"])
	}
	if number <= 0 {
		return event.Event{}, "", fmt.Errorf("payload has no issue/PR number")
	}

	url := resourceURL(giteaBaseURL, repoObj, issueObj, prObj, repo, domain, number)
	triggerCommentID := asInt64(asMap(root["comment"])["id"])
	b := event.Event{
		Schema:           event.SchemaV1,
		Delivery:         delivery,
		Provider:         event.ProviderGitea,
		Project:          projectID,
		RepoID:           asInt64(repoObj["id"]),
		Repo:             repo,
		Domain:           domain,
		Number:           number,
		Kind:             kind,
		Action:           action,
		Actor:            sender,
		URL:              url,
		TriggerCommentID: triggerCommentID,
		TS:               now.UTC().Format(time.RFC3339),
	}
	if err := b.Validate(); err != nil {
		return event.Event{}, "", fmt.Errorf("normalized event invalid: %w", err)
	}
	return b, "", nil
}

func classifyIssueAction(action string) (kind, normalized string) {
	switch {
	case action == "":
		return "", ""
	case strings.HasPrefix(action, "label_"):
		return "label", action
	case action == "assigned" || action == "unassigned":
		return "assign", action
	case isOneOf(action, "opened", "closed", "reopened", "edited", "deleted", "transferred", "pinned", "unpinned", "locked", "unlocked", "milestoned", "demilestoned"):
		return "state", action
	default:
		return "", action
	}
}

func classifyPRAction(action string) (kind, normalized string) {
	switch {
	case action == "":
		return "", ""
	case strings.HasPrefix(action, "label_"):
		return "label", action
	case action == "assigned" || action == "unassigned":
		return "assign", action
	case strings.HasPrefix(action, "review_request"):
		if strings.HasSuffix(action, "removed") {
			return "review_request", "review_request_removed"
		}
		return "review_request", "review_requested"
	case action == "synchronized" || action == "synchronize" || action == "synced":
		return "sync", "synchronized"
	case isOneOf(action, "opened", "closed", "reopened", "edited", "ready", "converted_to_draft", "milestoned", "demilestoned", "pinned", "unpinned", "locked", "unlocked"):
		return "state", action
	default:
		return "", action
	}
}

func normalizeAction(action, fallback string) string {
	action = strings.ToLower(strings.TrimSpace(action))
	action = strings.ReplaceAll(action, "-", "_")
	action = strings.ReplaceAll(action, " ", "_")
	if action == "" {
		action = fallback
	}
	switch action {
	case "synchronize", "synced":
		action = "synchronized"
	case "review_request", "requested":
		action = "review_requested"
	}
	return action
}

// MessageURL returns the most precise Gitea web URL for a webhook event. For
// comment/review events it prefers the payload html_url (which includes the
// comment anchor) and falls back to the resource URL plus
// "#issuecomment-<comment id>". Other events return fallbackURL unchanged.
// Only link metadata is extracted; comment bodies never leave Gitea here.
func MessageURL(eventType, fallbackURL string, payload []byte) string {
	fallbackURL = strings.TrimSpace(fallbackURL)
	eventType = strings.ToLower(strings.TrimSpace(eventType))
	switch eventType {
	case "issue_comment", "pull_request_comment", "pull_request_review", "pull_request_review_comment":
	default:
		return fallbackURL
	}
	var root map[string]any
	if err := json.Unmarshal(payload, &root); err != nil {
		return fallbackURL
	}
	for _, key := range []string{"comment", "review"} {
		obj := asMap(root[key])
		if len(obj) == 0 {
			continue
		}
		if u := strings.TrimSpace(str(obj, "html_url")); u != "" {
			return u
		}
		if key == "comment" {
			if id := asInt64(obj["id"]); id > 0 && fallbackURL != "" {
				return fallbackURL + "#issuecomment-" + strconv.FormatInt(id, 10)
			}
		}
	}
	return fallbackURL
}

func resourceURL(base string, repoObj, issueObj, prObj map[string]any, repo, domain string, number int) string {
	if domain == event.DomainPR {
		if u := str(prObj, "html_url"); u != "" {
			return u
		}
	}
	if u := str(issueObj, "html_url"); u != "" {
		return u
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return ""
	}
	if domain == event.DomainPR {
		return fmt.Sprintf("%s/%s/pulls/%d", base, repo, number)
	}
	return fmt.Sprintf("%s/%s/issues/%d", base, repo, number)
}

func isOneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func str(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
