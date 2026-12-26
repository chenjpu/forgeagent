---
id: 25
title: "用量统计查询 API 与控制台用量页"
area: storage
status: active
tags: [database, usage, connectrpc, console, postgresql, sqlite]
related: [21, 23, 24]
changed_by: []
code: [proto/forgeagent/v1/usage.proto, internal/database/store.go, internal/control/connect_usage.go, internal/control/db_backend.go, web/src/pages/UsagePage.tsx]
tests: [internal/database/store_test.go, internal/control/db_backend_test.go, internal/control/auth_rbac_test.go]
---

# 25. 用量统计查询 API 与控制台用量页

**In short:** 新增只读 `UsageService.ListUsage`（viewer 及以上），按 `project`/`worker_id` 过滤 `usage_records`，在同一响应中返回最近记录与全量匹配行的聚合 totals；控制台新增 `/usage` 页面展示汇总指标与明细。NATS-only 模式返回 `available=false` 而不是报错。

## Decision

- **API 契约**：`proto/forgeagent/v1/usage.proto` 定义 `UsageService.ListUsage(ListUsageRequest) -> ListUsageResponse`；请求字段 `limit`（默认 100、最大 500）、`project`、`worker_id`；响应 `available`、`records[]`（time/project/worker_id/delivery/session_id/model/input_tokens/output_tokens/duration_ms）与 `totals`（records/input_tokens/output_tokens/duration_ms）。
- **权限**：要求 `viewer` 及以上只读角色；未认证走统一 Connect 鉴权返回 `unauthenticated`，无权限返回 `permission_denied`；不使用旧的 REST 兼容层。
- **聚合与过滤**：`Store.QueryUsage(filter, limit)` 对匹配过滤器（可同时指定项目与 worker）的全部行计算 `COUNT` 与 `SUM(input_tokens/output_tokens/duration_ms)`，明细按 `id DESC` 截断返回；`limit` 只影响明细条数，不影响 totals。`ListUsage(limit)` 保留为无过滤便捷入口。
- **后端能力探测**：新增可选接口 `UsageQueryBackend`；`DBBackend` 实现并返回时间（RFC3339 UTC）与 totals。未配置关系库（NATS-only）时 handler 返回 `available=false`，不报错，控制台显示不可用提示。
- **控制台**：新增 `/usage` 路由与「用量统计」菜单项（`UsagePage.tsx`），包含项目/Agent ID 筛选、4 个汇总统计卡（记录数、输入/输出 token、累计耗时 ms）与明细分页表格；无数据时使用共享 `Empty`/`AsyncView` 状态，所有文案走 `src/lib/i18n.ts`。
- **错误与脱敏**：查询失败只记录服务端日志并返回泛化 `unavailable`，不回传驱动错误；响应仅包含元数据与指标，无凭据字段；过滤字段超长返回 `invalid_argument`。
- **迁移**：无新表/新列（复用 `usage_records` 与 migration `0003_add_usage_model`），无需生成新迁移/快照。
- **后续阶段**：DB 级共享风控计数与多控制面副本、将控制面读写逐步切到规范化投影表、按时间窗口/项目的用量聚合接口。
