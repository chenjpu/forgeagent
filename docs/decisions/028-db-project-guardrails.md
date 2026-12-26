---
id: 28
title: "DB 级共享项目风控计数与 worker RPC 准入"
area: security
status: active
tags: [database, guardrails, connectrpc, worker, postgresql, sqlite]
related: [19, 20, 21, 27]
changed_by: []
code: [internal/database/guardrails.go, internal/database/models.go, internal/control/connect_guard.go, internal/control/db_backend.go, internal/worker/control_guard.go, internal/worker/supervisor.go, proto/forgeagent/v1/runtime.proto, cmd/forgeagent-worker/main.go]
tests: [internal/database/guardrails_test.go, internal/control/db_backend_test.go, internal/worker/control_guard_test.go, internal/worker/bootstrap_test.go, internal/worker/supervisor_test.go]
---

# 28. DB 级共享项目风控计数与 worker RPC 准入

**In short:** 控制面启用关系型数据库时，项目级共享风控（分钟/日预算、同资源 debounce、并发槽、连续失败熔断、delivery 重试豁免）由 `project_guard_*` 表在事务内锁定项目状态行原子更新；worker 通过 `WorkerService.Bootstrap` 获得 `guardrails_backend=database` 后调用 `WorkerService` 项目风控 RPC（校验 worker bearer token 与 `worker_id`），控制面时钟为权威。NATS-only 部署继续使用 JetStream KV `<prefix>_guardrails` 回退。

## Decision

- **API 契约**：`proto/forgeagent/v1/runtime.proto` 的 `WorkerService` 新增 `AdmitProjectGuard`、`ReleaseProjectGuard`、`RecordProjectGuardSuccess`、`RecordProjectGuardFailure` 四个公开 RPC（`isPublicConnectPath` 放行，handler 内 `authenticateWorker` 校验 worker token / 禁用 / `worker_id` 绑定）；`BootstrapResponse.guardrails_backend` 返回 `database` 或 `kv`。NATS-only 后端对四个 RPC 返回 `available=false`；内部错误只记日志并返回泛化 `unavailable`；`project`、`resource_key`、`delivery`、`slot_id` 长度与 policy 经 `NormalizeGuardrails` 校验，超长/非法返回 `invalid_argument`。
- **表与迁移**：新增 migration `0005_add_project_guard_tables`（SQLite/PostgreSQL）：`project_guard_states`（`project_id` 唯一；`minute_window`/`minute_count`/`day`/`day_count`/`failures`/`cooldown_until`）、`project_guard_slots`（`project_id+slot_id` 唯一、`expires_at`）、`project_guard_resources`（`project_id+resource_key` 唯一、`last_triggered_at`）、`project_guard_deliveries`（`project_id+delivery` 唯一、`admitted_at`）。
- **原子语义**：`database.Store` 实现的 `ProjectGuardStore` 在单个 ant 事务内 `FirstOrCreate` 并 `ForUpdate` 锁定项目状态行（SQLite 依赖 `_txlock=immediate`，PostgreSQL 行锁），清理过期槽位/资源/投递标记后按与 KV 相同的顺序与语义检查冷却、资源 debounce、分钟/日限额、并发槽并扣减计数/占槽；`ReleaseProjectGuard` 删除槽位，成功清零失败计数，连续失败达到阈值写入 `cooldown_until`；时间由控制面 `Server.now()` 提供，避免多 worker 时钟偏差。
- **Worker 接入**：注册模式 worker 启动 `Bootstrap` 后若 `guardrails_backend=database`，通过 `NewControlProjectGuard` 注入 `controlProjectGuard`（实现 `state.ProjectGuardStore`，仅用 worker bearer token，错误只暴露 Connect code）；`Supervisor` 优先使用注入的共享 store，否则回退 `state.ProjectGuardStore`（JetStream KV）。本机 worker / Agent guardrails 硬上限仍先执行；`state_store=file` 与未配置 DB 的 NATS-only 部署保持原行为。
- **范围与迁移**：不迁移 KV 中的临时风控计数（本为有界瞬时状态），DB 模式不读写 `<prefix>_guardrails`，旧桶按 48h TTL 自然过期；新表随 `cmd/forgeagent-migrate` 双 dialect 生成并检查；测试覆盖 SQLite 语义与并发（20 并发恰好放行配额）、PostgreSQL 可选语义/并发集成测试、控制面 RPC 鉴权/校验/不可用与 worker 客户端/监督器接入。
- **拒绝的方案**：仅保留 KV CAS（时钟依赖 worker、整条 JSON 重写与冲突重试、无审计/查询、无法与 DB 一致）；让 worker 直连控制面 DB（向每台 worker 分发数据库凭据并扩大边界）；把项目风控计数塞回平台配置 JSON（影响配置 CAS 并发）。
