---
id: 27
title: "平台配置历史查询 API 与控制台配置历史页"
area: storage
status: active
tags: [database, config-revision, connectrpc, console, postgresql, sqlite]
related: [21, 24, 26]
changed_by: []
code: [proto/forgeagent/v1/config.proto, internal/control/backend.go, internal/control/connect_config.go, internal/control/db_backend.go, web/src/pages/ConfigRevisionsPage.tsx]
tests: [internal/control/db_backend_test.go, internal/control/auth_rbac_test.go, internal/database/store_test.go]
---

# 27. 平台配置历史查询 API 与控制台配置历史页

**In short:** 新增只读 `ConfigService.ListConfigRevisions`（admin/owner），从既有 `platform_revisions` 返回最近快照的脱敏元数据（revision、updated_at、项目与虚拟员工摘要、`*_set` 凭据标记，绝不含明文）；控制台新增 `/revisions` 页面。NATS-only 模式返回 `available=false`。

## Decision

- **API 契约**：`proto/forgeagent/v1/config.proto` 定义 `ConfigService.ListConfigRevisions(ListConfigRevisionsRequest) -> ListConfigRevisionsResponse`；请求字段 `limit`（默认 50、最大 200）；响应 `available` 与 `revisions[]`（revision/updated_at/projects[]/workers[]）；项目摘要含 id/name/repo/bot_username/agent/model/paused 与 token_set/bot_token_set/webhook_secret_set，虚拟员工摘要含 worker_id/model/role/projects。
- **权限与脱敏**：要求 `admin` 及以上（owner/admin）；`DBBackend.QueryConfigRevisions` 解码快照后只输出白名单摘要字段，token/bot_token/webhook_secret 明文不进入响应；内部错误只记日志并返回泛化 `unavailable`，不回显快照内容。
- **查询**：复用既有 `platform_revisions` 表与 `Store.ListPlatformRevisions(limit)`，按 revision 倒序返回最近快照；`DBBackend` 实现 `ConfigRevisionBackend`，虚拟员工按 worker_id 排序保证输出稳定。NATS-only 模式返回 `available=false`。
- **控制台**：新增 `/revisions` 路由与「配置历史」导航项（仅 owner/admin 显示，位于 `/audit` 之后）；表格展示版本列表，展开行显示项目与虚拟员工脱敏摘要；沿用 `AsyncView`/`Empty` 状态与 `src/lib/i18n.ts` 文案。
- **范围**：纯功能只读查询，不新增表/迁移，也**不引入数据切换或迁移兼容逻辑**（复用既有 `platform_revisions` 快照）。
