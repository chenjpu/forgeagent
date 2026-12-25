---
id: 8
title: "项目工作区 clone/fetch 与会话级工具权限"
area: security
status: amended
tags: [workspace, workdir, clone, git, opencode, permissions, session, credential]
related: [6, 4]
changed_by: [9, 10]
code: [internal/worker/workspace.go, internal/worker/config.go, internal/worker/supervisor.go, internal/worker/prompt.go, internal/opencode/client.go, internal/settings/settings.go, internal/control/backend.go, internal/control/connect.go, proto/forgeagent/v1/project.proto]
tests: [internal/worker/workspace_test.go, internal/worker/config_test.go, internal/worker/supervisor_test.go, internal/opencode/client_test.go, internal/settings/settings_test.go, internal/control/project_workspace_test.go]
---

# 8. 项目工作区 clone/fetch 与会话级工具权限

**In short:** worker 配置 `workspace_root` 后按项目自动 clone/fetch git 工作区并把 OpenCode 会话固定在 `location.directory`；工具权限按“项目 > worker 默认 > deny-all”解析，凭据只经 git 子进程环境变量注入，策略变化自动重建会话。

## Decision

背景：决策 6 规划了项目工作区与项目级工具权限，但此前 worker 只用全局 `opencode.permissions`（默认 deny-all），OpenCode 会话落在服务端默认目录，agent 无法读取仓库；打通 Gitea + OpenCode 链路需要真实的项目检出和受控工具权限。

- **工作区解析**：worker 配置可选 `workspace_root`（为空时行为不变，不 clone、不传 `location`）。项目目录：绝对 `workdir` 原样使用；否则 `workspace_root/<workdir 或 project id>`。相对 `workdir` 必须是子目录（拒绝 `.`/`..` 逃逸）且要求设置 `workspace_root`。
- **准备时机**：启动与平台配置热加载时按项目异步刷新（缺失 clone、已存在 `git fetch --prune origin`）；事件触发时再按需 `Ensure`（失败会在下一次 handle 重试）。项目间互不阻塞，单项目失败只记录日志并影响自身；clone 先写入同目录临时目录再原子 rename，非空且非 git 的目录直接报错，不覆盖用户数据；只 fetch，不 reset 工作区本地修改。
- **凭据隔离**：Git 认证明文不进入 remote URL、命令行参数或日志。bot token 经子进程环境 `GIT_CONFIG_COUNT/KEY_0/VALUE_0` 注入 `http.extraHeader: Authorization: Basic base64(user:token)`，同时设置 `GIT_TERMINAL_PROMPT=0`；错误输出对 token 与 Base64 凭据脱敏。
- **OpenCode 会话**：`CreateSessionWithOptions` 传 `location: {directory: <项目工作区绝对路径>}`；`LatestAssistantText` 固定 `limit=20&order=desc&type=assistant`。启用工作区时 prompt 告知工作区路径并把 Issue/PR 内容视为不可信输入；未启用时保留“不得使用工具”的旧约束。
- **工具权限**：优先级 项目 `permissions` > worker `opencode.permissions` > 默认 deny-all。规则保序（OpenCode 最后匹配生效），只允许 `allow`/`deny`，拒绝 `ask`（无人值守 worker 无法应答审批）。启用工作区且使用显式规则时，若未显式配置 `external_directory` 则追加 `external_directory: * deny`，把读写限制在工作区（防止提示注入读取本机凭据）；需要外部目录时必须显式写 `external_directory` 规则。
- **策略变更**：资源状态新增 `session_policy`（agent + 工作区目录 + 有效权限的 SHA-256 指纹）。下次触发时若指纹变化则丢弃旧会话并在新工作区/新权限下重建 fresh 会话；其余状态（评论游标等）不变。不改变任何 KV TTL 或事件流语义。
- **API 契约**：`Project` 新增 `workdir = 17` 与 `permissions = 18`（新增字段，wire 兼容）；JSON 配置与平台文档同步支持；控制面/worker 共用 `settings.NormalizePermissions` 与 `settings.ValidateWorkdir` 校验，前端项目编辑表单可维护这两项。

拒绝的方案：把 token 写入 remote URL 或 `.git/config`（落盘/日志泄露）；所有项目共享一个目录（会话互相污染）；每次启动 reset 工作区（破坏 agent 未提交修改）；显式权限之外保留 OpenCode 默认 allow-all（提示注入可读写用户目录/凭据）；让 `ask` 规则进入无人值守会话（只能等超时）。
