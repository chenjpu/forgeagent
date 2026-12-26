---
id: 21
title: "控制面关系型数据库（PostgreSQL + SQLite）与 ant ORM 第一阶段"
area: storage
status: amended
tags: [database, postgresql, sqlite, ant, orm, control, migration]
related: [3, 13, 19, 20]
changed_by: [22, 28, 29]
code: [internal/database/models.go, internal/database/config.go, internal/database/store.go, internal/control/db_backend.go, cmd/forgeagent-control/main.go, cmd/forgeagent-migrate/main.go]
tests: [internal/database/store_test.go, internal/control/db_backend_test.go]
---

# 21. 控制面关系型数据库（PostgreSQL + SQLite）与 ant ORM 第一阶段

**In short:** 控制面可选接入关系型数据库（PostgreSQL 生产/SQLite 单机），使用 ant ORM 与 embedded plain-SQL migrations；第一阶段把平台配置快照历史、用户、Agent 注册表（镜像 KV 供 relay 心跳）、审计与用量表接入 DB；事件流、DLQ、协调状态和 Gitea 业务内容继续由 NATS JetStream/Gitea 承担。

## Decision

- **驱动与 ORM**：支持 PostgreSQL（`pgx`）与 SQLite（`modernc.org/sqlite`），使用 `github.com/skudra-go/ant`（固定版本）与 field-probe 类型安全查询；数据库迁移由 ant CLI (`cmd/forgeagent-migrate`) 生成 plain SQL，运行时通过 go:embed + `migrate.Up` 应用。
- **配置**：`control.json` 可选 `database`：
  - `driver`: `sqlite` / `postgres`（空值保持旧 NATS KV 兼容模式）
  - `dsn` 或 `dsn_env`（优先 env；SQLite 默认 `file:./forgeagent.db?...foreign_keys/busy_timeout/txlock=immediate`）
- **混合 Backend（第一阶段）**：
  - **DB 为主**：用户/角色（密码哈希）、Agent 注册表与 token 哈希、平台配置不可变快照历史（`platform_revisions`，含 revision/document JSON）、审计记录、用量记录；
  - **KV 投影/热状态**：平台配置保存先写 KV 供 relay/worker watch，再写 DB 同 revision 快照；KV 若比 DB 新（异常断点）在读取时回填 DB；Agent 写入 DB 后镜像到 KV 供 relay 心跳鉴权；会话/事件/worker 心跳/回复/resources/pending/DLQ/项目风控计数继续走 KV；
  - **启动迁移**：DB 空时从 KV 自动复制 users/agents/platform 配置，幂等；之后控制面冷数据读写 DB；
  - **Gitea**：Issue/PR/评论正文、标题、diff、会话历史仍不复制到 DB。
- **安全**：平台配置快照包含项目 Gitea token/bot token（与现有平台 KV 文档同等敏感），DB 备份与访问权限需按敏感数据保护；后续阶段补充应用层加密/secret manager 引用与字段级脱敏。
- **入口**：`cmd/forgeagent-control/main.go` 在 `database.driver` 配置时打开 DB、迁移并从 KV 迁移冷数据；未配置时行为与之前一致。
- **测试**：SQLite 单元测试随 `go test ./...` 运行；PostgreSQL 集成测试在设置 `FORGEAGENT_TEST_POSTGRES_DSN` 时执行，未设置显式 `t.Skip`（跳过不等于通过）。
- **后续阶段**：项目/Agent 设置从平台 JSON 文档拆为规范化表、配置变更审计自动记录 actor/action、用量采集写入、CI 中 PostgreSQL 集成测试、DB 级共享风控计数与多控制面副本。
- 拒绝的方案：用 DB 替换 JetStream 事件流/重试/DLQ（保留 NATS 更合适）；把 Gitea 历史复制进 DB；直接引入 GORM/重型迁移框架（ant 满足类型安全与双数据库，且项目 Go 1.27+）。
