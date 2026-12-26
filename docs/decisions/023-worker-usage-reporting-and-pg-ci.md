---
id: 23
title: "Worker 用量采集上报与 PostgreSQL CI 集成测试"
area: storage
status: active
tags: [database, usage, worker, ci, postgresql, opencode]
related: [12, 21, 22]
changed_by: []
code: [proto/forgeagent/v1/runtime.proto, internal/control/connect_usage.go, internal/control/db_backend.go, internal/database/store.go, internal/worker/usage.go, internal/worker/supervisor.go, internal/opencode/client.go, .github/workflows/ci.yml]
tests: [internal/control/db_backend_test.go, internal/database/store_test.go, internal/worker/usage_test.go, internal/opencode/client_test.go]
---

# 23. Worker 用量采集上报与 PostgreSQL CI 集成测试

**In short:** 注册模式 worker 在每轮 OpenCode 回复完成后通过 `WorkerService.ReportUsage` 上报项目/投递/会话/模型、token 用量（若运行时返回）与耗时；控制在 DB 模式幂等写入 `usage_records`（按 `worker_id + delivery` 去重更新），NATS-only 模式接受为 no-op；CI 增加 PostgreSQL 服务并启用 PostgreSQL 集成测试。

## Decision

- **上报入口**：`WorkerService.ReportUsage` 加入公开 Connect 路径，但 handler 自行校验 worker bearer token 与 `worker_id` 绑定（缺失/无效 401，禁用/不匹配 403）；worker 身份取自 token 记录而非请求体。`project` 必填，token/duration 不得为负，元数据字段有长度上限。
- **采集时机**：worker 在 `promptOpenCode` 成功后记录整轮耗时（含纠错重试），上报为 best-effort（独立 5 秒超时）；上报失败只记日志，不影响 Gitea 回复/发布与 delivery 结算。非注册模式或无 `control_url` 的本地兼容模式不上报。
- **Token 用量**：OpenCode 消息列表若返回 `tokens.input/output` 或 `usage.*` 则解析并累加（含 tool-call 纠错轮次），缺失时保持 0；不猜测未返回字段。日志只记录计数/耗时，不记录 token 或 prompt 正文。
- **持久化与幂等**：`DBBackend` 实现 `UsageBackend.RecordUsage` 写入 `usage_records`，新增 `model` 列（migration `0003_add_usage_model`）；`Store.AddUsage` 按 `(worker_id, delivery)` 幂等更新，worker 重试同一 delivery 不产生重复行。未配置 DB 时返回 `recorded=false` no-op。
- **CI PostgreSQL**：GitHub Actions backend job 增加 `postgres:16-alpine` service 并设置 `FORGEAGENT_TEST_POSTGRES_DSN`，使 SQLite 单元测试之外的真实 PostgreSQL 集成测试在 CI 执行；本地未设置该环境变量时测试仍显式 `t.Skip`。
- **后续阶段**：用量统计查询/展示 API、规范化项目/Agent 表、DB 级共享风控计数与多控制面副本（见决策 21/22）。
