---
id: 24
title: "平台项目/Agent 配置规范化投影表"
area: storage
status: active
tags: [database, platform-config, postgresql, sqlite, ant, migration]
related: [21, 22, 23]
changed_by: []
code: [internal/database/models.go, internal/database/store.go, internal/control/db_backend.go, internal/database/migrations/sqlite/versions/0004_add_config_tables.up.sql, internal/database/migrations/postgres/versions/0004_add_config_tables.up.sql]
tests: [internal/database/store_test.go, internal/control/db_backend_test.go]
---

# 24. 平台项目/Agent 配置规范化投影表

**In short:** 在关系库中新增 `project_configs` 与 `agent_configs` 规范化投影表，把平台文档中的项目标量字段、触发器/权限/发布/风控与 Agent 设置拆成可查询列和 JSON 子字段；每次保存平台配置时在同一事务内重建投影并记录 revision，升级旧库或 KV 较新回填时自动补齐。

## Decision

- **表结构**：
  - `project_configs`：`project_id` 唯一、`revision`、名称/provider/gitea_url/repo/bot_username/agent/workdir/tool_profile/model、`paused`、`token_set`/`bot_token_set`/`webhook_secret_set` 凭据存在标记，以及对 `triggers`/`permissions`/`publish`/`guardrails` 的 JSON 文本列。
  - `agent_configs`：`worker_id` 唯一、`revision`、`model`/`role`、`projects_json` 与 `guardrails_json`（来自 `Document.Workers` 的 AgentSettings 投影）。
  - 结构化类型（`settings.Project`/`WorkerSettings`/`GuardrailsConfig`/`Triggers`/Publish/PermissionRule）仍是契约来源，新增字段需要同步模型并重新生成 migrations。
- **不重复保存凭据**：规范化表只记录 `*_set` 布尔标记，不复制 `token`/`bot_token`/`webhook_secret` 明文；完整文档（含凭据）仍只存在 `platform_revisions` 快照与 KV 运行时投影，按敏感数据保护。
- **同步路径**：`Store.SyncPlatformConfig` 在一个 ant 事务内清空并按当前文档重建两张投影表（记录文档 revision）；`DBBackend.SavePlatformConfig` 保存 KV/快照后调用同步，失败返回错误；`MigrateFromKV` 在投影为空且快照有配置时自动回填（覆盖从仅快照阶段升级的库），KV 比 DB 新时回填快照后同步投影。
- **Repository**：`ListProjectConfigs`/`ListAgentConfigs` 提供按 id 排序的查询，供后续配置查询/统计/管理 API 使用；当前控制面仍以平台文档驱动读写与 KV 热投影，避免破坏 relay/worker watch。
- **迁移**：migration `0004_add_config_tables`（SQLite/PostgreSQL）。
- **后续阶段**：用量统计查询 API/展示、DB 级共享风控计数与多控制面副本、将控制面读写逐步切到规范化表并保留文档投影。
