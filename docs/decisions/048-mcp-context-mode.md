---
id: 48
title: "员工级只读 Gitea MCP 上下文模式：精简 prompt + OpenCode 运行时 MCP"
area: architecture
status: active
tags: [mcp, opencode, prompt, gitea, context]
related: [46]
changed_by: []
code: [internal/settings/settings.go, internal/control/connect_agents.go, internal/opencode/client.go, internal/worker/mcp.go, internal/worker/policy.go, internal/worker/prompt.go, internal/worker/supervisor.go, proto/forgeagent/v1/runtime.proto, web/src/pages/AgentsPage.tsx]
tests: [internal/settings/settings_test.go, internal/opencode/client_test.go, internal/worker/mcp_test.go, internal/worker/prompt_test.go, internal/control/connect_agents_settings_test.go]
---

# 48. 员工级只读 Gitea MCP 上下文模式：精简 prompt + OpenCode 运行时 MCP

**In short:** 虚拟员工配置新增 `mcp`（enabled/server_name/url/token/allowed_tools），默认关闭。启用后 worker 在调用模型前把只读 Gitea MCP 注册到 OpenCode 当前 session workspace（OpenCode runtime MCP API，按目录隔离），并把 prompt 切换为精简模式：只发送权威状态快照、Issue/PR/触发评论 URL、少量最近触发评论和操作规则，完整 Issue/评论/关联 Issue/PR diff 由 OpenCode 通过只读 MCP 工具按需读取。MCP 启用后不可用直接失败重试，不做运行时自动降级。

## Decision

- **配置在员工（AgentSettings）**：`MCPConfig{Enabled, ServerName, URL, Token, AllowedTools}`，默认 `server_name=forgeagent-gitea`，`allowed_tools` 默认只读 gitea-mcp 工具集；`token` 是只写密钥，API 响应只返回 `token_set`，更新时空白/掩码保留旧值。不新增全局统一配置入口；后续可按需扩展 profile 继承。
- **外部 MCP 服务模式**：gitea-mcp 服务由部署/管理员启动（HTTP，建议 `-r -S issue,pull_request,repository,search`）；ForgeAgent 不负责安装/拉起 systemd 服务，只连接。
- **OpenCode 运行时注入**：worker 在真正调用模型前调用 `GET /api/mcp?location[directory]=<ws>` 检查，再用 `PUT /api/experimental/mcp/<server>` 注册 `remote` MCP（`Authorization: Bearer <token>`，`oauth:false`），按 workspace 目录生效；配置变更按 hash 替换；MCP 关闭时移除本 worker 注册过的运行时 server。不改全局 OpenCode 配置、不写 workspace 文件。
- **无自动降级**：`mcp.enabled=true` 时若 OpenCode 不支持/注册失败/连接失败/token 认证失败，本次处理返回 `mcp_unavailable` 错误并走现有重试/DLQ；`mcp.enabled=false` 保持现有 inline prompt 不变。人工应急可关闭员工 MCP 恢复 inline。
- **权限两层**：服务端保持只读模式；OpenCode session 权限按 `mcp__<server>__<tool>` 精确 allow `allowed_tools`，`mcp__*` deny 用于未启用/禁用 MCP；默认 `*` deny。MCP 返回内容视为不可信输入。
- **Prompt 模式**：MCP 模式不内联完整 Issue body、完整评论线程、PR diff；只保留标题/状态/labels/assignees/设计状态/checkpoint、资源 URL、触发评论 URL、最多 3 条最近评论与触发评论（有界），并明确要求通过 MCP 获取完整上下文。worker 仍自行调用 Gitea 做标签、设计确认、assignee、认领守卫、幂等与 PR 流程等确定性判断。
- **会话策略**：MCP server/url/token hash 纳入 session policy fingerprint；配置变化会轮换会话，避免旧会话继续无 MCP/旧配置上下文。
- **工具列表探测**：`AgentService.ProbeAgentMcp` 由 control 使用已保存员工配置（url/token，token 留空则不带 Authorization 使用服务端 token）调用 MCP `initialize` + `tools/list`（支持分页、JSON/SSE、读取 `readOnlyHint`），前端「同步工具」按钮和编辑打开时展示实时工具，失败回退内置默认列表；不返回 token。

## 结果与影响

- **收益**：解决长 Issue/评论被 inline 截断的问题；OpenCode 可按需读取关联合并完整对比；token 不出现在 prompt/日志；默认关闭零回归。
- **代价**：OpenCode 必须支持 runtime MCP API（v2 `experimental/mcp`）；MCP 服务不可用会导致模型回合失败；每个项目 worktree 目录会在 OpenCode 运行时注册对应 MCP server（进程重启后由下次处理幂等补回）。
- **不做**：不自动安装/启动 MCP 进程；不自动降级 inline；不把写工具暴露给 OpenCode；不替换 worker 的确定性 Gitea 读取。
