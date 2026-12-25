---
id: 6
title: "项目工作区与 Agent Runtime 适配器作为演进边界"
area: architecture
status: amended
tags: [workspace, workdir, clone, runtime, adapter, codex, opencode, permissions]
related: [1, 2]
changed_by: [8]
code: [internal/worker/config.go, internal/worker/supervisor.go, internal/opencode/client.go]
tests: [internal/worker/config_test.go, internal/worker/supervisor_test.go]
---

# 6. 项目工作区与 Agent Runtime 适配器作为演进边界

**In short:** 每个项目对应独立工作区与运行时配置；当前内置 Gitea Forge + OpenCode runtime，后续通过工作区管理和 AgentRuntime/Forge 适配器扩展 Codex 等任意 Code Agent，而不把 OpenCode 细节扩散到 relay/control。

## Decision

- 工作区按项目隔离：目标形态为 worker 全局 `workspace_root` + 项目可选 `workdir` 覆盖；启动/热加载时缺失自动 clone、存在则 fetch，凭据不入 remote URL/日志；单项目失败不影响其他项目。
- OpenCode 会话应使用项目工作区作为 `location.directory`；工具权限由策略控制（只读 read/grep/glob 或读写 edit/shell），会话级 deny-all 不得与显式配置矛盾。
- 当前 OpenCode 客户端与 supervisor 作为第一个 runtime 实现；演进时将 runtime 抽象为明确的 AgentRuntime 接口（Create/RunTurn/Delete），会话状态存 runtime 类型 + 不透明会话引用；Forge 适配器同理。
- 多 runtime 混部优先按项目固定 runtime + 独立 worker 部署；需要共享消费时再按 runtime 拆分 consumer 路由。

拒绝的方案：把 OpenCode/DeepSeek 细节硬编码进 relay/control 或事件模型；所有仓库共享一个工作目录；模型工具权限无治理直接放开。
