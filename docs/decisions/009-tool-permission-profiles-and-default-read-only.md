---
id: 9
title: "工具权限 Profile 与工作区默认只读策略"
area: security
status: amended
tags: [permissions, profile, read_only, read_write, sandbox, opencode, secrets]
related: [8, 7]
changed_by: [11]
code: [internal/settings/settings.go, internal/worker/supervisor.go, internal/worker/config.go, internal/control/backend.go, internal/control/connect.go, internal/worker/prompt.go, proto/forgeagent/v1/project.proto]
tests: [internal/settings/settings_test.go, internal/worker/config_test.go, internal/worker/supervisor_test.go, internal/control/project_workspace_test.go, internal/opencode/client_test.go]
---

# 9. 工具权限 Profile 与工作区默认只读策略

**In short:** 每次会话权限都以显式 `* * deny` 为底，再叠加 `deny_all`/`read_only`/`read_write`/`custom` profile 与显式规则；启用工作区的会话默认只读，只有显式 `read_write` 才开放 `edit`，`shell` 需显式命令白名单。

## Decision

背景：决策 8 引入了项目级原始权限规则，但还存在三个缺口（issue #7）：默认仍是 deny-all 而不是“工作区默认只读”；没有只读/读写 profile 与冲突校验，用户只写一条 `allow` 时还可能被 OpenCode 默认 allow-all 策略放大；配置更新热生效与空回复等边界缺少测试。

- **统一底座**：`sessionPermissions` 生成的规则永远以 `{action:"*", resource:"*", effect:"deny"}` 开头，再追加 profile 预设，再按顺序追加项目/worker 显式 `permissions`（OpenCode 最后匹配生效）。显式规则只写 `allow` 也不会继承 OpenCode 默认 allow-all。
- **Profile**：
  - `deny_all`：仅底座，不允许任何显式 `allow` 规则（校验拒绝）。
  - `read_only`：底座 + `read`/`glob`/`grep` 允许；校验拒绝显式 `allow` `shell`/`edit`/`write`/`patch`/`execute`/`subagent`（防止通过 subagent 独立权限逃逸）；允许显式 `deny` 进一步收窄（如 `read *.env deny`）。
  - `read_write`：在 `read_only` 基础上额外允许 `edit`（覆盖 edit/write/patch）；`shell` 仍需在显式规则里按命令白名单 `allow`（如 `git status *`、`git diff *`），不放开无限制 shell。
  - `custom`：仅底座 + 显式规则，用于完全自定义路径/命令白名单。
  - 空 profile 语义：`tool_profile` 与 `permissions` 都为空时自动选择——启用工作区默认 `read_only`，未启用工作区保持 `deny_all`；只配了 `permissions`（兼容决策 8 的旧配置）按底座 + 显式规则（等价 custom）处理。
- **优先级**：项目只要配置了 `tool_profile` 或 `permissions`，就整体覆盖 worker 的 `opencode.tool_profile`/`opencode.permissions`；否则继承 worker 配置；两者都未配置走自动默认。控制面与 worker 共用 `settings.NormalizeToolPolicy`，保证 profile 名称、effect、profile 与显式规则冲突校验一致。
- **工作区边界**：保持决策 8 的规则——启用工作区且未显式配置 `external_directory` 规则时追加 `external_directory: * deny`；显式 `external_directory` allow 作为白名单生效。工作区 git 凭据仍只注入 git 子进程环境；会话创建请求、metadata 与 prompt 均不包含 token（新增测试断言）。
- **回复有效性**：延续 tool-call 泄漏检测与最多 2 次纯文本修正；补充空/空白 assistant 回复测试——直接返回错误、不写 Gitea 评论、保留 pending 等待重试。
- **API/前端**：proto `Project` 新增 `tool_profile = 19`（additive，wire 兼容）；JSON 配置与平台文档同步；控制台项目表单用下拉选择 profile（admin 角色限制沿用 `PutProject` 服务端校验）。
- **配置热生效**：修改 profile/规则后下一次触发通过 `session_policy` 指纹重建会话（新增 read_only → read_write + shell 白名单的测试覆盖）。

拒绝的方案：默认 `read_write`（提示注入可直接改仓库/执行 shell）；继续依赖 OpenCode 默认 allow-all 兜底（只写一条 allow 会意外放开全部工具）；在 `read_only` 下允许显式子规则放行 shell/subagent（profile 名不副实且可逃逸）；把 shell 白名单写成代码内置固定命令表（不同语言/仓库工具链差异太大，显式规则更可控）。
