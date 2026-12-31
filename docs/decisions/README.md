# 设计决策

ForgeAgent 为什么这样工作。每个决策一个文件 `NNN-short-title.md`，按编号命名。编号永不复用、不重排；代码注释、Issue 与 PR 用“决策 N”引用。

## 找到适用的决策

- 改某个文件前，先看下面索引与相关决策；与既有决策冲突需要新增决策，不要悄悄改。
- 后来被什么改了：搜 `status: amended` / `status: superseded`，每个文件写明变更来源。

## 文件格式

```markdown
---
id: 1
title: "一句话标题"
area: architecture
status: active
tags: [tag1, tag2]
related: []
changed_by: []
code: [path/to/file]
tests: [path/to/test]
---

# 1. 一句话标题

**In short:** 一句话说明因为这条决策，现在的做法是什么。

## Decision

决定当时的原文：问题是什么、现在怎么做、拒绝了哪些替代方案及原因。
```

- `area`：`architecture`、`api`、`frontend`、`storage`、`security`、`testing`、`tooling`、`process`。
- `status`：`active` / `amended` / `superseded` / `historical`。
- `code`/`tests`：仓库根相对路径，非 `historical` 时必须存在。

## 新增决策

1. 取下一个编号；两个分支同时新增时后合并者重编号。
2. 复制头部，写清问题、现在的做法、被拒绝的替代方案与原因。
3. 若修订/取代已有决策：旧决策 `status` 改为 `amended`/`superseded`，把新编号加入 `changed_by`，不改写旧 `## Decision` 原文。
4. 更新下面索引并一起提交。

## 索引

| # | 决策 | 状态 | 领域 |
|---|---|---|---|
| [1](001-three-process-jetstream-gateway.md) | 三进程网关：relay / control / worker + NATS JetStream | active | architecture |
| [2](002-metadata-only-events-gitea-authoritative.md) | 事件只带元数据，Gitea 是权威历史与上下文源 | active | architecture |
| [3](003-bounded-ttl-state-not-history-store.md) | 中间层只存有界协调状态与短 TTL 观测，不做事件历史库 | amended | storage |
| [4](004-bot-credentials-separated-and-controlled.md) | 机器人账号凭据与操作凭据分离，由控制面配置并校验 | active | security |
| [5](005-connectrpc-protobuf-single-api-react-spa.md) | 控制面以 protobuf + ConnectRPC v2 为唯一契约，React 纯静态 SPA | active | api/frontend |
| [6](006-project-workspace-and-runtime-evolution.md) | 项目工作区与 Agent Runtime 适配器作为演进边界 | amended | architecture |
| [7](007-user-auth-rbac.md) | 控制台多用户会话认证与四级角色（owner/admin/operator/viewer） | active | security |
| [8](008-project-workspace-clone-and-session-permissions.md) | 项目工作区 clone/fetch 与会话级工具权限 | amended | security |
| [9](009-tool-permission-profiles-and-default-read-only.md) | 工具权限 Profile 与工作区默认只读策略 | amended | security |
| [10](010-workspace-publish-workflow-pr.md) | 工作区修改发布闭环：按资源 worktree 分支、提交、推送与创建 PR | amended | security |
| [11](011-online-model-selection-and-worker-scope.md) | 在线模型选择与项目 Worker 归属 | active | api |
| [12](012-agent-registration-token-and-bootstrap.md) | Worker 注册表、一次性 token 与在线 Bootstrap | active | security |
| [13](013-agent-centric-config-and-capability-roles.md) | Agent 集中配置、能力角色与 Gitea 权限交集 | active | security |
| [14](014-worker-single-instance-lease.md) | Worker 单实例租约与心跳鉴权失败停机 | amended | security |
| [15](015-project-scoped-gitea-account-and-worker-attribution.md) | 项目级单一 Gitea 账号与虚拟员工操作标注 | active | security |
| [16](016-online-only-project-gitea-credentials.md) | 项目 Gitea 凭据只在线配置，移除项目级 *_env | active | security |
| [17](017-upstream-git-provider-field.md) | 项目预留上游 Git 平台类型 provider | active | api |
| [18](018-opencode-wait-long-lived-and-session-scoped-msgid.md) | OpenCode wait 长连接与按会话隔离的稳定消息 ID | active | architecture |
| [19](019-worker-ai-guardrails.md) | Worker AI 风控：限流、并发、预算与熔断 | active | security |
| [20](020-project-level-ai-guardrails.md) | 项目级 AI 风控与暂停开关 | amended | security |
| [21](021-relational-control-plane-db.md) | 控制面关系型数据库（PostgreSQL + SQLite）与 ant ORM 第一阶段 | amended | storage |
| [22](022-db-sessions-and-audit-log.md) | 控制面会话入库与配置变更审计自动记录（DB 第二阶段） | active | storage |
| [23](023-worker-usage-reporting-and-pg-ci.md) | Worker 用量采集上报与 PostgreSQL CI 集成测试 | active | storage |
| [24](024-normalized-project-agent-config.md) | 平台项目/Agent 配置规范化投影表 | active | storage |
| [25](025-usage-query-api-and-console-page.md) | 用量统计查询 API 与控制台用量页 | active | storage |
| [26](026-audit-query-api-and-console-page.md) | 审计日志查询 API 与控制台审计页 | active | storage |
| [27](027-config-revisions-api-and-console-page.md) | 平台配置历史查询 API 与控制台配置历史页 | active | storage |
| [28](028-db-project-guardrails.md) | DB 级共享项目风控计数与 worker RPC 准入 | active | security |
| [29](029-db-primary-config-projection.md) | DB 为主配置读写与 KV 投影器 | active | storage |
| [30](030-worker-processing-status.md) | 虚拟员工心跳处理状态与总览展示优化 | active | frontend |
| [31](031-reconcile-pending-dedupe.md) | Reconcile 与共享 pending outbox 去重 | active | architecture |
| [32](032-review-workflow-labels-merge-cleanup.md) | 确定性评审闭环：标签驱动 Issue 设计多轮、PR 修复、守卫合并与收尾（workflow 配置） | amended | security |
| [33](033-project-active-worker-lease.md) | 项目级单 active worker 租约、主备路由与会话归属保护（粘滞路由 Phase 0） | amended | architecture |
| [34](034-context-snapshot-session-rotation.md) | 会话上下文 v1：权威状态快照与确定性会话轮换 | active | architecture |
| [35](035-context-checkpoint-v2.md) | 会话上下文 v2：结构化 checkpoint 持久化与上下文可观测 API | active | architecture |
| [36](036-human-design-confirmation-approval.md) | 人类设计确认评论同步批准状态（修订决策 32） | amended | security |
| [37](037-workflow-kit-export.md) | 项目接入套件 Phase 1：workflow 模板导出与标签清单 | active | api |
| [38](038-replay-edit-original-reply.md) | 手动重放覆盖原回复评论并保留投递关联 | active | architecture |
| [39](039-worker-version-compatibility.md) | Worker 版本兼容检查、警告与自动不可用 | active | architecture |
| [40](040-delivery-history-and-attempt-snapshots.md) | 投递历史台账：根投递记录 + 只追加的处理/重放尝试快照 | active | storage |
| [41](041-ignored-receipts-and-manual-redeliver.md) | 可恢复忽略记录：项目暂停等可重放忽略单独落库、自动过期与手工重新投递 | active | storage |
| [42](042-current-state-replay-and-trigger-comment-refs.md) | 重放语义为 Gitea 当前状态重评：不存 webhook body，仅记录定位元数据与触发评论 ID | active | architecture |
| [43](043-gitea-webhook-delivery-debug-rpc.md) | 调测入口：operator 通过 control 按需读取 Gitea Webhook 投递原文，不落 ForgeAgent 存储 | superseded | api |
| [44](044-remove-gitea-delivery-debug-entry.md) | 移除 Gitea 投递原文调试入口，只保留原始消息链接 | active | frontend |
| [45](045-delivery-skip-reason.md) | 投递历史跳过原因：worker 在 processed marker 记录确定性原因并在历史展示 | amended | storage |
| [46](046-ai-auto-claim-and-issue-implementation.md) | 设计批准后由 AI 自动认领并实现：项目配置 workflow.implementation + 固定守卫 | active | architecture |
| [47](047-issue-pr-links-and-history-implementation.md) | 投递历史记录实现/PR 关联元数据，并建立 Issue↔PR 关系索引 | active | storage |
| [48](048-mcp-context-mode.md) | 员工级只读 Gitea MCP 上下文模式：精简 prompt + OpenCode 运行时 MCP | active | architecture |
| [49](049-implementation-resume-and-processed-marker.md) | 实现中断恢复与已完成投递不再误标 coalesced | amended | architecture |
| [50](050-design-confirmation-phrase-normalization.md) | 设计确认识别兼容 design-approved 与 已确定/已确认 等明确批准措辞 | active | architecture |
| [51](051-configurable-exact-design-confirm-commands.md) | 设计确认改为项目自定义 confirm_commands 精确匹配（忽略大小写） | active | architecture |
| [52](052-merge-blocked-pr-notice.md) | 合并命令被守卫拦截时在 PR 写回原因并保持单条通知（扩展决策 45） | active | architecture |
| [53](053-status-webhook-ci-merge.md) | Gitea status webhook 触发 PR 确定性重评与 CI 完成后自动合并 | active | architecture |
| [54](054-inflight-redelivery-dedupe.md) | 长任务期间 JetStream 重投去重：不重复入队、不误标 coalesced（修订决策 49） | active | architecture |
| [56](056-lease-renew-transient-resilience.md) | 租约续期容错：60s TTL、瞬时错误重试与暂停/重获租约 | active | architecture |
| [57](057-ignored-mention-reply.md) | 用户明确 @机器人但事件被忽略时在 Gitea 回复原因与建议 | active | architecture |
| [58](058-issue-design-semantic-agent.md) | Issue 设计场景：精确确认命令优先，其他 @机器人 指令统一交给 Agent 自主处理 | active | architecture |
| [59](059-pr-review-semantic-agent.md) | PR 场景：精确合并命令优先，其他 @机器人 指令统一交给 Agent 自主处理 | active | architecture |
| [60](060-explicit-design-start-commands.md) | Issue 需求设计显式启动命令：普通 @机器人 不再自动进入设计 | active | architecture |
| [61](061-mcp-direct-tools-codemode-off.md) | OpenCode MCP 直接工具模式：关闭 codemode 并按 <server>_<tool> 授权 | active | architecture |
| [62](062-pr-auto-merge-delay-nats-schedule.md) | PR 自动合并冷静期：排期评论提示与 NATS 定时唤醒 | active | architecture |
| [63](063-explicit-workflow-triggers-and-deferred-feedback.md) | 工作流显式触发收敛与未寻址反馈延迟上下文 | active | architecture |
| [64](064-workflow-traceability-references.md) | 工作流设计修订与 PR 评审修复回复的可追溯引用 | active | architecture |
| [65](065-workflow-body-summary-blocks.md) | Issue 设计与 PR 评审修复摘要正文顶部受控块 | active | architecture |
| [66](066-project-workflow-guide-issue.md) | 项目研发流程指南 Issue：按生效配置生成并自动置顶、锁定维护 | active | architecture |
