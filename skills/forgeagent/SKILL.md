---
name: forgeagent
description: Work in the ForgeAgent repository (Gitea/Forgejo AI agent gateway with Go relay/control/worker, JetStream, and React + ConnectRPC control plane).
---

# ForgeAgent 仓库工作技能

在 ForgeAgent 仓库中工作时：

1. 先读仓库根目录 `AGENTS.md`（规则与门禁）、`docs/architecture/tech-stack.md`（技术选型）、`docs/process/workflow.md`（协作流程）与 `docs/decisions/README.md`（决策）。
2. API 以 `proto/forgeagent/v1/` 为唯一契约；改 proto 后运行 `buf lint` 与 `buf generate`，提交 `gen/` 和 `web/src/gen/` 生成物。
3. 控制面新功能优先通过 ConnectRPC handler 实现并在 `web/` 使用生成客户端；旧 REST `/api/*` 仅兼容保留。
4. 修改事件/状态时同时检查：JetStream `WorkQueue` stream、consumer、TTL、Ack/Nak/Term、inflight journal、DLQ、KV TTL 与清理；不要把 Gitea 历史数据复制进中间层。
5. 遵守 AI 风控（决策 19/20/28）：worker 默认启用 guardrails（并发/触发频率/每日预算/连续失败熔断）；项目支持 `paused` 与项目级共享 guardrails（配置关系型 DB 时由 `project_guard_*` 表事务原子维护、worker 经 `WorkerService` 项目风控 RPC 准入且 Bootstrap `guardrails_backend=database`，NATS-only 回退 KV `<prefix>_guardrails`）；不要移除或绕过准入检查，测试需显式 `guardrails.disable=true`。
6. 遵守凭据脱敏：项目级 Gitea `token`/`bot_token`/`webhook_secret` 只在线配置、只写不读；项目级 `*_env` 已移除（进程级 `worker_token_env`/`nats_password_env`/`admin_password_env` 仍保留）；日志和响应不得出现 secret。Agent 注册 token 只存 SHA-256 哈希且明文只在创建/轮换时返回一次；worker 注册模式用 `worker_token_env`，虚拟员工的负责项目/模型/能力角色统一在 Agent 配置维护，不得把 token 写入日志/仓库。
7. 关系型控制面存储（决策 21，第一阶段）：`control.json` 可选 `database.driver=sqlite|postgres` + `dsn`/`dsn_env`，使用 `github.com/skudra-go/ant` 与 embedded plain-SQL migrations（`cmd/forgeagent-migrate` 生成，改模型后重新生成并提交 `internal/database/migrations/`）；DB 存 users/agents（写后镜像 KV 供 relay 心跳）/sessions/platform_revisions 快照/platform_projection_states 投影游标/project_configs 与 agent_configs 规范化投影/project_guard_states 等项目风控表/audit/usage（平台配置 DB 主读写：保存单事务写快照、重建投影并更新游标，控制面只读 DB，后台投影器按精确 revision 幂等同步 KV 运行时投影；旧库/空投影启动自动回填），事件流、协调状态继续走 NATS KV（DB 模式项目级共享风控计数/并发槽/熔断走 `project_guard_*` 表 + `WorkerService` 项目风控 RPC，NATS-only 回退 KV）；DB 模式会话写 `sessions` 表（启动一次性迁移 KV 未过期会话并清理 KV，过期懒删除 + 定时 sweep），配置/用户/Agent/webhook/运维变更自动按 principal 写 audit（仅元数据、不写 secret）；注册 worker 每轮通过公开的 `WorkerService.ReportUsage`（handler 校验 worker token/worker_id）best-effort 上报耗时与可选 token 用量，DB 模式按 `worker_id+delivery` 幂等写 `usage_records`（migration 0003 含 `model`），失败不影响回复/delivery；`UsageService.ListUsage`（viewer+，按 project/worker_id 过滤）返回明细与全量匹配行 totals，NATS-only 返回 `available=false`，控制台 `/usage` 页展示；`AuditService.ListAudit`（admin/owner，按 actor/action 过滤）返回审计记录，NATS-only 返回 `available=false`，控制台 `/audit` 页展示；`ConfigService.ListConfigRevisions`（admin/owner）返回 `platform_revisions` 最近快照的脱敏摘要（项目/虚拟员工与 `*_set` 标记，不含凭据明文），NATS-only 返回 `available=false`，控制台 `/revisions` 页展示；未配置 DB 保持 NATS-only 兼容并跳过审计/用量写入（`recorded=false`），DB 空时启动自动从 KV 迁移冷数据。CI 使用 PostgreSQL service + `FORGEAGENT_TEST_POSTGRES_DSN` 运行 PG 集成测试。Platform config 快照含项目凭据，按敏感数据保护。
8. 提交前运行 `task check`（或 `make check`）；前端单独运行 `cd web && npm test && npm run typecheck && npm run build`。
9. 评审闭环按决策 32：项目 `workflow` 配置由 worker 确定性执行 Issue 设计多轮（占位评论原地编辑、跨轮 rN、`status/design-approved` 仅人类）、PR 评审修复（原 PR head 分支 worktree）、指定评审人全部确认当前 head + checks success 后 guarded merge / 无需人评审自动合并、合并后清理；禁止把标签/合并/权限判断交给 LLM；`publish` 默认关闭与不 force push 边界不变。
10. 分支用 `feat/<slug>` / `fix/<slug>` / `docs/<slug>` / `chore/<slug>`，Conventional Commits；L 级改动（鉴权、proto 破坏性变更、TTL/存储策略、发布）需人工评审。

- 多 worker 同项目采用项目级单 active worker 租约（KV `project_lease.*`，TTL/CAS/epoch）：仅 owner 订阅拉取与 reconcile，standby 不消费；会话归属用 `session_worker_id`/`session_instance_id` 校验，换机器/实例必须从 Gitea 上下文重建，不跨机复用 OpenCode session；控制面 `ListWorkers`/`/api/workers` 返回 `project_leases` 与 `active_projects`。
- 项目支持 `primary_worker`/`standby_workers` 主备路由：primary 优先获取空闲/过期租约且不抢占活租约；standby 等待约 10s failover grace 后接管；`WorkerService.ReleaseProjectLease`（operator+）用于手动切回 primary，控制台项目页可配置主备并释放当前租约。
- 会话上下文 v1：worker 每轮 prompt 注入权威状态快照；`context_max_turns`（默认 20）与 `context_max_age`（默认 72h）以及 workflow 阶段切换触发确定性会话轮换（`ResourceState` 记录 context 元数据与轮换原因），不调用额外 LLM 摘要。
- 会话上下文 v2：`ResourceState.Checkpoint` 持久化有界结构化工作记忆（确定性更新、隐藏 marker 去除与 token/secret 脱敏），prompt 注入 `Persisted working checkpoint`；State API/REST 暴露 context 生命周期字段与 checkpoint；ResetSession 保留 checkpoint 并记录 `manual_reset`。
- 设计批准与 AI 自动认领（决策 46）：项目配置 `workflow.implementation`（控制面项目配置，默认关；需 publish.enabled）启用后，`status/design-approved` + 恰好一个 assignee 时 worker 确定性自动加 claim 标签/发 AI 认领评论/建分支实现/创建 assignee=负责人的 PR；无 assignee 等待、多 assignee fail closed；人类不需手写认领评论或 in-progress。
- 设计批准（决策 36）：review 阶段参与人人类明确评论确认设计时，worker 确定性同步 `status/design-approved` 并记录批准元数据/确认回复（无模型调用、不认领）；否定/疑问/修改请求仍走 design_review；手动标签仍有效。
- 项目接入套件 Phase 1（决策 37）：`ProjectService.GetWorkflowKit` 导出 AGENTS.md/SKILL.md/labels.json（模板有效版本 `v2-<内容哈希>`，含设计启动/确认/合并精确指令、摘要格式与状态卡 marker/只读流程指南规则，无密钥泄漏）；默认模板为 `go:embed` 文件（含研发流程指南 `workflow-guide.md.tmpl`，marker `v2-<内容哈希>`），平台配置 `workflow_kit_templates` 可平台级覆盖，`ConfigService` 提供模板查看/更新/预览/重置（admin/owner、校验、乐观锁、审计），控制台 `/settings`「平台设置→系统模板」可编辑并按项目预览；项目页「接入模板」可复制/下载；onboarding 按项目 marker 前缀复用并刷新旧版本 Issue，检查 `.gitea`/`.github` Issue/PR 模板；一键初始化缺失标签留待 Phase 2。
- PR 自动合并冷静期（决策 62）：`workflow.pr.auto_merge_delay` 默认 5m（0s 立即），仅无 review_label auto-merge 路径；单条 `forgeagent:merge-pending` 评论 + `ResourceState.MergePending`（含 schedule stream/seq）+ NATS JetStream Message Scheduling 独立 schedule stream；到期二次确定性校验后才合并，新评论/评审/head/CI/review label/高风险取消并原地更新评论、best-effort 删除未到期 scheduled source，旧 due 仍幂等 no-op。
- 工作流显式触发与延迟上下文（决策 63）：Issue 设计需显式 @机器人/slash + 启动/确认命令；PR `review_label` 仅显式 @机器人/slash 或指定评审人 `REQUEST_CHANGES` 自动触发 `pr_repair`，普通评论/COMMENTED/未寻址行内/APPROVED 不调模型，转存 `DeferredFeedback` 供下一次显式轮次参考；无 review_label auto-merge 人类评论/评审只取消 pending，不启动/重排期。
- 工作流可追溯引用（决策 64）：Issue 设计 r2+ 必须有 `## 本版修订摘要（rN）` 表（评论 #id/上一轮遗留/上一版设计引用 + 处理结果 + 设计章节），PR `pr_repair` 回复必须有 `## 本轮评审处理摘要` 表（触发评论/评审/行内 #id + 处理结果 + 文件/验证，无改动也说明），ID 不写入源码。
- 工作流正文状态卡（决策 65）：Issue 正文顶部维护精简 `forgeagent:design-summary`（首行合并轮次/批准与最新设计评论外链，附最近 8 轮历史链接且不重复当前最新轮），PR 描述顶部维护精简 `forgeagent:pr-review-summary`（head/最新修复回复外链/历史修复链接且不重复当前最新回复）；正文不复制摘要表，完整摘要留在评论；worker 将评论摘要中的 `评论/行内/评审 #id` 与 `§N` 确定性转为 Gitea 链接；仅替换 marker 内部、保留原文、失败不阻断流程。
- MCP 直接工具模式（决策 61）：OpenCode runtime MCP 注册 `codemode:false`，工具名 `<server>_<tool>`；session 仅按 `allowed_tools` 精确 allow，关闭时 deny `<server>_*`/`mcp__*`；`allowed_tools` 变化触发重新注册刷新工具目录。
- Issue 设计显式启动（决策 60）：`workflow.design.start_commands` 精确匹配 + 显式 `@机器人` 才 `design_start`；普通 @bot 评论走通用回复/澄清不进入设计；`confirm_commands` 仅评审阶段确认设计/进入开发，不新增独立开发启动命令。
- Issue 设计语义 Agent（决策 58）：`workflow.semantic_intent_enabled` 开启后精确确认命令优先；非精确 @bot 评论走 `design_agent` 统一上下文 + 严格 `FORGEAGENT_ACTION=modify_design|reply_only` 协议，MCP 模式按需只读读取；非精确永不确定批准；模型处理前发布「处理中」占位评论并原地编辑为最终回复。
- PR 语义 Agent（决策 59）：共享 `workflow.semantic_intent_enabled`；合并确认只认纯 `mergeCommandOnly`；非精确 @bot PR 评论走 `pr_repair` mandatory prompt（语义合并提示/冲突CI修复/否定条件澄清），无变更不追加发布后缀；模型处理前发布「处理中」占位评论并原地编辑为最终回复。
- 被忽略的 @机器人 回复（决策 57）：明确 @bot 的评论被忽略时，worker/relay 用确定性中文说明回复原因+建议（标准 delivery marker 幂等，不调模型）；coalesced 不回复、已执行动作不回复、合并拦截通知不重复。
- CI 状态 Webhook（决策 53）：Webhook 默认订阅 `status`；relay 忽略 pending、缓存 SHA→open PR、按 sha+context+state 15 秒去重，发布 `pr/status/<state>` 元数据事件；worker 以系统事件绕过参与人校验，只做确定性合并守卫（不调模型/不推进游标/无未处理反馈时合并），reconcile 仍兜底。
- 长任务重投去重（决策 54）：同 delivery 处理中重投只 `InProgress()` 不重复入 scheduler/不标 `coalesced`；pending 恢复跳过处理中；`coalesced` 占位 marker 可被真实结果替换。
- 投递跳过原因（决策 45/52）：processed marker 记录 reason 码（`workflow_handled: <detail>` 可带细节），历史 attempts/root 落 reason 并在控制台展示，旧记录回退 handled_without_reply；合并命令被守卫拦截时在 PR 维护单条 `forgeagent:merge-block` 原因通知评论（原地更新、合并后删除），仅合并命令触发。
- 投递详情入口（决策 44）：已移除 Gitea 投递原文查询弹窗与 Webhook 列表链接（RPC 保留 deprecated 空桩）；详情页只保留打开 Gitea 消息位置与 delivery ID 复制。
- 当前状态重放与定位元数据（决策 42）：event/proto 增加 `trigger_comment_id`；重放/重投递携带它，worker 回查 Gitea 当前状态并定位/告警缺失，prompt 注明内容来自 Gitea；不存 webhook body，历史详情明确提示重放基于当前状态。
- 可恢复忽略记录（决策 41）：`ignored_receipts` 只记录 `project_paused` 等白名单可恢复忽略，7 天自动清理；控制台接收审计页可在项目取消暂停后重新投递生成 `redeliver-...` accepted 事件（非 replay、不编辑旧回复）；其余忽略只保留 24h KV 审计与日志。
- 投递历史与尝试快照（决策 40）：仅 accepted 的已完成投递长期落 DB `delivery_records` + 只追加 `delivery_attempts`；重放只追加尝试快照并递增 `replay_count`，不新增根投递行，终态快照不可覆盖；控制台投递页拆在途/历史，`DeliveryService.ListDeliveries`/`GetDelivery`/`ReplayDelivery`；KV 事件/回复仍为短 TTL 缓存，投影器幂等同步，NATS-only 历史 `available=false`。
- 重放覆盖原回复（决策 38）：手动重放事件携带 `replay_of`/`reply_comment_id`，worker 校验目标为 bot marker 评论后 `EditComment` 原地覆盖（原评论缺失/404 回退新建、绝不编辑人类评论）；同 delivery 重试与 webhook 重投递仍跳过；设计轮次/设计确认重放不新增轮次并保留批准字段。
- 版本兼容（决策 39）：0.x 以 major.minor、1.x+ 以 major 为兼容线；同线低于服务端且不低于 `min_worker_version` 为 outdated 警告，低于最低版本/跨线为 unsupported 自动不可用（新 worker 不阻止启动，进入 observe-only 仅心跳模式：不连 NATS/不订阅/不抢租约/不处理任务；旧 worker 不支持 observe-only 仍被 403 停止；控制台显示在线·版本不兼容·不可调度）；`min_worker_version` 在 control/relay 配置同步，`available = online && !disabled && compatible`。
