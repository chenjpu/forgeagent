package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/internal/auth"
	"github.com/chenjpu/forgeagent/internal/settings"
)

type mcpProbeTool struct {
	Name        string
	Description string
	ReadOnly    bool
}

// ProbeAgentMcp probes the saved MCP endpoint with the current employee
// configuration and returns the live tools/list catalog. It is admin-only and
// never returns the stored token.
func (h *connectService) ProbeAgentMcp(ctx context.Context, req *v1.ProbeAgentMcpRequest) (*v1.ProbeAgentMcpResponse, error) {
	if _, err := requireRole(ctx, auth.RoleAdmin); err != nil {
		return nil, err
	}
	workerID, err := settings.NormalizeWorkerID(req.GetWorkerId())
	if err != nil {
		return nil, connectErr(connect.CodeInvalidArgument, "invalid worker_id")
	}
	if _, found, err := h.s.backend.GetAgent(workerID); err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load agent")
	} else if !found {
		return nil, connectErr(connect.CodeNotFound, "agent not found")
	}
	doc, _, err := h.s.loadDoc()
	if err != nil {
		return nil, connectErr(connect.CodeUnavailable, "failed to load platform config")
	}
	ws := normalizedAgentSettings(doc, workerID)
	if ws.MCP == nil || strings.TrimSpace(ws.MCP.URL) == "" {
		return nil, connectErr(connect.CodeInvalidArgument, "mcp url is not configured for this agent")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tools, err := probeMCPTools(probeCtx, ws.MCP.URL, ws.MCP.Token)
	if err != nil {
		h.s.logf("control: probe agent mcp failed worker=%s error=%s", workerID, redactSecretText(err.Error(), ws.MCP.Token))
		return nil, connectErr(connect.CodeUnavailable, "failed to probe MCP tools: "+truncateText(redactSecretText(err.Error(), ws.MCP.Token), 200))
	}
	resp := &v1.ProbeAgentMcpResponse{
		ServerName:  ws.MCP.ServerName,
		Url:         ws.MCP.URL,
		RefreshedAt: time.Now().UTC().Format(time.RFC3339),
	}
	for _, tool := range tools {
		resp.Tools = append(resp.Tools, &v1.McpTool{Name: tool.Name, Description: tool.Description, ReadOnly: tool.ReadOnly})
	}
	return resp, nil
}

func redactSecretText(msg, secret string) string {
	if strings.TrimSpace(secret) == "" {
		return msg
	}
	return strings.ReplaceAll(msg, secret, "***")
}

func truncateText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	return string(r[:max]) + "…"
}

func probeMCPTools(ctx context.Context, endpoint, token string) ([]mcpProbeTool, error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("invalid MCP URL")
	}
	hc := &http.Client{Timeout: 12 * time.Second}
	initBody := map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "forgeagent", "version": "1.0"},
		},
	}
	raw, headers, err := postMCPRPC(ctx, hc, u.String(), token, "", "", initBody)
	if err != nil {
		return nil, fmt.Errorf("initialize: %w", err)
	}
	sessionID := strings.TrimSpace(headers.Get("Mcp-Session-Id"))
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(raw, &initResult); err != nil {
		return nil, fmt.Errorf("initialize result: %w", err)
	}
	protocolVersion := strings.TrimSpace(initResult.ProtocolVersion)
	if protocolVersion == "" {
		protocolVersion = "2025-11-25"
	}

	var out []mcpProbeTool
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		body := map[string]any{
			"jsonrpc": "2.0", "id": page + 2, "method": "tools/list", "params": params,
		}
		raw, _, err := postMCPRPC(ctx, hc, u.String(), token, protocolVersion, sessionID, body)
		if err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		var listResult struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Annotations *struct {
					ReadOnlyHint bool `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &listResult); err != nil {
			return nil, fmt.Errorf("tools/list result: %w", err)
		}
		for _, tool := range listResult.Tools {
			name := strings.TrimSpace(tool.Name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			desc := strings.Join(strings.Fields(strings.TrimSpace(tool.Description)), " ")
			if r := []rune(desc); len(r) > 500 {
				desc = string(r[:500]) + "…"
			}
			out = append(out, mcpProbeTool{
				Name: name, Description: desc,
				ReadOnly: tool.Annotations != nil && tool.Annotations.ReadOnlyHint,
			})
		}
		cursor = strings.TrimSpace(listResult.NextCursor)
		if cursor == "" {
			break
		}
	}
	return out, nil
}

func postMCPRPC(ctx context.Context, hc *http.Client, endpoint, token, protocolVersion, sessionID string, payload map[string]any) (json.RawMessage, http.Header, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", "ForgeAgent-MCP-Probe/1.0")
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	if strings.TrimSpace(protocolVersion) != "" {
		req.Header.Set("Mcp-Protocol-Version", protocolVersion)
	}
	if strings.TrimSpace(sessionID) != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.Header, fmt.Errorf("MCP HTTP %d", resp.StatusCode)
	}
	payloadBytes := extractMCPPayload(body, resp.Header.Get("Content-Type"))
	if len(bytes.TrimSpace(payloadBytes)) == 0 {
		return nil, resp.Header, errors.New("empty MCP response")
	}
	var envelope struct {
		JSONRPC string          `json:"jsonrpc"`
		Result  json.RawMessage `json:"result"`
		Error   *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payloadBytes, &envelope); err != nil {
		return nil, resp.Header, fmt.Errorf("decode MCP response: %w", err)
	}
	if envelope.Error != nil {
		return nil, resp.Header, fmt.Errorf("MCP JSON-RPC error %d: %s", envelope.Error.Code, truncateText(envelope.Error.Message, 200))
	}
	if len(envelope.Result) == 0 {
		return nil, resp.Header, errors.New("MCP response missing result")
	}
	return envelope.Result, resp.Header, nil
}

func extractMCPPayload(body []byte, contentType string) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") || bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte("data:")) {
		var data []string
		for _, line := range strings.Split(string(trimmed), "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if len(data) > 0 {
			return []byte(strings.Join(data, ""))
		}
	}
	return trimmed
}
