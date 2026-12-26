---
id: 11
title: "在线模型选择与项目 Worker 归属"
area: api
status: active
tags: [model, opencode, worker, routing, project, online-config]
related: [5, 8, 9]
changed_by: []
code: [internal/settings/settings.go, internal/opencode/client.go, internal/worker/config.go, internal/worker/supervisor.go, internal/control/backend.go, internal/control/connect.go, proto/forgeagent/v1/project.proto]
tests: [internal/opencode/client_test.go, internal/settings/settings_test.go, internal/worker/config_test.go, internal/worker/supervisor_test.go, internal/control/project_workspace_test.go]
---

# 11. 在线模型选择与项目 Worker 归属

**In short:** 项目新增在线可配的 `model`（`providerID/modelID`，覆盖 worker 默认 `opencode.model`）和 `worker_ids`（限定管理该项目的 worker，空表示全部）；模型变化会重建会话，worker 只订阅/准备分配给自己的项目。

## Decision

背景：控制面已能在线维护全局项目清单，但缺少两个配置能力：(1) 无法在线选择 Agent 使用的模型，只能改 OpenCode agent 默认配置；(2) 多 worker 场景下每个 worker 都会管理全部项目，无法在线把项目分配给指定 worker。

- **模型选择**：`settings.Project.Model` 与 proto `Project.model = 21` 为在线可配字符串，格式 `<providerID>/<modelID>`（model ID 可含 `/`，例如 `WorkBuddy2API/workbuddy/deepseek-v4.1-flash`）；worker 级 `opencode.model` 为文件配置默认值；解析优先级 项目 `model` > worker `opencode.model` > OpenCode agent 默认模型。控制面/worker 共用 `settings.NormalizeModel` 校验（拒绝空 provider/id、空白与控制字符），`opencode.ParseModelRef` 转成 `{providerID, id}` 并在 `POST /api/session` 传 `model`（OpenCode v2 `Model.Ref`）。`session_policy` 指纹纳入模型，模型变更在下次触发时自动重建会话。控制台项目表单提供「模型覆盖」输入（不依赖 control 连接 OpenCode，因此为自由输入而非下拉）。
- **项目 Worker 归属**：`settings.Project.WorkerIDs` 与 proto `Project.worker_ids = 22` 列出负责该项目的 worker_id；空列表表示所有 worker 管理（向后兼容）。worker 在 `NewSupervisor`（bootstrap 配置）与 `ApplyProjects`（KV 平台配置热更新）都用 `settings.WorkerManagesProject(cfg.WorkerID, p)` 过滤：只校验/订阅/准备工作区属于本 worker 的项目，心跳 summary 与 `projectIDs()` 也只包含这些项目；被移除或改派给其他 worker 的项目会取消订阅（远端 durable consumer 保留），本地工作区目录不删除。relay/control 忽略 `worker_ids`，始终看到全部项目（relay 仍需为所有项目路由 webhook）。控制台项目表单提供逗号分隔的「负责 Worker」输入。
- **API/兼容**：proto 仅新增字段（`model = 21`、`worker_ids = 22`）保持 wire 兼容；JSON 平台文档新增同名字段；未配置时行为与之前一致（继承 worker/agent 模型、所有 worker 管理）。worker 心跳 `Worker.projects` 自然反映当前 worker 实际管理的项目，可用于控制台核对分配。
- **拒绝的方案**：把模型配置放到 worker 全局而不支持项目级（不同仓库/任务无法区分）；在 control 直接维护 OpenCode 模型列表并强校验存在性（control 不连 OpenCode，跨实例配置不一致；交给 OpenCode 在发 prompt 报错并按既有重试/DLQ 暴露）；把 `worker_ids` 做成 worker 侧白名单文件（无法在线热改）；按 worker 拆分 NATS consumer 路由（当前需求只是项目归属过滤，保留同 durable consumer 竞争语义）。
