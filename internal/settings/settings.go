// Package settings defines the shared platform document stored in JetStream
// KV and consumed by the relay, workers and the control plane.
package settings

import "strings"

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
	ID               string   `json:"id"`
	Name             string   `json:"name,omitempty"`
	GiteaURL         string   `json:"gitea_url"`
	Repo             string   `json:"repo"`
	BotUsername      string   `json:"bot_username,omitempty"`
	Token            string   `json:"token,omitempty"`
	TokenEnv         string   `json:"token_env,omitempty"`
	BotToken         string   `json:"bot_token,omitempty"`
	BotTokenEnv      string   `json:"bot_token_env,omitempty"`
	WebhookSecret    string   `json:"webhook_secret,omitempty"`
	WebhookSecretEnv string   `json:"webhook_secret_env,omitempty"`
	Agent            string   `json:"agent,omitempty"`
	Triggers         Triggers `json:"triggers"`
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
