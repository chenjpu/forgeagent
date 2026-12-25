package gitea

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
)

// Hook is the subset of a Gitea repository webhook used by the control plane.
type Hook struct {
	ID        int64          `json:"id"`
	Type      string         `json:"type"`
	Active    bool           `json:"active"`
	Events    []string       `json:"events"`
	Config    map[string]any `json:"config"`
	CreatedAt string         `json:"created_at,omitempty"`
	UpdatedAt string         `json:"updated_at,omitempty"`
}

// URL returns the configured webhook target URL.
func (h Hook) URL() string {
	if h.Config == nil {
		return ""
	}
	if u, ok := h.Config["url"].(string); ok {
		return u
	}
	return ""
}

// ContentType returns the configured webhook content type.
func (h Hook) ContentType() string {
	if h.Config == nil {
		return ""
	}
	if v, ok := h.Config["content_type"].(string); ok {
		return v
	}
	return ""
}

type hookOption struct {
	Type   string         `json:"type"`
	Active bool           `json:"active"`
	Events []string       `json:"events"`
	Config map[string]any `json:"config"`
}

func hookBody(webhookURL, secret string, events []string, active bool) hookOption {
	cfg := map[string]any{"url": webhookURL, "content_type": "json"}
	if secret != "" {
		cfg["secret"] = secret
	}
	return hookOption{Type: "gitea", Active: active, Events: events, Config: cfg}
}

// ListHooks lists repository webhooks.
func (c *Client) ListHooks(ctx context.Context) ([]Hook, error) {
	var hooks []Hook
	if err := c.do(ctx, http.MethodGet, c.apiURL("/hooks", nil), nil, &hooks); err != nil {
		return nil, err
	}
	return hooks, nil
}

// CreateHook registers a Gitea webhook pointing at webhookURL.
func (c *Client) CreateHook(ctx context.Context, webhookURL, secret string, events []string) (*Hook, error) {
	var hook Hook
	if err := c.do(ctx, http.MethodPost, c.apiURL("/hooks", nil), hookBody(webhookURL, secret, events, true), &hook); err != nil {
		return nil, err
	}
	return &hook, nil
}

// UpdateHook updates an existing webhook (URL, secret, events, active flag).
func (c *Client) UpdateHook(ctx context.Context, id int64, webhookURL, secret string, events []string, active bool) (*Hook, error) {
	var hook Hook
	path := "/hooks/" + strconv.FormatInt(id, 10)
	if err := c.do(ctx, http.MethodPatch, c.apiURL(path, nil), hookBody(webhookURL, secret, events, active), &hook); err != nil {
		return nil, fmt.Errorf("update hook %d: %w", id, err)
	}
	return &hook, nil
}

// DeleteHook removes a repository webhook.
func (c *Client) DeleteHook(ctx context.Context, id int64) error {
	path := "/hooks/" + strconv.FormatInt(id, 10)
	if err := c.do(ctx, http.MethodDelete, c.apiURL(path, nil), nil, nil); err != nil {
		return fmt.Errorf("delete hook %d: %w", id, err)
	}
	return nil
}
