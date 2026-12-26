---
id: 29
title: "DB 为主配置读写与 KV 投影器"
area: storage
status: active
tags: [database, platform-config, kv, projection, outbox, postgresql, sqlite]
related: [21, 24, 28]
changed_by: []
code: [proto/forgeagent/v1/runtime.proto, internal/database/store.go, internal/database/models.go, internal/control/db_backend.go, internal/control/backend.go, internal/state/platform.go, cmd/forgeagent-control/main.go]
tests: [internal/database/platform_config_test.go, internal/control/db_backend_test.go, internal/state/kv_test.go]
---

# 29. DB 为主配置读写与 KV 投影器

**In short:** 启用关系型 DB 时，平台配置的唯一权威写入目标是 DB：一条事务提交 `platform_revisions` 快照、`project_configs`/`agent_configs` 规范化投影和单行投影游标 `platform_projection_states.desired_revision`；控制面只读 DB。独立投影器（后台循环 + 保存后进程内唤醒）从 DB 快照按精确 revision 幂等推送到 NATS KV，KV 只作为 relay/worker 的只读运行时缓存；NATS-only 模式继续 KV 直接读写。

## Decision

- **单写 DB 事务**：`database.Store.SavePlatformConfig` 在 `ant` 事务内锁定最新 `platform_revisions` 行并分配下一 revision，写入快照（含凭据，与既有敏感数据保护一致）、重建规范化 `project_configs`/`agent_configs` 投影、并 upsert `platform_projection_states(name='platform', desired_revision)`；唯一冲突/可重试错误重试事务。业务 handler 不直接写 KV，也不做有补偿的双写。
- **DB 主读**：`DBBackend.LoadPlatformConfig` 只调用 `LatestPlatformConfig()`，不再读 KV、不再按 KV revision 回填/修复 DB；KV 是派生缓存，内容落后或损坏不影响配置读写。
- **投影器**：`DBBackend.SyncPlatformProjection` 读取游标 desired revision 与 KV 当前 revision，若不一致则从 DB 读取该 revision 快照并调用 `state.KVStore.ProjectPlatformConfig(doc)`；投影按 DB revision 原样写入、不自增，KV 同 revision 为幂等 no-op，不同 revision（含 KV 丢失/清空）以 DB 为准覆盖。`RunPlatformProjector` 每秒轮询并在 `SavePlatformConfig` 提交后通过进程内非阻塞 channel 立即唤醒，支持多控制面副本并发（同 revision 幂等）与 KV 缓存自愈重建；`cmd/forgeagent-control` 启动时先对账一次再启动后台循环。
- **迁移与游标**：新增 migration `0006_add_platform_projection_state`（SQLite/PostgreSQL，单行游标表）；启动 `MigrateFromKV` 仅在 DB 为空时把既有 KV 平台配置复制到 DB 并初始化游标（既有一次性迁移，不扩展持续兼容逻辑）；旧库缺少游标时启动从最新快照回填 desired revision。
- **回退与工具**：状态表上增加 `PlatformSnapshotByRevision` / `PlatformProjectionDesired` / `SetPlatformProjectionDesired` 查询；`state.KVStore` 新增精确 revision 投影方法，原有 `SavePlatformConfig`（CAS 自增）仅保留给 NATS-only 模式。
- **不做 DBOS/触发器**：不引入 DBOS runtime（仅需要事务游标 + 投影循环，过重）；不依赖 DB 触发器/`LISTEN/NOTIFY`（SQLite 无对应机制、通知不持久，最终仍需游标/outbox 对账）。单行游标有界、跨两种 dialect 一致、易测试。
- **拒绝的方案**：应用层同时写 DB 和 KV 再做回填修复（双写不一致窗口与复杂补偿）；只保留 KV 主写（失去 DB 事务/多副本权威性）；让 relay/worker 直连 DB（扩大数据库凭据与边界）。
