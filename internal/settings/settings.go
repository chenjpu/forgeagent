// Package settings defines the shared platform document stored in JetStream
// KV and consumed by the relay, workers and the control plane.
package settings

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// maxPermissionRules bounds the per-project / global tool permission list.
const maxPermissionRules = 64

// PermissionRule is one ordered tool permission rule for an agent runtime.
// OpenCode evaluates rules in order and the last match wins, so order is
// preserved. Effects are "allow" or "deny"; "ask" is rejected because the
// worker is an unattended client and cannot answer approval prompts.
type PermissionRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// Triggers defines generic human-AI collaboration wake-up rules.
type Triggers struct {
	MentionNames        []string          `json:"mention_names,omitempty"`
	SlashCommands       []string          `json:"slash_commands,omitempty"`
	Labels              []string          `json:"labels,omitempty"`
	LabelPrompts        map[string]string `json:"label_prompts,omitempty"`
	OnAssign            bool              `json:"on_assign,omitempty"`
	OnReviewRequest     bool              `json:"on_review_request,omitempty"`
	OnPROpen            bool              `json:"on_pr_open,omitempty"`
	OnPRSync            bool              `json:"on_pr_sync,omitempty"`
	ReplyWithoutMention bool              `json:"reply_without_mention,omitempty"`
}

// Project binds one project to one Gitea repository, its credentials and its
// trigger rules. Secrets in this struct are stored in the internal KV bucket
// and must never be returned unmasked by the control API.
type Project struct {
	ID               string `json:"id"`
	Name             string `json:"name,omitempty"`
	GiteaURL         string `json:"gitea_url"`
	Repo             string `json:"repo"`
	BotUsername      string `json:"bot_username,omitempty"`
	Token            string `json:"token,omitempty"`
	TokenEnv         string `json:"token_env,omitempty"`
	BotToken         string `json:"bot_token,omitempty"`
	BotTokenEnv      string `json:"bot_token_env,omitempty"`
	WebhookSecret    string `json:"webhook_secret,omitempty"`
	WebhookSecretEnv string `json:"webhook_secret_env,omitempty"`
	Agent            string `json:"agent,omitempty"`
	// Workdir overrides the project workspace checkout directory. A relative
	// path is resolved against the worker's workspace_root (default: project
	// id); an absolute path is used as-is.
	Workdir string `json:"workdir,omitempty"`
	// Permissions overrides the worker's default OpenCode tool rules for this
	// project. Empty falls back to the worker-level opencode.permissions.
	Permissions []PermissionRule `json:"permissions,omitempty"`
	Triggers    Triggers         `json:"triggers"`
}

// NormalizePermissions trims and validates ordered permission rules. An empty
// list stays nil so callers can apply their own fallback.
func NormalizePermissions(rules []PermissionRule) ([]PermissionRule, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	if len(rules) > maxPermissionRules {
		return nil, fmt.Errorf("too many permission rules (%d, max %d)", len(rules), maxPermissionRules)
	}
	out := make([]PermissionRule, 0, len(rules))
	for i, r := range rules {
		action := strings.TrimSpace(r.Action)
		resource := strings.TrimSpace(r.Resource)
		effect := strings.ToLower(strings.TrimSpace(r.Effect))
		if action == "" || resource == "" {
			return nil, fmt.Errorf("permission rule %d needs action and resource", i+1)
		}
		switch effect {
		case "allow", "deny":
		case "ask":
			return nil, fmt.Errorf("permission rule %d: effect \"ask\" is not supported in unattended sessions (use allow or deny)", i+1)
		default:
			return nil, fmt.Errorf("permission rule %d: invalid effect %q (want allow or deny)", i+1, r.Effect)
		}
		out = append(out, PermissionRule{Action: action, Resource: resource, Effect: effect})
	}
	return out, nil
}

// ValidateWorkdir checks a project workdir override. Absolute paths are
// allowed; relative paths must stay inside workspace_root (no "." or ".."
// escapes).
func ValidateWorkdir(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if strings.ContainsRune(s, '\x00') {
		return errors.New("workdir contains a NUL byte")
	}
	if filepath.IsAbs(s) {
		return nil
	}
	clean := filepath.Clean(s)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("relative workdir %q must name a subdirectory", raw)
	}
	if filepath.IsAbs(clean) {
		return fmt.Errorf("invalid workdir %q", raw)
	}
	return nil
}

// Document is the single platform configuration object persisted in KV under
// the key "platform" of the <prefix>_config bucket.
type Document struct {
	Revision  int64     `json:"revision"`
	UpdatedAt string    `json:"updated_at,omitempty"`
	Projects  []Project `json:"projects"`
}

// NormalizeTriggers canonicalises trigger rules (lower-case mentions and
// slash commands, de-duplicated labels) and is shared by every component so
// config edits follow the same rules as worker startup.
func NormalizeTriggers(t *Triggers) {
	if t == nil {
		return
	}
	seen := map[string]bool{}
	var mentions []string
	for _, m := range t.MentionNames {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" {
			continue
		}
		if !strings.HasPrefix(m, "@") {
			m = "@" + m
		}
		if !seen[m] {
			seen[m] = true
			mentions = append(mentions, m)
		}
	}
	t.MentionNames = mentions

	seen = map[string]bool{}
	var cmds []string
	for _, c := range t.SlashCommands {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if !strings.HasPrefix(c, "/") {
			c = "/" + c
		}
		if !seen[c] {
			seen[c] = true
			cmds = append(cmds, c)
		}
	}
	t.SlashCommands = cmds

	seen = map[string]bool{}
	var labels []string
	for _, l := range t.Labels {
		l = strings.TrimSpace(l)
		if l == "" || seen[strings.ToLower(l)] {
			continue
		}
		seen[strings.ToLower(l)] = true
		labels = append(labels, l)
	}
	t.Labels = labels

	if len(t.LabelPrompts) > 0 {
		normalized := make(map[string]string, len(t.LabelPrompts))
		for k, v := range t.LabelPrompts {
			k = strings.ToLower(strings.TrimSpace(k))
			if k == "" {
				continue
			}
			if strings.TrimSpace(v) != "" {
				normalized[k] = strings.TrimSpace(v)
			}
		}
		t.LabelPrompts = normalized
	}
}
