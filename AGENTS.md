# AGENTS.md

面向编码代理与维护者的 **ForgeAgent** 工作指南。ForgeAgent 是面向 Gitea/Forgejo 等代码托管平台的自托管 AI Agent 网关：Go 三进程（`relay` / `control` / `worker`）+ NATS JetStream 事件流与 KV 状态 + React 纯静态 SPA 控制台（Vite + TypeScript + Ant Design + TanStack Query + Connect-Web）。

`CLAUDE.md` 只引用本文件；技能说明在 [`skills/forgeagent/SKILL.md`](skills/forgeagent/SKILL.md)；设计决策在 [`docs/decisions/`](docs/decisions/README.md)；前端与工程约定见 [`docs/architecture/tech-stack.md`](docs/architecture/tech-stack.md) 与 [`docs/process/workflow.md`](docs/process/workflow.md)。

多数改动由编码代理编写和评审。下面两节是规则，不是建议：[开工前必读](#开工前必读) 与 [质量门禁](#质量门禁)。违反其中任何一条的改动都不算完成。

## 开工前必读

1. 先读 [`docs/architecture/tech-stack.md`](docs/architecture/tech-stack.md)、[`docs/process/workflow.md`](docs/process/workflow.md) 和 [`docs/decisions/README.md`](docs/decisions/README.md)，涉及架构/API/流程的选择不要静默偏离既有决策；冲突时新增决策文件。
2. 修改 proto 契约前确认 `buf lint` / `buf generate` / `buf breaking`；生成的 `gen/` 与 `web/src/gen/` 提交到仓库，**不得手改**。
3. 修改控制面 API 时以 ConnectRPC 为准：proto 是唯一契约，Go handler 与 React 客户端都从生成代码工作；旧 REST handler 仅为兼容保留，新功能不要再加业务 REST。
4. 从最新 `main` 切短分支；多 Agent/多窗口并行时使用独立 worktree，主工作区保持干净 `main`。
5. 事件/状态改动必须同步考虑：JetStream 事件流 TTL、Ack/Nak/Term、DLQ、幂等回写、KV TTL 与清理；不要把 Gitea 已有的历史数据（Issue/评论/diff）复制进中间层。
6. 不提交密钥、`.env`、个人配置、`web/node_modules`、`web/dist` 或构建产物；前端只有 `VITE_` 前缀环境变量是公开的。

## 质量门禁

提交/推送前按顺序运行；任何一步失败都不得声称完成，也不得削弱或删除测试来变绿：

| 步骤 | 命令 | 失败意味着 |
|---|---|---|
| 1 | `task lint`（等价 `make lint`） | `buf lint`、`buf generate`、`buf breaking`（基线 `main`）或 `go vet ./...` 失败 |
| 2 | `task test`（等价 `make test`） | Go 单元/集成测试失败（含临时 `nats-server -js` 集成测试） |
| 3 | `task web`（等价 `make web`） | `web/` 的 Vitest、`tsc --noEmit` 或 Vite 静态构建失败 |
| 4 | `task check`（等价 `make check`） | 上述全部 + 生成物 `gen/`、`web/src/gen/` 漂移 |
| 5 | 涉及控制面/worker 行为时人工/真实 E2E 验证 | 真实 Gitea webhook + 本地 OpenCode + 本地 NATS 全链路失败 |

- 生成 proto 需要 `buf`、`protoc-gen-go`、`protoc-gen-connect-go`、Node 与 `web/node_modules`（先 `cd web && npm install`）。
- 测试中临时 NATS 找不到 `nats-server` 会明确 `t.Skip`；跳过不等于通过。关键改动应在有本地 NATS 的环境跑过。
- 报告实际跑过的步骤，未运行就写“未运行”；不要暗示全绿。
- 修改决策/流程/目录后同步更新 `AGENTS.md`、`skills/forgeagent/SKILL.md` 与对应文档。

## 硬规则（违反即缺陷）

- **Worker 版本兼容（决策 39）**：服务端按 SemVer 兼容线判定 worker 版本（`0.x` 以 `major.minor` 为兼容线，`1.x+` 以 `major` 为兼容线）；同线且 `>= min_worker_version` 但低于服务端版本为 `outdated`（Bootstrap/心跳警告、仍可用），低于最低版本、跨兼容线或版本非法为 `unsupported`（Bootstrap/心跳返回升级错误、新 worker 不阻止注册，进入 observe-only 模式（仅心跳、不连 NATS/不订阅/不抢项目租约/不处理任务，界面显示在线·版本不兼容·不可调度·仅心跳观察）；不支持 observe-only 的旧 worker 仍因 403 停止心跳）。`control.json` 与 `relay.json` 的 `min_worker_version` 默认 `0.3.0` 且需同步；`available = online && !disabled && compatible`，人工 `disabled` 不被版本自动改写；总览/虚拟员工/项目页展示警告与不可用状态，路由只使用 `available` worker。
- **PR 自动合并冷静期（决策 62）**：`workflow.pr.auto_merge_delay`（默认 `5m`，`0s` 立即）仅作用于无 review_label 的 auto_merge 路径；满足条件后维护单条 `forgeagent:merge-pending` 评论并持久化 `ResourceState.MergePending`（含 schedule stream/seq），经 NATS JetStream Message Scheduling 独立 schedule stream（`allow_msg_schedules`）在 deadline 投递 `merge.due` 唤醒；到期必须重新读取 KV 状态并执行完整确定性守卫后才合并（不调模型），等待期间新参与人评论/评审/head 变化/CI 失败/review label/高风险均取消、原地更新评论并 best-effort 删除未到期 scheduled source，旧 due 幂等 no-op，reconcile 兜底过期 pending。
- **工作流显式触发与延迟上下文（决策 63）**：Issue 设计只认显式 `@机器人`/slash + 启动/确认命令；PR `review_label` 仅显式 `@机器人`/slash 反馈或指定评审人的 `REQUEST_CHANGES` 自动触发 `pr_repair`，普通评论/`COMMENTED` 评审/未寻址行内评论/`APPROVED` 评审不调用模型，写入脱敏限长的 `ResourceState.DeferredFeedback` 并在下一次显式轮次注入后清除；无 `review_label` auto-merge 路径人类评论/评审只取消 pending，不启动/重排期，排期仅由 status/state/label/reconcile/due 驱动。
- **工作流可追溯引用（决策 64）**：内置 mandatory prompt 要求 Issue 设计 r2+ 以 `## 本版修订摘要（rN）` 表逐条引用 `评论 #<id>`/上一轮遗留项与 `上一版设计：r<N-1>（评论 #<id>）`，标注 `已采纳/部分采纳/暂不采纳（原因）/待确认` 与设计章节；PR `pr_repair` 回复以 `## 本轮评审处理摘要` 表引用触发 `评论/评审/行内 #<id> path:line` 并映射处理结果与受影响文件/验证，无代码改动也需说明；ID 引用不写入源码；延迟上下文仅在当前显式请求涉及时纳入。
- **工作流正文状态卡（决策 65）**：Issue 设计流程在正文顶部维护精简 `forgeagent:design-summary` 状态卡（首行合并轮次/批准状态与最新设计评论外链，附最近 8 轮历史链接且排除当前最新轮与已单列已批准评论），PR `pr_repair` 在描述顶部维护精简 `forgeagent:pr-review-summary` 状态卡（当前 head/最新修复回复外链/历史修复链接，历史排除当前最新回复）；正文不复制修订摘要/处理摘要表，完整摘要留在 canonical 评论；只替换 marker 内部、保留人类原文，marker 异常 fail-safe 跳过，更新失败只告警；引用 token 在设计/修复评论摘要发送前和状态卡链接中由 worker 确定性转为评论/PR 链接（`评论/行内 #id`、`评审 #id` PR 页面、`§N` 指向本轮评论），缺 URL/ID 时保留纯文本。
- **MCP 直接工具模式（决策 61）**：OpenCode 运行时 MCP 注册固定 `codemode: false`，工具以 `<server>_<tool>` 直接暴露；ForgeAgent session 仅按员工 `allowed_tools` 精确 allow `<server>_<tool>`（服务端未 `-r`/`-S` 也不越权调用写工具），关闭时 deny `<server>_*` 与 `mcp__*`；`mcpConfigHash` 纳入排序后的 `allowed_tools`，白名单/工具同步变化会重新注册 MCP server 刷新工具目录。
- **Issue 设计显式启动（决策 60）**：`workflow.design.start_commands`（默认 `start-design`/`design-start`/`/design`/`进入设计`/`开始设计`/`启动设计`）要求显式 `@机器人` + 整句归一化精确匹配才进入 `design_start`；普通 `@机器人` 评论（如“没效果”）不再自动进入设计，改走通用回复/澄清且不加设计标签/轮次；已有 `confirm_commands` 仅设计评审阶段确认设计/进入开发，自动实现仍由 `workflow.implementation` + 单一 assignee + publish 决定；触发标签与手动重放保留。
- **Issue 设计语义 Agent（决策 58）**：项目 `workflow.semantic_intent_enabled`（默认关）开启后，Issue 设计评审阶段精确 `confirm_commands` 仍先确定性批准；非精确 `@机器人` 评论走 `design_agent` 统一上下文（MCP 模式按需只读读取；inline 模式用注入上下文），agent 必须输出 `FORGEAGENT_ACTION=modify_design|reply_only` 协议：modify 创建新设计轮次不批准/不改标签，reply_only 只发普通回复不改设计；格式错误同会话纠正重试，失败重试不静默；agent 不得批准/加标签/认领/实现。所有模型处理的 @bot 任务在调用 OpenCode 前发布「处理中」占位评论并最终原地编辑为最终回复（`forgeagent:placeholder` marker + `ResourceState.ReplyPlaceholderID` 幂等复用）；设计流已有占位不重复创建。
- **PR 语义 Agent（决策 59）**：`workflow.semantic_intent_enabled` 开启后，PR 合并确认只认纯 `merge_commands`（`mergeCommandOnly`，禁止子串包含/夹带修改/否定误确认）；非精确 @bot 评论进入 `pr_repair` 并追加 mandatory prompt：语义接近合并只提示精确命令不改代码，冲突/CI/代码修改正常修复，否定/暂缓/条件/不明确只回复或澄清；agent 不得合并/force-push；无实际变更的回复不追加发布后缀。所有模型处理的 @bot 任务在调用 OpenCode 前发布「处理中」占位评论并最终原地编辑为最终回复（`forgeagent:placeholder` marker + `ResourceState.ReplyPlaceholderID` 幂等复用）；设计流已有占位不重复创建。
- **被忽略的 @机器人 回复（决策 57）**：用户评论明确 @ 机器人账号/配置 mention 名且事件最终被忽略/跳过时，除平台记录原因外必须在 Gitea 原评论线程回复确定性中文原因与建议（不调用模型）；`coalesced` 由后续事件接管不回复，`ActionTaken`（合并成功/高风险升级）不视为忽略，已有合并拦截通知不重复回复；同一 delivery 用标准隐藏 marker 幂等；项目暂停由 relay 在入口忽略前尽力回复（worker 收到暂停前事件时补发）。
- **CI 状态 Webhook（决策 53）**：项目 Webhook 订阅包含 Gitea `status` 事件；relay 只处理 `success/failure/error`（忽略 `pending`），按 `project+sha` 缓存把 commit SHA 解析为 open PR（失败返回 502，无 PR 忽略），按 `project+sha+context+state` 15 秒去重后发布 `domain=pr/kind=status/action=<state>` 元数据事件；worker 将 status 作为系统事件绕过参与人校验，只执行确定性 PR 合并守卫（不调用模型、不消费评论/评审游标、不写 PR 评论；有未处理参与人反馈时跳过合并并等待正常事件），满足评审人确认 + checks success + mergeable 即自动合并；保留 reconcile 兜底。
- **投递跳过原因（决策 45/52）**：worker 对 accepted 但无回复的终态投递通过 processed marker 写入原因码 `not_triggered/project_paused/repo_mismatch/resource_not_found/unconfigured_project/workflow_handled`（`MarkProcessedByReason`，兼容旧 `MarkProcessedBy`），其中 `workflow_handled` 可带确定性细节 `workflow_handled: <detail>`（如 `no designated reviewers` / `checks not successful: failure`）；历史投影落 `delivery_attempts.reason` 与 `delivery_records.latest_reason`（migration 0010），历史列表/详情/尝试快照展示中文原因；旧 worker 无原因回退 `handled_without_reply`。合并命令被合并守卫拦截时，worker 另在 PR 维护**单条**原因通知评论（稳定标记 `forgeagent:merge-block pr=<number>`，后续合并命令原地更新、合并成功后删除），仅合并命令评论触发，push/check 等事件不反复写评论；已发布原因通知评论的投递视为有回复。
- **投递详情入口（决策 44）**：实际 Gitea 实例不支持 webhook delivery 查询 API，已移除详情页投递原文弹窗/静态 Webhook 列表链接与 Gitea 客户端实现（`GetGiteaWebhookDelivery` RPC 保留 deprecated 空桩返回 unimplemented 以兼容 proto）；详情页只保留「打开 Gitea 消息」直达原始 Issue/PR/评论与可复制的 delivery ID，ForgeAgent 不存 webhook body。
- **当前状态重放与定位元数据（决策 42）**：不保存 webhook body/评论正文/diff/prompt 到历史或 receipt；正常投递与重放均只传触发元数据，worker 必须回查 Gitea 当前 Issue/PR/评论/diff 后评估；事件含 `trigger_comment_id`（评论类 webhook 元数据，重放/重投递从历史根记录或 URL 锚点恢复），worker 拉取后定位该评论，缺失记录 WARNING 并继续当前状态重评，prompt 注明内容来自当前 Gitea；控制台历史详情/重放按钮提示「基于 Gitea 当前状态重新评估，可能与原始 webhook 时刻不同」；重放不通过 delivery ID 反查 webhook 历史。
- **可恢复忽略记录（决策 41）**：`ignored_receipts` 只记录白名单可恢复的 relay 忽略（当前仅 `project_paused`，relay 归一化后保留元数据写入 KV 审计），不存 payload/正文/密钥，按 `received_at` 7 天自动清理、不手工删除；`DeliveryService.ListIgnoredReceipts`（viewer+）与 `RedeliverIgnoredReceipt`（operator+）在项目解除暂停后生成新的 `redeliver-...` accepted 投递（`replay=false`）并标记 receipt `redelivered`，重复投递返回 `failed_precondition`；不可恢复忽略（bot/unsupported/duplicate/验签失败等）仍只保留 24h KV 接收审计与日志，不写 DB、不支持重放。
- **投递历史与尝试快照（决策 40）**：关系型数据库模式下仅 `status=accepted` 的已完成投递落 `delivery_records`（`project_id + delivery` 唯一，不可变身份 + 最新摘要）与只追加的 `delivery_attempts`（首次处理/手动重放/DLQ 重放各一条元数据快照，终态不可覆盖；重放不新增根记录，只追加 attempt 并递增 `replay_count`，同一投递有 queued/processing 尝试时拒绝并发重放；失败重放保留之前成功尝试与评论映射）。控制面每 2 秒并把 KV 事件/回复/processed/DLQ 幂等投影到历史；`DeliveryService.ListDeliveries`/`GetDelivery`/`ReplayDelivery` 为唯一 API（NATS-only 返回 `available=false`）；历史只存处理元数据，不存 webhook 原文、评论正文或密钥。
- **重放覆盖原回复（决策 38）**：控制面手动 `ReplayEvent`/`ReplayDLQ`（含兼容 REST）生成新 delivery 事件并携带 `replay_of` 与从 `ReplyRecord` 解析的 `reply_comment_id`；worker 仅对含 `forgeagent:v1` marker 且作者为项目 bot 账号的评论执行 `EditComment` 原地覆盖，正文带新 `delivery` 与 `replay_of=<root>`；目标缺失/404 回退新建，编辑失败不得静默追加重复评论，人类评论（含伪造 marker）绝不覆盖；同一 delivery 自动重试与 webhook 重投递仍按 processed/marker 幂等跳过，不进入编辑路径；设计轮次重放不递增 `design_round`，设计确认重放保留批准审计字段。
- **项目接入套件（决策 37）**：`ProjectService.GetWorkflowKit`（viewer+）按项目配置只读导出 `AGENTS.md` 规范片段、`.opencode/skills/forgeagent-workflow/SKILL.md` 与 `labels.json` 标签清单（有效版本 `v2-<内容哈希>`，含设计启动/确认/合并精确指令、决策 64/65/66 的摘要格式/状态卡 marker/只读流程指南规则，禁止输出 token/secret）；默认模板 `go:embed` 在 `internal/control/templates/workflow-kit/`（含研发流程指南 `workflow-guide.md.tmpl`），平台配置 `settings.Document.workflow_kit_templates` 可覆盖系统模板（`ConfigService.Get/Update/Preview/ResetWorkflowKitTemplates`，admin/owner，`text/template` 校验预览/乐观锁/审计，marker 自动注入；控制台 `/settings`「平台设置→系统模板」）；控制台项目页「接入模板」弹窗支持查看/复制/下载，不直接修改目标仓库；onboarding 复用按项目 marker 前缀匹配旧模板版本并刷新正文，接入文件检查覆盖 `.gitea`/`.github` Issue/PR 模板；一键初始化缺失标签属于后续 Phase 2。

- **设计批准与 AI 自动认领（决策 36/46）**：`status/needs-design-review` 阶段项目参与人人类明确评论确认设计（非否定/疑问/修改请求）时，worker 确定性同步 `status/design-approved`、移除 review/in-progress、记录 `approved_by/at/round/comment_id/design_comment_id` 并发布确认回复；不调用模型、不自动改 assignee，人类手动添加标签继续有效，AI 不得自行推断批准。项目配置 `workflow.implementation` 启用后（需 `publish.enabled`；控制面项目配置，非 worker 本地），只要 `status/design-approved` + 恰好一个 assignee + 无冲突认领 + 幂等/单写者守卫通过，worker 即自动加 claim 标签（默认 `status/in-progress`）、发 AI 认领评论、建分支/worktree、实现并创建 assignee=负责人的 PR（Closes #N，按 `workflow.pr` 评审/合并）；无 assignee 停在 design-approved；多 assignee/冲突 fail closed；人类不再手写认领评论或手动加 `status/in-progress`；重放确认评论用 `trigger_comment_id` 走确定性 design_approve 并衔接自动认领。

- **会话上下文 v2**：`ResourceState.Checkpoint` 为有界结构化工作记忆（目标/阶段/最近回复/发布状态/预留列表），每轮与 workflow 里程碑确定性更新并脱敏、限长；fresh/复用 prompt 注入 `Persisted working checkpoint`；`StateService.GetState` 与 `/api/state` 暴露 context 字段与 checkpoint，冲突时以 Gitea 当前状态为准。

- **会话上下文 v1**：复用 OpenCode session 时每轮 prompt 注入权威状态快照（当前 Gitea 状态/labels/assignees/workflow 阶段/最近回复/发布信息），并按 `context_max_turns`、`context_max_age`、workflow 关键阶段切换确定性轮换会话；上下文元数据保存在 `ResourceState`，轮换走 fresh prompt 从 Gitea 恢复，不依赖模型自身压缩。

- **Gitea 是权威数据源**：Issue/PR、评论正文、标签、diff、会话历史以 Gitea 为准；ForgeAgent 只保存元数据、最小协调状态、会话指针与有限 TTL 的死信/观测缓存。
- **事件只带元数据**：`forgeagent.v1` 事件不得包含评论正文、标题、diff、分支名、token/secret；正文由 worker 回查 Gitea。
- **凭据隔离**：项目 Gitea 凭据只在线配置：`token` 供控制面管理 webhook；`bot_token` 供 worker 后端 Gitea 操作（缺省回退 `token`）；`webhook_secret` 与 Gitea webhook 配置一致。项目级 `*_env`（`token_env`/`bot_token_env`/`webhook_secret_env`）已移除，proto 仅保留 deprecated wire 占位且服务端忽略；响应中 secret 字段清空，仅返回 `*_set`；日志不得输出 token/secret/password。Agent 注册 token 只存 SHA-256 哈希，明文仅在创建/轮换响应返回一次；进程级凭据（`worker_token_env`、`nats_password_env`、`admin_password_env`、`opencode.password_env`）仍走环境变量引用；禁止把真实密钥写入仓库。
- **长任务重投去重（决策 54）**：worker `onMessage` 按 `project:delivery` 记录处理中集合，同一 delivery 处理中收到 JetStream 重投只 `InProgress()` 延续 AckWait，不再进入 scheduler、不触发 pending 替换与 `coalesced` 标记；`recoverPending*` 跳过处理中的 delivery；`MarkProcessedResult` 允许真实最终结果替换 `coalesced` 占位 marker，真实 marker 仍不可变。
- **至少一次 + 幂等**：JetStream WorkQueue 事件流 + durable consumer；worker 成功 Ack，失败 NakWithDelay，达到 max_deliver 或事件 TTL 过期进入 DLQ。回写 Gitea 使用稳定 message ID 与隐藏标记 `<!-- forgeagent:v1 delivery=... msg=... worker_id=... -->`，重复重试不得重复评论。
- **Gitea 账号与虚拟员工标注**：一个项目共用一套 Gitea bot 账号/凭据（暂不支持 Agent 级账号双模式）；worker 回写评论顶部显示虚拟员工可见标注（`> 🤖 虚拟员工：\`<worker_id>\`` + 角色）、PR 标题追加 `[<worker_id>]`、PR 正文含 `Virtual employee`、提交信息含 `Virtual-Employee: <worker_id>` trailer；隐藏 marker 含 `worker_id` 用于审计但对 `delivery`/`msg` 保持兼容。
- **多项目隔离**：webhook 按项目路由 `/hooks/{project}`，事件 subject/consumer/KV key 都带 project；payload repo 必须匹配项目配置；禁止跨项目误投。
- **上游平台预留**：`Project.provider` 标识上游 Git 平台，空值归一化为 `gitea`（`forgejo` 兼容映射到 `gitea` 适配器）；当前只启用 Gitea/Forgejo 兼容实现，其他值校验失败。事件事件/资源 key/consumer filter 读取项目 provider，避免后续扩展 GitHub/GitLab 时迁移已有项目数据。
- **机器人账号**：`bot_username` 忽略该账号的评论防止自循环，并自动作为 Gitea `@<bot_username>` 提及触发词；分配/审核触发也以该账号为准。
- **回复有效性**：OpenCode 返回原始 tool-call 标记（DSML/XML invoke/function_call 等）时不得发到 Gitea，worker 必须请求纯文本修正，仍失败则报错重试/DLQ。
- **AI 风控（决策 19/20）**：worker 默认启用 guardrails（`max_concurrent_turns=2`、`min_trigger_interval=30s`、`max_triggers_per_minute=30`、`max_triggers_per_day=500`、`max_consecutive_failures=5`、`cooldown=10m`）；虚拟员工配置页面通过 `AgentSettings.Guardrails` 在线维护并热加载；worker 本地配置为硬上限，Agent 只能更严格；项目配置页面支持 `paused` kill switch 与项目级 `guardrails`（存平台文档，worker/relay 热加载），项目级共享计数/并发槽/熔断在配置关系型数据库时由 `project_guard_states`/`project_guard_slots`/`project_guard_resources`/`project_guard_deliveries` 表在事务内锁定项目状态行原子更新（`internal/database/guardrails.go`，migration 0005），worker 经 `WorkerService.Bootstrap` 的 `guardrails_backend=database` 发现后调用 `WorkerService.AdmitProjectGuard`/`ReleaseProjectGuard`/`RecordProjectGuardSuccess`/`RecordProjectGuardFailure`（handler 校验 worker bearer token 与 `worker_id`，控制面时钟为准）；未配置 DB 的 NATS-only 部署继续用 JetStream KV `<prefix>_guardrails` 桶 CAS 回退，`state_store=file` 无共享项目计数；触发前准入，超限/冷却记录日志并安全结算 delivery（不调用模型、不重复触发）；同一 delivery 重试不重复计费但受冷却约束；连续失败达到阈值按项目熔断冷却，成功后重置；`guardrails.disable=true` 可显式关闭。
- **TTL 与容量**：审计/已处理/回复/inflight/DLQ 必须有界；`events`/`replies` 是可选观测缓存，不是长期历史库；`resources`/`pending`/`agents` 不设 TTL（丢了会破坏会话映射、待处理事件或 worker 身份），需显式清理/归档策略。
- **关系型 DB（决策 21/22）**：控制面可选 `database.driver=sqlite|postgres` + `dsn`/`dsn_env`，使用 ant ORM 与 embedded plain-SQL migrations；DB 冷数据（users/agents/控制台会话 sessions/平台配置快照历史/规范化项目与 Agent 配置投影 `project_configs`/`agent_configs`/项目级共享风控 `project_guard_states`/`project_guard_slots`/`project_guard_resources`/`project_guard_deliveries`/审计/用量），平台配置 DB 主读写（`Store.SavePlatformConfig` 单事务写快照、规范化投影和 `platform_projection_states` 投影游标，业务 handler 不双写 KV；控制面只读 DB，后台投影器按精确 revision 幂等推送 KV 并自愈重建），KV 继续保持事件流与协调状态（未配置 DB 时平台配置与项目风控走 KV）；规范化表与投影游标在 `Store.SavePlatformConfig` 同一事务内随平台保存重建/更新并记录 revision，仅存 `*_set` 标记不复制 secret，启动从快照/旧库自动回填；Agent 写 DB 后镜像 KV 供 relay 心跳鉴权；会话在 DB 模式写 `sessions` 表（启动一次性迁移 KV 未过期会话并清理 KV，读取懒删过期 + 启动/每 10 分钟 sweep），KV sessions 仅 NATS-only 兼容；配置/用户/Agent/webhook/运维变更通过 `Server.audit` 自动写 `audit_records`（actor/action/resource/detail 仅元数据，不写 secret，失败只记日志不回滚）；注册 worker 每轮通过公开的 `WorkerService.ReportUsage`（handler 校验 worker bearer token 与 worker_id）best-effort 上报耗时与可选 token 用量，DB 模式按 `worker_id+delivery` 幂等写入 `usage_records`（含 `model`，migration 0003），NATS-only 返回 `recorded=false` no-op，上报失败不影响回复/delivery；`UsageService.ListUsage`（viewer+）按 project/worker_id 过滤返回明细与全量匹配行的聚合 totals，NATS-only 返回 `available=false`，控制台 `/usage` 页面展示汇总卡与明细分页；`AuditService.ListAudit`（admin/owner）按 actor/action 过滤返回审计记录，NATS-only 返回 `available=false`，控制台 `/audit` 页面展示；`ConfigService.ListConfigRevisions`（admin/owner）返回 `platform_revisions` 最近快照的脱敏摘要（项目/虚拟员工与 `*_set` 标记，不含凭据明文），NATS-only 返回 `available=false`，控制台 `/revisions` 页面展示；`WorkerService` 的 `AdmitProjectGuard`/`ReleaseProjectGuard`/`RecordProjectGuardSuccess`/`RecordProjectGuardFailure`（公开路径 + handler 校验 worker token/`worker_id`）在 DB 模式下提供事务级共享项目风控，Bootstrap `guardrails_backend` 告知 worker 使用 `database` 或回退 `kv`，NATS-only 返回 `available=false`；CI backend job 使用 PostgreSQL service + `FORGEAGENT_TEST_POSTGRES_DSN` 运行真实 PG 集成测试；配置 DB 空时自动从 KV 迁移，未配置 DB 时保持 NATS-only 兼容并跳过审计。Platform config 快照含项目凭据，DB 备份/权限按敏感数据保护；改模型后必须用 `cmd/forgeagent-migrate` 重新生成并提交 SQLite/PostgreSQL migrations。
- **认证与脱敏**：控制面除 `/healthz`、`AuthService.Login`、`SystemService.Health`、`WorkerService.Bootstrap`、`WorkerService.ReportUsage`、项目风控 4 个 `WorkerService` RPC（`AdmitProjectGuard`/`ReleaseProjectGuard`/`RecordProjectGuardSuccess`/`RecordProjectGuardFailure`，均 handler 内校验 worker bearer token 与 `worker_id`）与静态 SPA 入口外全部要求认证；默认 owner 仅在用户桶为空时由配置 `admin_user` + `admin_password(_env)` 创建；密码只存 bcrypt 哈希，会话只存 token 的 SHA-256（DB 模式 `sessions` 表，NATS-only 模式 KV sessions）；Connect 未认证返回 `unauthenticated`，无权限返回 `permission_denied`；旧 REST 同步角色校验；禁止把内部错误原文或驱动错误返回给客户端。relay 心跳必须校验 Agent bearer token 与 `worker_id` 绑定，禁用/删除/轮换后旧 token 立即失效；worker 使用 JetStream KV 单实例租约（同一 `worker_id` 重复启动失败），心跳收到 401/403 时必须自动停止运行，避免旧实例继续消费事件。 同一项目支持显式 `primary_worker`/`standby_workers` 主备路由（standby 需等待 primary failover grace；不抢占存活租约；手动 `ReleaseProjectLease` 切回 primary），并采用项目级单 active worker 租约（`project_lease.*` KV + CAS/epoch/TTL），仅 owner 订阅拉取/reconcile，standby 不消费；`ResourceState` 记录 `session_worker_id`/`session_instance_id`，归属不匹配或接管后从 Gitea 上下文重建会话并记录原因；完整资源级粘滞路由（Phase 2）另行推进。
- **用户与角色**：owner（用户管理 + 全部操作，含删除项目）、admin（项目/凭据/规则/Webhook + Agent 管理 + 运维操作，不能管用户/删项目）、operator（查看 + CheckBot/重放/DLQ 删除/重置会话/忘记 worker）、viewer（只读）；Agent 注册表、token 与虚拟员工配置（负责项目、默认模型、能力角色 viewer/committer，editor 预留）仅 owner/admin 管理；能力角色必须映射到 `tool_profile`/`permissions`/`publish` 并在保存时校验项目 bot token 的 Gitea 实际权限取交集，同一项目上的 worker 角色必须一致，禁止只做展示标签；至少保留一个启用 owner；禁用/改密/改角色吊销该用户全部会话；所有权限必须在服务端 Connect handler 与旧 REST 校验，前端隐藏只是体验。
- **proto 契约**：新增字段保持 wire 兼容；破坏性变更必须走 L 级人工评审；请求校验在 handler/服务层完成，错误统一映射到 Connect Code。
- **评审闭环（决策 32）**：项目可选 `workflow` 配置（proto `Project.workflow = 25`，默认关闭）：项目参与人（非机器人，协作者/作者/assignee/评审人）校验；Issue 设计多轮由 worker 确定性管理 `status/design-in-progress`/`status/needs-design-review`（占位评论原地编辑、跨轮新增 rN、`status/design-approved` 由人类手动或参与人确认评论触发 worker 同步）、PR 评审修复复用原 PR head 分支 worktree、全部指定评审人确认当前 head + checks success + 无 Request changes 后 guarded squash merge（无需人评审的 M/S 且未命中高风险路径且 `auto_merge` 可自动合并），合并后清理分支/关联 Issue/锁标签；合并/标签/权限守卫必须在 Go 代码中执行，不能交给 LLM。
- **前端**：React 19 + TypeScript + Ant Design + TanStack Query + Connect-Web；用户文案统一走 `src/lib/i18n.ts` 的 zh-CN 资源，Connect 错误码经 `src/lib/errors.ts` 映射（不回显服务端原文）；加载/错误/空态使用共享 `PageLoading`/`PageError`/`EmptyState`/`AsyncView`；不要引入 Tailwind 或第二套样式体系。
- **项目凭据在线配置**：控制台↔Gitea API 的全局凭证使用进程环境变量 `GITEA_TOKEN`（`.env` 配置一次，项目页面不展示 Operator Token，保存项目时同步投影到平台文档 `token` 供 worker 回退）；项目页面仅在线配置 `bot_token` 与 `webhook_secret`，存入内部 KV 平台配置（响应始终脱敏）；进程级密钥（NATS 密码、admin 密码、worker token、OpenCode 密码）仍走环境变量引用；配置文件示例不得写入真实密钥。

- **身份与本地配置边界**：worker 工作目录即启动命令所在目录（cwd）；显式 `worker_id` 优先，否则在 cwd 生成/复用 `.forgeagent-worker-id`（0600），重启后仍能匹配平台文档 `workers[worker_id]`，不再使用 `主机名-pid`。`worker.json` 只保留进程/机器级 bootstrap 参数与凭据，控制面只改共享平台文档，不回写 `worker.json`。配置 `control_url` + `worker_token_env`（优先）/`worker_token` 为注册模式：启动时调用 `WorkerService.Bootstrap` 获取共享连接参数；负责项目、默认模型与能力角色统一在 Agent 创建/编辑处维护，由平台文档 `workers` 投影热下发，worker 本地不再配置这些字段；无 `control_url` 的旧手写配置保留本地兼容模式并输出警告。

## 目录布局

| 路径 | 放什么 |
|---|---|
| `cmd/forgeagent-relay/` | webhook 入口、验签、归一化、JetStream 发布、worker 心跳入口 |
| `cmd/forgeagent-control/` | 控制面入口：ConnectRPC + 兼容 REST + 可选静态 SPA 托管 |
| `cmd/forgeagent-worker/` | worker 入口：消费事件、触发判定、OpenCode 编排、回写 Gitea |
| `cmd/forgeagent-migrate/` | ant 迁移 CLI：生成/应用/检查 SQLite 与 PostgreSQL 迁移 |
| `internal/event/` | `forgeagent.v1` 元数据事件模型、subject 生成、校验 |
| `internal/eventstream/` | JetStream stream/consumer 管理、Publisher、MsgId 去重、inflight journal |
| `internal/auth/` | 控制台角色（owner/admin/operator/viewer）、bcrypt 密码哈希、会话 token、请求 principal context |
| `internal/gitea/` | HMAC 验签、webhook 归一化、Gitea REST v1 客户端（Issue/评论/diff/hook/CurrentUser） |
| `internal/opencode/` | OpenCode v2 HTTP 客户端（session/prompt/wait/message、泄漏检测） |
| `internal/settings/` | 共享平台配置 `Project`/`Triggers` 与归一化 |
| `internal/relay/` | relay HTTP server、内存去重、KV 协调数据、webhook 处理 |
| `internal/worker/` | 配置、触发、prompt、supervisor、心跳、reconcile、JetStream 消费 |
| `internal/state/` | KV 存储抽象与实现、pending/deliveries/workers/events/replies/inflight/DLQ/users/sessions/agents、配置 watch、文件 fallback |
| `internal/database/` | 关系型控制面存储（ant + SQLite/PostgreSQL）：模型、配置、embedded migrations、users/agents/sessions/平台快照/审计/用量 Repository |
| `internal/control/` | 控制面 Server、项目/规则 CRUD、Connect handlers、webhook/bot 校验、重放、DLQ、旧 REST 兼容 |
| `internal/scheduler/` | 资源 key 串行调度、重试退避、完成回调 |
| `proto/forgeagent/v1/` | 唯一 API 契约（Protobuf + Connect services） |
| `gen/`、`web/src/gen/` | `buf generate` 的 Go / TS 产物，提交仓库，不手改 |
| `web/` | Vite + React 静态 SPA 控制台：`src/pages`、`src/features`、`src/components`、`src/lib`、`src/gen` |
| `config/*.example.json` | 脱敏配置示例 |
| `docs/architecture/`、`docs/process/`、`docs/decisions/` | 技术栈、协作流程、设计决策 |
| `skills/forgeagent/SKILL.md` | 教编码代理在本仓库工作的技能说明 |
| `Taskfile.yml` / `Makefile` | 统一工程命令入口（task 为主，make 兼容） |
| `.github/` | GitHub Actions CI、Issue/PR 模板 |

## 容易出错的地方

- **JetStream 状态**：`WorkQueuePolicy` + `FilterSubject` 的 durable consumer 名字含 project/domain；修改命名或 stream TTL 需兼容已有 stream/consumer。TTL 变更要处理已存在 KV 桶（当前 `OpenKV` 只确保创建，不会自动更新旧桶配置）。
- **重放与幂等**：`replay=true` 强制触发；回放生成新的 `replay-...` delivery；原 DLQ 记录保留直到显式删除；隐藏标记基于 delivery，不要改成非稳定 ID。
- **Bot 账号**：`bot_username` 支持 `@name`/`name`，归一化去前导 `@`；`bot_token` 优先于 `token`；控制面 PUT 空/掩码密钥保留旧值；项目级 `*_env` 已移除，旧 KV 文档只保留其中的字面量字段，纯 env 配置需在控制台重新在线填写。
- **触发边界**：`@agent` 不能匹配 `@agents`/`x@agent`；`/agent` 需行首/空白后；标签大小写不敏感去重；`@<bot_username>` 自动触发无需写入 `mention_names`。
- **OpenCode 回复**：assistant `text` 可能包含 DSML/XML 工具调用泄漏；必须拒绝并有界修正；无法解析 session 404 时重建 fresh session。`/wait` 必须使用无 ResponseHeaderTimeout 的长连接 client（由 `wait_timeout` 控制）；prompt 消息 ID 按 `key + delivery + sessionID` 派生，同会话重试幂等、重建会话换新 ID；HTTP 409 durable conflict 视为已发送并继续等待结果。
- **proto/Connect**：connect-go v2 handler 签名是 `func(ctx, *Req) (*Resp, error)`；`connecthttp.Mount` 与 `GET /` 模式冲突时使用 `GET /{$}`；未认证 Connect 响应需返回 `{"code":"unauthenticated",...}`；生成物漂移检查会失败。
- **前端**：`web/dist` 不提交；生产可由 Nginx/CDN 托管或设置 `control.json` 的 `web_dir` 让 Go 托管；开发用 `npm run dev`（Vite 代理到 18788）。不要在组件中硬编码中文文案或展示服务端原始错误。
- **Git 与 PR**：短分支、Conventional Commits、合并前 rebase；禁止对 `main` 强推；L 级改动（鉴权、proto 破坏性、TTL/存储策略、发布）必须人工评审。

## 约定

- **代码风格**：Go 用 `gofmt`；提交前只格式化改过的文件，不顺手重排全仓；导出标识符写清职责与错误语义；注释中英文与所在包一致。
- **错误处理**：Connect handler 返回 `connect.NewError(connect.Code*, msg)`；未知内部错误记日志并返回泛化消息，绝不返回驱动/上游原文或 secret；HTTP 兼容层保持 4xx/5xx 语义。
- **测试**：修 bug 先写失败测试；单元测试不依赖外部服务；需要真实依赖的集成测试缺环境时显式 `t.Skip` 并在验证说明注明；新增 API 同时补 proto/Go/前端类型检查。
- **决策**：在两种行为间做选择、改变 API/TTL/存储/权限/流程约定时，在 `docs/decisions/` 新增下一个编号文件，更新 `README.md` 索引；不重写旧决策原文，用 `amended`/`superseded` 标记。
- **文档同步**：改架构/选型同步 `docs/architecture/tech-stack.md`；改流程同步 `docs/process/workflow.md`；改门禁/目录同步 `AGENTS.md` 与 `skills/forgeagent/SKILL.md`。
- **Git 与 PR**：分支 `feat/<slug>`、`fix/<slug>`、`docs/<slug>`、`chore/<slug>`；Conventional Commits；PR 按 `.github/PULL_REQUEST_TEMPLATE.md` 写目标/验收/设计/验证/风险；S/M/L 风险分级见 `docs/process/workflow.md`。
- **不确定时先查源码、proto 与决策**，不要用其他项目经验猜接口。
