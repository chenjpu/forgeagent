---
id: 13
title: "Agent 集中配置、能力角色与 Gitea 权限交集"
area: security
status: active
tags: [agent, worker, role, settings, rbac, permissions]
related: [4, 10, 11, 12]
changed_by: []
code: [proto/forgeagent/v1/runtime.proto, internal/settings/settings.go, internal/gitea/client.go, internal/control/connect_agents.go, internal/control/connect.go, internal/worker/supervisor.go, web/src/pages/AgentsPage.tsx, web/src/pages/OverviewPage.tsx, web/src/lib/i18n.ts]
tests: [internal/settings/settings_test.go, internal/gitea/gitea_test.go, internal/control/connect_agents_settings_test.go, internal/worker/supervisor_test.go]
---

# 13. Agent 集中配置、能力角色与 Gitea 权限交集

**In short:** 数字员工的负责项目、默认模型与能力角色统一在 `AgentService`（Agent 创建/编辑）维护；worker 本地不再配置这些字段；角色映射到现有 `tool_profile`/`permissions`/`publish`，并在保存时校验项目 bot token 的 Gitea 实际权限，同一项目上的 worker 角色必须一致。

## Decision

背景：阶段 A 引入了 Agent 注册表与一次性 token，但负责项目与默认模型仍在平台配置文档的 `workers` map（总览页编辑），角色能力也尚未建模。为了让“数字员工”成为唯一的配置实体，并避免 worker 本地配置与平台配置漂移，需要把行为配置收敛到 Agent，同时保证能力角色不是展示标签。

- **Agent 为唯一维护入口**：新增 proto `AgentSettings{projects, model, role}`，`Agent.settings = 10`、`CreateAgentRequest.settings = 3`，并新增 `UpdateAgent` RPC。Agent 创建/编辑时校验项目 ID 存在，并将规范化后的设置投影到平台配置 `Document.Workers[worker_id]` 供 worker 通过 `WatchPlatformConfig` 热加载；`DeleteAgent` 同步移除该投影。worker.json 只保留机器级信息（`control_url`、`worker_id`、token env、OpenCode/工作区/重试等），不再需要维护项目/模型/角色；总览页移除 Worker 配置编辑入口，仅展示当前配置。
- **能力角色**：首期 `viewer`（只读、不发布）与 `committer`（可 edit 并发布分支/PR，永不自动合并）；`editor` 在常量和 proto 语义中预留，但当前配置校验会拒绝。空角色默认 `viewer`（最小权限），禁用/重启用会重新校验一致性。
- **映射到现有策略字段**：`settings.ApplyAgentRole` 在 worker 应用平台配置时把角色映射到已有 `Project.tool_profile` / `permissions` / `publish`：`viewer` → `read_only`、移除会绕过只读限制的显式 allow 规则、关闭 publish；`committer` → `read_write`、开启 publish（保留项目显式 deny 规则与分支前缀等配置）。因此不需要新的一套权限系统，且角色的能力上限不会被项目旧配置绕过。
- **Gitea token 实际权限交集**：Agent 保存/启用时，对每个负责项目解析项目 bot 凭据并调用 Gitea `GET /api/v1/repos/{owner}/{repo}` 的 `permissions`：`viewer` 需要 `pull`，`committer` 需要 `push` 且 `pull`，否则以 `failed_precondition` 拒绝保存；角色是能力上限，所以即使 token 有 push，`viewer` 仍保持只读且不发布。Gitea 不可达或凭据不可用返回明确错误 `code`，不回显 token/驱动原文，日志不记录凭据。首期沿用项目级单一 bot token，每 worker 独立 Gitea 凭据留待后续。
- **同项目角色一致性**：同一项目上的多个启用 Agent 共享 durable consumer，必须使用相同角色；Agent 创建、编辑以及重新启用时检查所有启用 Agent 的管理项目交集，冲突返回 `failed_precondition`（包含冲突项目/worker/角色，但不含 token）。禁用 Agent 不参与冲突检查，但重新启用会重新校验。负责项目留空表示全部项目，因此与所有启用 Agent 的管理范围相交。
- **兼容与生成物**：`WorkerSettings` 保留并新增 `role = 3`，`WorkerService.UpdateWorkerSettings` 作为旧接口保留兼容（不复用于新控制台）；运行期仍由平台文档 `workers` 投影下发。proto 改动全部 additive/wire 兼容，`gen/` 与 `web/src/gen/` 由 `buf generate` 提交。模型优先级保持 项目 `model` > Agent `model` > 本地 `opencode.model` fallback > OpenCode agent 默认。

拒绝的方案：在 worker.json 和平台配置里重复维护项目/模型/角色（配置漂移且容易越权）；只把角色当 UI 标签而不改会话权限/publish（无法真正限制能力）；只校验角色名不校验 Gitea token 权限（会出现“committer 实际推不上去”或 Viewer 持写权限的假权限）；允许同项目不同角色 worker 共存（共享 consumer 时同一事件可能被不同权限的 worker 处理，行为不可预测）；首期就引入每 worker 独立 Gitea 凭据（超出当前 token 管理范围）。
