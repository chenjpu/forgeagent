---
id: 11
title: "在线模型选择与 Worker 级项目归属"
area: api
status: active
tags: [model, opencode, worker, routing, project, online-config]
related: [5, 8, 9]
changed_by: []
code: [internal/settings/settings.go, internal/opencode/client.go, internal/worker/config.go, internal/worker/supervisor.go, internal/control/backend.go, internal/control/connect.go, cmd/forgeagent-worker/main.go, proto/forgeagent/v1/project.proto, proto/forgeagent/v1/runtime.proto]
tests: [internal/opencode/client_test.go, internal/settings/settings_test.go, internal/worker/config_test.go, internal/worker/supervisor_test.go, internal/control/project_workspace_test.go, internal/control/connect_test.go]
---

# 11. 在线模型选择与 Worker 级项目归属

**In short:** 平台配置新增 `workers[worker_id]`（负责项目列表 + 默认模型），由控制台 Worker 页在线编辑并热生效；项目可保留 `model` 覆盖 worker 默认模型，模型变化会重建会话。

## Decision

背景：控制面已能在线维护全局项目清单，但缺少两个配置能力：(1) 无法在线选择 Agent 使用的模型，只能改 OpenCode agent 默认配置；(2) 多 worker 场景下每个 worker 都会管理全部项目，无法把项目分配给指定 worker。

**归属判断**：模型可用性（provider/model/API Key/agent 默认）和“谁管理哪些项目”本质上属于 worker 维度；项目侧只保留可选的模型偏好覆盖。避免项目侧 `worker_ids` 与 worker 侧配置双事实来源。

- **本地与在线配置边界**：控制面不编辑 `worker.json`，只维护共享 KV 平台文档（项目/规则/发布、`workers[worker_id]` 负责项目与默认模型）；这些属于跨机器可调度的期望态。`worker.json` 保留进程/机器级启动参数（`nats_url`/`kv_prefix`、`state_store`/`state_file`、OpenCode 地址与密码、`workspace_root`、超时/重试、bootstrap 项目与凭据）和 `worker_id`；worker 作为 reconcile 端启动时按 `worker_id` 读取平台文档并热应用。凭据/密钥只走环境变量或本地文件，控制面响应/日志不输出明文。
- **Worker 身份与重启追踪**：worker 的工作目录为启动命令所在目录（cwd）。`worker_id` 显式设置优先；省略时在 cwd 读取或生成 `.forgeagent-worker-id`（0600，首次随机生成 `<hostname>-<12hex>`）并持久化，重启在同一目录启动仍使用同一 id，从而继续匹配平台文档的 `workers[worker_id]`。不再使用 `主机名-pid`（重启即失配并回退为“管理全部项目”）；启动日志打印 `worker_id` 与 `identity_source`。换目录启动会得到新 id，容器/只读目录/多实例应显式固定 `worker_id`（或从持久目录启动）。
- **Worker 在线配置**：`settings.Document.Workers map[workerID]WorkerSettings`，`WorkerSettings{Projects []string, Model string}`，保存在同一个 KV 平台文档（revision CAS + watch，不新增桶/TTL）。`Projects` 为空表示管理全部项目（向后兼容）；非空时 worker 仅校验/订阅/准备列出的项目。`Model` 为该 worker 默认 OpenCode 模型。`settings.NormalizeWorkerID` / `NormalizeWorkerSettings` 校验 worker id、项目 ID（`event.ValidProject` 并去重）与模型格式。
- **控制面 API/UI**：`WorkerService` 新增 `UpdateWorkerSettings(worker_id, settings) returns (settings, revision, updated_at)`（要求 admin 角色），`ListWorkersResponse` 增加 `map<string, WorkerSettings> settings`（viewer 可读）；空配置会删除该 worker 记录。控制台总览页 Worker 表格新增「Worker 配置」列（负责项目标签 + 默认模型）与「编辑配置」弹窗（只读角色隐藏入口，服务端仍强制校验）。
- **Worker 应用语义**：`ApplyPlatform(doc)` 原子应用平台文档——先归一化当前 worker 的 `WorkerSettings`，再按项目列表过滤与校验（被排除的项目不校验/不订阅/不准备工作区），全部通过后一次性替换项目映射与 worker 设置；校验失败不改动现有运行态。`ApplyProjects(projects)` 保留为按当前 worker 设置应用项目列表。项目改派后热加载取消本 worker 订阅（NATS durable consumer 保留），本地工作区目录不删除；心跳 `Worker.projects` 反映实际管理集合。relay/control 忽略 `Workers`，始终看到全部项目（relay 仍需为所有项目路由 webhook）。
- **模型选择**：项目 `settings.Project.Model` 与 proto `Project.model = 21` 为可选覆盖，格式 `<providerID>/<modelID>`（model ID 可含 `/`，例如 `WorkBuddy2API/workbuddy/deepseek-v4.1-flash`）。解析优先级：项目 `model` > worker 在线 `workers[worker_id].model` > `worker.json` 的 `opencode.model` > OpenCode agent 默认模型。控制面/worker 共用 `settings.NormalizeModel`，`opencode.ParseModelRef` 转成 `{providerID, id}` 并在 `POST /api/session` 传 `model`（OpenCode v2 `Model.Ref`）。`session_policy` 指纹包含模型，模型变化在下次触发时自动重建会话。控制台项目表单保留「模型覆盖」输入（control 不连 OpenCode，因此为自由输入而非下拉）。
- **API/兼容**：proto 仅新增字段（`Project.model = 21`、`WorkerSettings`、`ListWorkersResponse.settings = 2`、`UpdateWorkerSettings` RPC），wire 兼容；未配置时行为与之前一致（继承 worker/opencode/agent 模型、所有 worker 管理）。

拒绝的方案：项目侧 `worker_ids` 反向标注（新增/改派 worker 需改所有项目，且与 worker 配置形成双事实来源）；只把模型放在 worker 文件（无法在线热改）；只放项目级模型（异构 worker 可用模型不同）；control 连接 OpenCode 校验模型存在性（跨实例配置不一致，交给 OpenCode 在调用时报错并进入既有重试/DLQ）；把 `Workers` 单独建 KV 桶（同一文档 CAS/watch 已能保证项目和 worker 配置原子一致）。
