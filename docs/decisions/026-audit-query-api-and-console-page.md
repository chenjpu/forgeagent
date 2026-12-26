---
id: 26
title: "审计日志查询 API 与控制台审计页"
area: storage
status: active
tags: [database, audit, connectrpc, console, postgresql, sqlite]
related: [21, 22, 25]
changed_by: []
code: [proto/forgeagent/v1/audit.proto, internal/database/store.go, internal/control/connect_audit.go, internal/control/db_backend.go, web/src/pages/AuditPage.tsx]
tests: [internal/database/store_test.go, internal/control/db_backend_test.go, internal/control/auth_rbac_test.go]
---

# 26. 审计日志查询 API 与控制台审计页

**In short:** 新增只读 `AuditService.ListAudit`（admin/owner），按 `actor`/`action` 过滤 `audit_records` 并返回最近记录；控制台新增 `/audit` 页面（仅 owner/admin 导航可见）展示筛选与明细分页。NATS-only 模式返回 `available=false`。

## Decision

- **API 契约**：`proto/forgeagent/v1/audit.proto` 定义 `AuditService.ListAudit(ListAuditRequest) -> ListAuditResponse`；请求字段 `limit`（默认 100、最大 500）、`actor`、`action`；响应 `available` 与 `records[]`（time/actor/action/resource/detail）。
- **权限**：要求 `admin` 及以上（owner/admin）；viewer/operator 及未认证按统一 Connect 鉴权返回 `permission_denied`/`unauthenticated`。
- **查询**：`Store.QueryAudit(AuditFilter, limit)` 对匹配 actor/action 的行按 `id DESC` 返回；`ListAudit(limit)` 保留为无过滤便捷入口。仅返回元数据，不涉及凭据字段。
- **后端能力探测**：新增 `AuditQueryBackend`；`DBBackend` 实现并返回 RFC3339 UTC 时间；未配置关系库（NATS-only）时 handler 返回 `available=false`，控制台显示不可用提示。内部错误只记日志并返回泛化 `unavailable`；过滤字段超长返回 `invalid_argument`。
- **控制台**：新增 `/audit` 路由与导航项（仅 owner/admin 显示），支持操作人/操作筛选与明细分页；沿用 `AsyncView`/`Empty` 状态与 `src/lib/i18n.ts` 文案。
- **范围**：纯功能查询，不新增表/迁移，也**不引入数据切换或迁移兼容逻辑**（复用既有 `audit_records` 表）。
