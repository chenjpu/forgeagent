package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/settings"
)

// currentMCPConfig returns a copy of the employee-level MCP configuration.
// Nil means MCP is not configured.
func (s *Supervisor) currentMCPConfig() *settings.MCPConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	raw := s.workerSettings.MCP
	if raw == nil {
		return nil
	}
	out := *raw
	out.AllowedTools = append([]string(nil), raw.AllowedTools...)
	return &out
}

func mcpPolicyKey(cfg *settings.MCPConfig) string {
	if cfg == nil || !cfg.Enabled {
		return ""
	}
	return cfg.ServerName + "|" + mcpConfigHash(cfg)
}

func mcpConfigHash(cfg *settings.MCPConfig) string {
	tools := append([]string(nil), cfg.AllowedTools...)
	sort.Strings(tools)
	raw := cfg.ServerName + "\x00" + cfg.URL + "\x00" + cfg.Token + "\x00" + strings.Join(tools, "\x1f")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:16])
}

func redactMCPError(msg, token string) string {
	if token == "" {
		return msg
	}
	return strings.ReplaceAll(msg, token, "***")
}

// clearAppliedMCP removes a runtime MCP server previously registered by this
// worker when MCP is disabled or removed. Failures are logged but do not block
// a normal turn because disable also revokes MCP tool permissions.
func (s *Supervisor) clearAppliedMCP(ctx context.Context, wsDir string, cfg *settings.MCPConfig) {
	wsDir = strings.TrimSpace(wsDir)
	if wsDir == "" {
		return
	}
	if abs, err := filepath.Abs(wsDir); err == nil {
		wsDir = abs
	}
	s.mcpMu.Lock()
	entry := s.mcpApplied[wsDir]
	s.mcpMu.Unlock()
	if entry == "" {
		// This worker did not register a runtime server for the workspace; the
		// runtime set is scoped to the OpenCode process and may have restarted.
		return
	}
	serverName, _, _ := strings.Cut(entry, "\x00")
	if serverName == "" && cfg != nil {
		serverName = strings.TrimSpace(cfg.ServerName)
	}
	if serverName == "" {
		serverName = settings.DefaultMCPServerName
	}
	if err := s.oc.RemoveMCPServer(ctx, serverName, wsDir); err != nil && !opencode.IsNotFound(err) {
		s.logf("worker: remove runtime mcp server failed key=%s server=%s error=%s", wsDir, serverName, redactMCPError(err.Error(), ""))
		return
	}
	s.mcpMu.Lock()
	delete(s.mcpApplied, wsDir)
	s.mcpMu.Unlock()
}

// ensureMCP idempotently registers the employee's read-only remote MCP server
// on the OpenCode runtime for the session workspace. It returns an error when
// MCP is enabled but cannot become connected; there is no implicit inline
// fallback in MCP mode.
func (s *Supervisor) ensureMCP(ctx context.Context, wsDir string, cfg *settings.MCPConfig) error {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	wsDir = strings.TrimSpace(wsDir)
	if wsDir == "" {
		return errors.New("mcp enabled requires a workspace directory")
	}
	if abs, err := filepath.Abs(wsDir); err == nil {
		wsDir = abs
	}
	hash := mcpConfigHash(cfg)
	appliedEntry := cfg.ServerName + "\x00" + hash

	s.mcpMu.Lock()
	applied := s.mcpApplied[wsDir]
	s.mcpMu.Unlock()
	status, found, err := s.mcpServerStatus(ctx, cfg.ServerName, wsDir)
	if err != nil {
		return fmt.Errorf("list opencode mcp servers: %w", err)
	}
	if found && status.Status == "connected" && applied == appliedEntry {
		return nil
	}

	remote := opencode.MCPRemoteConfig{
		Type:     "remote",
		URL:      cfg.URL,
		OAuth:    false,
		Codemode: false,
	}
	if strings.TrimSpace(cfg.Token) != "" {
		remote.Headers = map[string]string{"Authorization": "Bearer " + strings.TrimSpace(cfg.Token)}
	}
	if err := s.oc.UpsertMCPServer(ctx, cfg.ServerName, wsDir, remote); err != nil {
		return fmt.Errorf("register opencode mcp server %q: %s", cfg.ServerName, redactMCPError(err.Error(), cfg.Token))
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		status, found, err := s.mcpServerStatus(ctx, cfg.ServerName, wsDir)
		if err != nil {
			return fmt.Errorf("check opencode mcp server %q: %w", cfg.ServerName, err)
		}
		if found {
			switch status.Status {
			case "connected":
				s.mcpMu.Lock()
				if s.mcpApplied == nil {
					s.mcpApplied = make(map[string]string)
				}
				s.mcpApplied[wsDir] = appliedEntry
				s.mcpMu.Unlock()
				s.logf("worker: mcp server connected server=%s url=%s workspace=%s tools=%d", cfg.ServerName, cfg.URL, wsDir, len(cfg.AllowedTools))
				return nil
			case "failed":
				return fmt.Errorf("opencode mcp server %q failed: %s", cfg.ServerName, redactMCPError(strings.TrimSpace(status.Error), cfg.Token))
			case "needs_auth":
				return fmt.Errorf("opencode mcp server %q needs authentication", cfg.ServerName)
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	state := "missing"
	if found {
		state = status.Status
	}
	return fmt.Errorf("opencode mcp server %q not connected (status=%s)", cfg.ServerName, state)
}

func (s *Supervisor) mcpServerStatus(ctx context.Context, name, wsDir string) (opencode.MCPServerStatus, bool, error) {
	servers, err := s.oc.ListMCPServers(ctx, wsDir)
	if err != nil {
		return opencode.MCPServerStatus{}, false, err
	}
	for _, server := range servers {
		if strings.EqualFold(server.Name, name) {
			return server, true, nil
		}
	}
	return opencode.MCPServerStatus{}, false, nil
}
