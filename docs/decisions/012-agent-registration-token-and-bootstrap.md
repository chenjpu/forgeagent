---
id: 12
title: "Worker 注册表、一次性 token 与在线 Bootstrap"
area: security
status: active
tags: [agent, worker, token, bootstrap, auth, registration]
related: [4, 5, 7, 11]
changed_by: []
code: [proto/forgeagent/v1/runtime.proto, internal/state/kv.go, internal/state/agents.go, internal/control/backend.go, internal/control/connect.go, internal/control/connect_agents.go, internal/control/auth.go, internal/control/server.go, internal/relay/coord.go, internal/relay/server.go, internal/worker/config.go, internal/worker/bootstrap.go, internal/worker/heartbeat.go, cmd/forgeagent-worker/main.go, config/worker.registration.example.json, web/src/pages/AgentsPage.tsx, web/src/lib/clients.ts, web/src/lib/agentConfig.ts, web/src/lib/i18n.ts, web/src/router.tsx, web/src/pages/AppLayout.tsx]
tests: [internal/state/agents_test.go, internal/control/connect_agents_test.go, internal/relay/heartbeat_auth_test.go, internal/worker/config_test.go, internal/worker/bootstrap_test.go, internal/worker/heartbeat_test.go, web/src/lib/agentConfig.test.ts]
---

# 12. Worker 注册表、一次性 token 与在线 Bootstrap

**In short:** 新增无 TTL 的 Agent 注册表与一次性展示的 worker token（仅存 SHA-256 哈希），worker 通过 `WorkerService.Bootstrap` 获取共享连接参数，relay 心跳强制校验 token；旧的无 token 手写 `worker.json` 保留本地兼容模式并输出警告。

## Decision

背景：worker 的 `nats_url`、`kv_prefix`、`relay_url`、事件流 TTL 等共享连接参数此前只能复制到每台机器的 `worker.json`，且 relay 心跳接口没有身份校验，任何人都可以伪造 worker 在线状态。需要把“worker 身份与注册凭证”集中到控制面管理，同时不把 token 明文写入平台文档、日志或仓库。

- **Agent 注册表**：在 `<prefix>_agents` KV 桶持久化 Agent 记录（`worker_id`、名称、token 哈希、禁用标记、时间戳、创建人），**不设 TTL**，必须显式禁用、轮换或删除。token 校验按哈希索引查询，禁用、删除或轮换后旧 token 立即失效（禁用期间返回 403，缺失/无效返回 401）。
- **一次性 token**：创建或轮换时复用 `auth.NewSessionToken()` 生成 32 字节随机 token，仅保存 `auth.HashSessionToken` 的 SHA-256 十六进制哈希；明文只在创建/轮换响应中返回一次，列表/查询只返回 `token_set` 与建议的 `token_env` 名称。控制面响应、日志、平台配置文档与仓库中不得出现明文 token。
- **管理面**：ConnectRPC 新增 `AgentService`（`ListAgents`、`CreateAgent`、`RotateAgentToken`、`SetAgentDisabled`、`DeleteAgent`），全部要求 owner/admin 角色；不新增旧 REST 业务路由。控制台新增 `/agents` 虚拟员工页面，支持创建、轮换后展示 token 与导出注册配置（默认使用 `worker_token_env` 环境变量引用而非字面量），以及禁用/删除。
- **在线 Bootstrap**：`WorkerService.Bootstrap` 加入公开 Connect 路径（由 handler 自行解析 `Authorization: Bearer <token>` 并校验 Agent 启用状态及 `worker_id` 绑定）。响应返回控制面配置中的共享连接参数：`nats_url`、`kv_prefix`、`relay_url`（取自 `webhook_base_url`）、事件流 `event_ttl`/`ack_wait`/`max_deliver`、`dlq_ttl`、`sweep_interval` 与 `inflight_ttl`。Bootstrap 不返回任何凭据，日志不记录 token。
- **worker 配置与兼容**：`worker.json` 新增 `control_url`、`worker_token_env`（优先）与可选 `worker_token`（不推荐）。配置了 `control_url` 即注册模式：启动时先调用 Bootstrap 并用返回值填充/覆盖共享连接参数，允许本地 `projects` 为空，由平台配置文档经 `WatchPlatformConfig`/`ApplyPlatform` 下发并校验项目；`worker_token`/`worker_token_env` 缺失时报错。未配置 `control_url` 的旧手写配置仍为本地兼容模式：要求至少一个本地项目，继续直连 NATS，记录警告说明心跳将因缺少 token 被 relay 拒绝。`state_store: "file"` 不支持注册模式。
- **心跳鉴权**：worker 心跳带 `Authorization: Bearer <token>`；relay 的 `Coord` 扩展 `GetAgentByTokenHash`，`handleHeartbeat` 在解析 payload 前校验 token：缺失/无效返回 401，禁用、删除或 `worker_id` 不匹配返回 403（删除后哈希不存在返回 401），成功才写入心跳快照。worker 侧对失败日志做限频，不输出 token。
- **proto/兼容**：`runtime.proto` 仅新增 service/RPC 与 message/字段，保持 wire 兼容；生成物 `gen/` 与 `web/src/gen/` 通过 `buf generate` 提交，不手改。

拒绝的方案：把 token 明文保存到平台文档或 worker.json 模板（违反凭据只走环境变量/密钥管理与一次性展示）；让 `worker.json` 继续复制共享 NATS/relay 参数（配置漂移，且无法在线换 TTL）；心跳不做鉴权或只校验 worker_id（可伪造在线状态）；为 Agent 管理新增旧 REST 路由（与 ConnectRPC 唯一契约冲突）；为 Agent 记录设置 TTL（注册表需要稳定身份，丢失会导致 worker 无法 Bootstrap，必须显式清理）。
