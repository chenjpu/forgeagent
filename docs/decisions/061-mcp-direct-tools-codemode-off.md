---
id: 61
title: "OpenCode MCP 直接工具模式：关闭 codemode 并按 <server>_<tool> 授权"
area: architecture
status: active
tags: [worker, opencode, mcp, permissions]
related: [48]
changed_by: []
code: [internal/opencode/client.go, internal/worker/mcp.go, internal/worker/policy.go]
tests: [internal/opencode/client_test.go, internal/worker/mcp_test.go]
---

# 61. OpenCode MCP 直接工具模式：关闭 codemode 并按 `<server>_<tool>` 授权

**In short:** OpenCode 2.7 的运行时 MCP 默认启用 codemode，将 MCP 工具折叠进 `execute` 目录，并按旧假设的 `mcp__<server>__<tool>` 权限动作过滤，导致 ForgeAgent 的 `allowed_tools` 白名单无法直接授予 MCP 工具（模型看不到 Actions 等工具，且重连后缓存旧工具列表）。改为在注册运行时 MCP server 时显式发送 `codemode: false`，OpenCode 会直接暴露 `<server>_<tool>` 工具定义；ForgeAgent 权限规则改为精确 allow `<server>_<tool>`（仍从 `allowed_tools` 白名单生成），关闭 MCP 时同时 deny `<server>_*` 与 `mcp__*`。同时将 `allowed_tools` 纳入 MCP 配置 hash，白名单/工具同步变更会强制重新注册 OpenCode MCP server，避免继续使用旧工具目录。

## Decision

- OpenCode 运行时 MCP 注册固定 `codemode: false`；MCP 工具作为独立工具暴露，名称 `<server>_<tool>`（例如 `forgeagent-gitea_actions_run_read`）。
- session 权限继续以 deny-all 为底，从员工 `mcp.allowed_tools` 逐项 allow `<server>_<tool>`；未列入白名单的工具（包括服务端移除 `-r` 后暴露的写工具）保持拒绝。
- 员工配置关闭 MCP 时追加 deny `<server>_*` 和 `mcp__*`，防止全局/历史配置泄露 MCP 工具。
- `mcpConfigHash` 纳入排序后的 `allowed_tools`；白名单同步/修改或 token/url 变化时，`ensureMCP` 重新 PUT 运行时 server，刷新 OpenCode 侧工具目录。
- MCP 上下文提示与只读数据边界不变：工具结果仍视为不可信数据；写工具由白名单与权限双层拒绝。

## Consequences

- `actions_run_read` 等新增工具可在新会话直接调用，不需要额外允许 `execute` codemode。
- 重启 worker 或更新/同步工具白名单后会重新注册 MCP server，修复外部 gitea-mcp 重启后 OpenCode 缓存旧工具列表的问题。
- gitea-mcp 服务端即使未启用 `-r`/`-S`，实际可调用工具仍由 ForgeAgent `allowed_tools` 白名单限制。
