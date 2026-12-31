// Package opencode is a small client for the local OpenCode v2 HTTP API.
//
// The background service requires HTTP Basic auth (username "opencode" plus
// the password stored in ~/.config/opencode/service.json). The password is
// never logged.
package opencode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PermissionRule is one entry of the session permission list accepted by the
// OpenCode v2 session API.
type PermissionRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// DefaultPermissions denies all tools; this is the safe default for a fresh
// installation until the operator configures a tool policy explicitly.
func DefaultPermissions() []PermissionRule {
	return []PermissionRule{{Action: "*", Resource: "*", Effect: "deny"}}
}

// HTTPError describes a non-2xx OpenCode API response.
type HTTPError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("opencode %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// IsNotFound reports whether err is a 404 from the OpenCode API (e.g. a
// session that was deleted or lost).
func IsNotFound(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusNotFound
}

// IsConflict reports whether err is a 409 from the OpenCode API (for example a
// prompt message id that already has a durable record).
func IsConflict(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusConflict
}

// Client talks to an OpenCode v2 HTTP endpoint.
type Client struct {
	baseURL  string
	password string
	agent    string
	http     *http.Client
	// waitHTTP is used for long-lived wait calls: the wait endpoint may not
	// send response headers until a model turn finishes, so ResponseHeaderTimeout
	// must not cut off legitimate long-running turns.
	waitHTTP *http.Client
}

// NewClient creates a client. agent may be empty to use the server default.
func NewClient(baseURL, password, agent string) *Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	waitTransport := transport.Clone()
	waitTransport.ResponseHeaderTimeout = 0
	return &Client{
		baseURL:  strings.TrimRight(baseURL, "/"),
		password: password,
		agent:    strings.TrimSpace(agent),
		http: &http.Client{
			Timeout:   0, // context controls deadlines
			Transport: transport,
		},
		waitHTTP: &http.Client{
			Timeout:   0, // long-lived wait; worker WaitTimeout context controls deadline
			Transport: waitTransport,
		},
	}
}

// LoadLocalPassword reads the background service password from the current
// user's OpenCode config. It is only intended for loopback endpoints.
func LoadLocalPassword() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".config", "opencode", "service.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	var cfg struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.Password == "" {
		return "", fmt.Errorf("%s has no password field", path)
	}
	return cfg.Password, nil
}

// IsLoopbackURL reports whether rawURL points at the local machine.
func IsLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) (int, error) {
	return c.doJSONWith(ctx, c.http, method, path, in, out)
}

func (c *Client) doJSONWith(ctx context.Context, hc *http.Client, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.password != "" {
		req.SetBasicAuth("opencode", c.password)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, &HTTPError{
			Method: method,
			Path:   path,
			Status: resp.StatusCode,
			Body:   truncate(strings.TrimSpace(string(data)), 300),
		}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ModelRef is the OpenCode model reference sent on session creation.
type ModelRef struct {
	ProviderID string `json:"providerID"`
	ID         string `json:"id"`
	Variant    string `json:"variant,omitempty"`
}

// ParseModelRef parses "<providerID>/<modelID>" (model IDs may contain
// slashes). An empty string returns (nil, nil).
func ParseModelRef(raw string) (*ModelRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return nil, fmt.Errorf("invalid model %q (expected providerID/modelID)", raw)
		}
	}
	provider, id, ok := strings.Cut(s, "/")
	if !ok || provider == "" || id == "" {
		return nil, fmt.Errorf("invalid model %q (expected providerID/modelID)", raw)
	}
	return &ModelRef{ProviderID: provider, ID: id}, nil
}

// SessionOptions describes a new OpenCode session. Directory optionally pins
// the session location to an absolute project workspace path; empty keeps the
// OpenCode server default. Empty Permissions falls back to DefaultPermissions
// (deny all tools). Model optionally selects the provider model for the
// session; nil uses the agent default.
type SessionOptions struct {
	Title       string
	Agent       string
	Model       *ModelRef
	Directory   string
	Metadata    map[string]any
	Permissions []PermissionRule
}

// CreateSession creates an independent root OpenCode session (no parentID)
// using the client's default agent.
func (c *Client) CreateSession(ctx context.Context, title string, metadata map[string]any, permissions []PermissionRule) (string, error) {
	return c.CreateSessionWithOptions(ctx, SessionOptions{Title: title, Metadata: metadata, Permissions: permissions})
}

// CreateSessionWithAgent is CreateSession with an explicit agent override.
// An empty agent falls back to the client default.
func (c *Client) CreateSessionWithAgent(ctx context.Context, title, agent string, metadata map[string]any, permissions []PermissionRule) (string, error) {
	return c.CreateSessionWithOptions(ctx, SessionOptions{Title: title, Agent: agent, Metadata: metadata, Permissions: permissions})
}

// CreateSessionWithOptions creates an independent root OpenCode session with
// an optional working directory (location.directory) and tool permissions.
func (c *Client) CreateSessionWithOptions(ctx context.Context, opts SessionOptions) (string, error) {
	permissions := opts.Permissions
	if len(permissions) == 0 {
		permissions = DefaultPermissions()
	}
	body := map[string]any{
		"title":       opts.Title,
		"metadata":    opts.Metadata,
		"permissions": permissions,
	}
	agent := strings.TrimSpace(opts.Agent)
	if agent == "" {
		agent = c.agent
	}
	if agent != "" {
		body["agent"] = agent
	}
	if opts.Model != nil && strings.TrimSpace(opts.Model.ProviderID) != "" && strings.TrimSpace(opts.Model.ID) != "" {
		body["model"] = opts.Model
	}
	if dir := strings.TrimSpace(opts.Directory); dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", fmt.Errorf("resolve session directory: %w", err)
		}
		body["location"] = map[string]any{"directory": abs}
	}
	var resp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/session", body, &resp); err != nil {
		return "", err
	}
	if resp.Data.ID == "" {
		return "", errors.New("create session: empty session id")
	}
	return resp.Data.ID, nil
}

// MCPServerStatus is the runtime connection state of one OpenCode MCP server.
type MCPServerStatus struct {
	Name   string
	Status string
	Error  string
}

// MCPRemoteConfig configures a remote MCP server in OpenCode's runtime set.
// OAuth is always sent as false for ForgeAgent-managed read-only servers.
// Codemode is explicitly false so OpenCode exposes the server's individual
// tools as <server>_<tool>, matching ForgeAgent's exact allowlist instead of
// folding them into the execute/codemode catalog.
type MCPRemoteConfig struct {
	Type     string            `json:"type"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers,omitempty"`
	OAuth    bool              `json:"oauth"`
	Codemode bool              `json:"codemode"`
}

func mcpLocationPath(path, directory string) string {
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return path
	}
	q := url.Values{}
	q.Set("location[directory]", directory)
	return path + "?" + q.Encode()
}

// ListMCPServers returns MCP servers visible at the given workspace directory.
func (c *Client) ListMCPServers(ctx context.Context, directory string) ([]MCPServerStatus, error) {
	path := mcpLocationPath("/api/mcp", directory)
	var resp struct {
		Data []struct {
			Name   string `json:"name"`
			Status struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"status"`
		} `json:"data"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]MCPServerStatus, 0, len(resp.Data))
	for _, item := range resp.Data {
		out = append(out, MCPServerStatus{Name: item.Name, Status: item.Status.Status, Error: item.Status.Error})
	}
	return out, nil
}

// UpsertMCPServer adds or replaces an MCP server for the given workspace and
// connects it immediately. Runtime MCP configuration is scoped by directory.
func (c *Client) UpsertMCPServer(ctx context.Context, name, directory string, cfg MCPRemoteConfig) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("mcp server name is required")
	}
	path := mcpLocationPath("/api/experimental/mcp/"+url.PathEscape(name), directory)
	body := map[string]any{"config": cfg}
	_, err := c.doJSON(ctx, http.MethodPut, path, body, nil)
	return err
}

// RemoveMCPServer removes a runtime MCP server from the given workspace.
func (c *Client) RemoveMCPServer(ctx context.Context, name, directory string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("mcp server name is required")
	}
	path := mcpLocationPath("/api/experimental/mcp/"+url.PathEscape(name), directory)
	_, err := c.doJSON(ctx, http.MethodDelete, path, nil, nil)
	return err
}

// SendPrompt sends a prompt with a stable message id so retries are
// idempotent.
func (c *Client) SendPrompt(ctx context.Context, sessionID, messageID, text string) error {
	body := map[string]any{
		"id":   messageID,
		"text": text,
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/prompt"
	_, err := c.doJSON(ctx, http.MethodPost, path, body, nil)
	return err
}

// Wait blocks until the session's current turn is idle. This uses the
// experimental v2 wait endpoint and is therefore pinned to the tested
// OpenCode server version in deployment notes.
func (c *Client) Wait(ctx context.Context, sessionID string) error {
	path := "/api/experimental/session/" + url.PathEscape(sessionID) + "/wait"
	_, err := c.doJSONWith(ctx, c.waitHTTP, http.MethodPost, path, nil, nil)
	return err
}

// DeleteSession deletes a session (used by tests and cleanup tooling).
func (c *Client) DeleteSession(ctx context.Context, sessionID string) error {
	path := "/api/session/" + url.PathEscape(sessionID)
	_, err := c.doJSON(ctx, http.MethodDelete, path, nil, nil)
	return err
}

// TurnUsage holds token counts reported for one assistant message. Token
// fields are optional and stay zero when the runtime omits usage metadata.
type TurnUsage struct {
	InputTokens  int64
	OutputTokens int64
}

// LatestAssistantText returns the newest assistant text in the session's
// recent messages. The v2 message list is newest-first.
func (c *Client) LatestAssistantText(ctx context.Context, sessionID string) (string, error) {
	text, _, err := c.LatestAssistantTurn(ctx, sessionID)
	return text, err
}

// LatestAssistantTurn returns the newest assistant text along with optional
// token usage metadata from the same message.
func (c *Client) LatestAssistantTurn(ctx context.Context, sessionID string) (string, TurnUsage, error) {
	path := "/api/session/" + url.PathEscape(sessionID) + "/message?limit=20&order=desc&type=assistant"
	var resp struct {
		Data []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Tokens *struct {
				Input  int64 `json:"input"`
				Output int64 `json:"output"`
			} `json:"tokens"`
			Usage *struct {
				InputTokens      int64 `json:"input_tokens"`
				OutputTokens     int64 `json:"output_tokens"`
				PromptTokens     int64 `json:"prompt_tokens"`
				CompletionTokens int64 `json:"completion_tokens"`
				Input            int64 `json:"input"`
				Output           int64 `json:"output"`
			} `json:"usage"`
		} `json:"data"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return "", TurnUsage{}, err
	}
	for _, item := range resp.Data {
		if item.Type != "assistant" {
			continue
		}
		var parts []string
		for _, part := range item.Content {
			if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
				parts = append(parts, part.Text)
			}
		}
		if len(parts) <= 0 {
			continue
		}
		var usage TurnUsage
		switch {
		case item.Tokens != nil:
			usage.InputTokens = item.Tokens.Input
			usage.OutputTokens = item.Tokens.Output
		case item.Usage != nil:
			usage.InputTokens = firstNonZero(item.Usage.InputTokens, item.Usage.PromptTokens, item.Usage.Input)
			usage.OutputTokens = firstNonZero(item.Usage.OutputTokens, item.Usage.CompletionTokens, item.Usage.Output)
		}
		return strings.Join(parts, "\n"), usage, nil
	}
	return "", TurnUsage{}, errors.New("no assistant text found in recent messages")
}

func firstNonZero(values ...int64) int64 {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}

// LooksLikeToolCallLeak reports whether assistant text contains raw
// tool-call markup that leaked into the text channel (for example DeepSeek
// DSML tokens or XML <invoke>/<function_calls> blocks). Such text must never
// be posted as a Gitea comment.
func LooksLikeToolCallLeak(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	compact := strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "").Replace(lower)
	markers := []string{
		"<|dsml", "</|dsml", "<|tool", "</|tool",
		"<｜dsml", "</｜dsml", "<｜tool", "</｜tool",
		"<tool_call>", "</tool_call>", "<tool_use>", "</tool_use>",
		"<function_calls>", "</function_calls>", "<function_call>", "</function_call>",
		"<invoke name=", "</invoke>", "<parameter name=",
	}
	for _, marker := range markers {
		if strings.Contains(lower, marker) || strings.Contains(compact, marker) {
			return true
		}
	}
	return false
}

// StableMessageID derives a deterministic OpenCode message id from the
// resource key and delivery id.
func StableMessageID(key, delivery string) string {
	sum := sha256.Sum256([]byte(key + "\x00" + delivery))
	return "msg_" + hex.EncodeToString(sum[:])[:24]
}

// MessageIDForSession derives a stable message id scoped to one session. A
// retry on the same session reuses the id (idempotent), while a recreated
// session gets a fresh id so it does not conflict with durable prompt records
// left behind by the old session.
func MessageIDForSession(key, delivery, sessionID string) string {
	sum := sha256.Sum256([]byte(key + "\x00" + delivery + "\x00" + sessionID))
	return "msg_" + hex.EncodeToString(sum[:])[:24]
}
