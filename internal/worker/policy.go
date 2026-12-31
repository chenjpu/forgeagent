package worker

import (
	"strings"

	"github.com/chenjpu/forgeagent/internal/opencode"
	"github.com/chenjpu/forgeagent/internal/settings"
)

// effectiveToolPolicy returns the project's explicit tool policy when it has
// one, otherwise the worker-level default policy. A project with either a
// tool_profile or permissions overrides the worker configuration as a unit.
func effectiveToolPolicy(projectProfile string, projectRules []settings.PermissionRule, globalProfile string, globalRules []settings.PermissionRule) (string, []settings.PermissionRule) {
	if projectProfile != "" || len(projectRules) > 0 {
		return projectProfile, projectRules
	}
	return globalProfile, globalRules
}

// buildSessionPermissions composes the ordered OpenCode permission list:
// an explicit deny-all base, the tool profile preset, explicit rules (last
// match wins), and a workspace external_directory deny when no explicit
// external_directory rules were configured.
func buildSessionPermissions(profile string, explicit []settings.PermissionRule, wsDir string) []opencode.PermissionRule {
	return buildSessionPermissionsWithMCP(profile, explicit, wsDir, nil)
}

func buildSessionPermissionsWithMCP(profile string, explicit []settings.PermissionRule, wsDir string, mcp *settings.MCPConfig) []opencode.PermissionRule {
	profile = strings.ToLower(strings.TrimSpace(profile))
	if profile == "" && len(explicit) == 0 {
		if wsDir != "" {
			profile = settings.ToolProfileReadOnly
		} else {
			profile = settings.ToolProfileDenyAll
		}
	}
	rules := []opencode.PermissionRule{{Action: "*", Resource: "*", Effect: "deny"}}
	allowAll := func(action string) {
		rules = append(rules, opencode.PermissionRule{Action: action, Resource: "*", Effect: "allow"})
	}
	switch profile {
	case settings.ToolProfileReadOnly:
		allowAll("read")
		allowAll("glob")
		allowAll("grep")
	case settings.ToolProfileReadWrite:
		allowAll("read")
		allowAll("glob")
		allowAll("grep")
		allowAll("edit")
	case settings.ToolProfileDenyAll, settings.ToolProfileCustom, "":
		// deny_all/custom/legacy-raw rely only on the explicit rules below.
	}
	if mcp != nil && mcp.Enabled {
		for _, tool := range mcp.AllowedTools {
			tool = strings.TrimSpace(tool)
			if tool == "" {
				continue
			}
			rules = append(rules, opencode.PermissionRule{
				Action: mcp.ServerName + "_" + tool, Resource: "*", Effect: "allow",
			})
		}
	}
	hasExternal := false
	for _, r := range explicit {
		if strings.EqualFold(r.Action, "external_directory") {
			hasExternal = true
		}
		rules = append(rules, opencode.PermissionRule{Action: r.Action, Resource: r.Resource, Effect: r.Effect})
	}
	if mcp != nil && !mcp.Enabled {
		// Explicitly deny MCP tools when the employee config has MCP disabled,
		// even if a custom allow rule tries to grant them. Cover both the
		// direct <server>_<tool> names and legacy/codemode mcp__ names.
		serverName := strings.TrimSpace(mcp.ServerName)
		if serverName != "" {
			rules = append(rules, opencode.PermissionRule{Action: serverName + "_*", Resource: "*", Effect: "deny"})
		}
		rules = append(rules, opencode.PermissionRule{Action: "mcp__*", Resource: "*", Effect: "deny"})
	}
	if wsDir != "" && !hasExternal {
		rules = append(rules, opencode.PermissionRule{Action: "external_directory", Resource: "*", Effect: "deny"})
	}
	return rules
}

// permissionsAllow evaluates ordered rules (last match wins) for a concrete
// action/resource using OpenCode's whole-value wildcard semantics.
func permissionsAllow(rules []opencode.PermissionRule, action, resource string) bool {
	allowed := false
	for _, r := range rules {
		if matchWildcard(r.Action, action) && matchWildcard(r.Resource, resource) {
			allowed = r.Effect == "allow"
		}
	}
	return allowed
}

// matchWildcard matches pattern against value case-insensitively; '*' matches
// zero or more characters (including '/') and '?' matches one character.
func matchWildcard(pattern, value string) bool {
	p := []rune(strings.ToLower(pattern))
	v := []rune(strings.ToLower(value))
	pi, vi := 0, 0
	star, match := -1, 0
	for vi < len(v) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == v[vi]):
			pi++
			vi++
		case pi < len(p) && p[pi] == '*':
			star = pi
			match = vi
			pi++
		case star != -1:
			pi = star + 1
			match++
			vi = match
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
