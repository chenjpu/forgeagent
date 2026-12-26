---
id: 22
title: "控制面会话入库与配置变更审计自动记录（DB 第二阶段）"
area: storage
status: active
tags: [database, sessions, audit, sqlite, postgresql, control]
related: [7, 21]
changed_by: []
code: [internal/database/models.go, internal/database/store.go, internal/control/db_backend.go, internal/control/auth.go, internal/control/connect.go, internal/control/connect_auth.go, internal/control/connect_agents.go, internal/control/server.go, cmd/forgeagent-control/main.go]
tests: [internal/database/store_test.go, internal/control/db_backend_test.go]
---

# 22. 控制面会话入库与配置变更审计自动记录（DB 第二阶段）

**In short:** 在决策 21 的关系库模式下，控制台登录会话（token 哈希/用户/过期时间）迁移到 `sessions` 表，配置与用户/Agent/运维变更自动写入 `audit_records`（actor/action/resource/detail，仅元数据）；事件流、DLQ 与热协调继续由 NATS JetStream/KV 承担，未配置 DB 时保持 NATS-only 兼容。

## Decision

- **会话入库**：新增 `sessions` 表（`token_hash` 唯一、`username`、`expires_at`）。`DBBackend` 模式下 `Login`/`Logout`/`Me`/`ChangePassword`/`UserService` 的会话读写全部走 DB，KV `<prefix>_sessions` 不再使用；`GetSession` 懒删除过期会话，启动时及每 10 分钟清理过期行。
- **一次性迁移**：DB 中无会话时，从 KV `ListSessions` 复制未过期会话到 DB，并在复制后清理 KV 中的旧会话，避免已登出会话在后续启动被复活；已过期 KV 会话直接丢弃。
- **审计自动记录**：`DBBackend` 实现 `AuditBackend.AddAudit`；控制面 `Server.audit(ctx, action, resource, detail)` 从请求 principal 取 actor（无 principal 为 `system`），统一记录用户/Agent/项目/webhook/worker 设置/重放/DLQ/会话重置等变更，同时覆盖 ConnectRPC 与兼容 REST 入口。审计是 best-effort：写入失败记日志但不回滚已生效变更。
- **脱敏**：审计 detail 只记录 revision、角色、数量、布尔标记、资源 ID 等元数据，绝不写入密码、token、secret 或请求正文。
- **兼容**：未配置 `database.driver` 时继续使用 KV sessions，且没有 DB 审计 sink，控制面行为与之前一致。
- **后续阶段**：项目/Agent 设置拆分为规范化表、用量采集写入、PostgreSQL CI 集成测试、DB 级共享风控计数与多控制面副本（见决策 21）。
