# 架构说明

## 1. 目标与设计原则

`forgeagent` 是一个通用的人机协作 Agent 网关（当前内置 Gitea 与 OpenCode 适配器，可向多 Forge / 多 Agent Runtime 扩展）：

- **事件轻量化**：webhook 在 relay 中验签、归一化后只发布“事件”元数据（`forgeagent.v1`），正文、标题、标签、diff、分支名一律不进入 NATS。
- **权威数据在 Gitea**：worker 被叫醒后按元数据回查 Gitea 最新 State（Issue/PR、评论、diff），再判断该做什么；Gitea 评论是唯一权威对话记录。
- **每个 Issue / PR 一个独立长期会话**：OpenCode 会话按 `(provider, project, domain, number)` 映射；同一讨论串共享上下文，不同讨论串互不干扰。
- **至少一次处理、幂等回写**：事件经 JetStream WorkQueue stream + durable pull consumer 投递（显式 Ack/NakWithDelay/Term），流 TTL 与重试上限兜底进 DLQ；worker 侧同时保留 KV 持久化 pending outbox、稳定 message ID 与回写评论隐藏标记，保证崩溃/重启/重试不丢事件、不重复发评论、不形成自触发循环。
- **无外部数据库**：全部持久化状态存放于 JetStream KV；JSON 配置文件只作为启动 bootstrap/示例，运行期平台配置存 KV 并支持热更新。
- **可配置的触发规则**：不写死任何项目；提及、斜杠命令、标签、分配、review 请求等均为通用规则，可由控制面修改并热应用。

## 2. 组件

### 2.1 `event`（消息模型）

- `Schema = "forgeagent.v1"`；字段：`delivery`、`provider=gitea`、`project`、`repo`/`repo_id`、`domain`（`issue` / `pr`）、`number`、`kind`、`action`、`actor`、`url`、`ts`，以及仅控制面重放时置位的 `replay`（`omitempty`）。
- 资源 key：`<provider>/<project>/<domain>/<number>`，调度、会话映射、状态游标都以它为粒度。
- NATS subject：`evt.<prefix>.gitea.<project>.<domain>.<number>.<kind>.<action>`（`SubjectForPrefix`，空 prefix 归一化为 `forgeagent`；旧 `Subject()` 保留 `evt.gitea...` 兼容单测），全部为有限低基数的安全 token，便于 durable consumer 按 project/domain 过滤与观测。
- `Validate()` 检查 schema、token 字符集与必填项；delivery 格式受限于安全字符集；`ValidPrefix` 限制 `kv_prefix` 为 `[A-Za-z0-9_-]{1,48}`。

### 2.2 `gitea`

- **验签**（`signature.go`）：对原始请求 body 计算 HMAC-SHA256（支持 `X-Gitea-Signature` 的 hex 与 `sha256=` 前缀形式），常量时间比较；delivery 取 `X-Gitea-Delivery`，event 取 `X-Gitea-Event`。
- **归一化**（`normalize.go`）：把 Gitea webhook 转为 `event.Event`，不把文本内容带进消息。支持的事件类型包括：
  - `issue_comment` / `pull_request_comment` → `comment`
  - `issue_label` / `pull_request_label` → `label`（`label_updated`）
  - `issues` / `pull_request` → `assign` / `assignee` / `opened` / `synchronized` / `closed` / `reopened` 等
  - `pull_request_review_request` → `review_request`
  - `pull_request_review` → `review`
  - bot 自身作为 sender 的事件、空事件类型、无法识别的事件会被显式忽略并给出原因。
- **REST v1 客户端**（`client.go`、`hooks.go`）：`GetIssue`、`GetPullRequest`、`ListComments`、`CreateComment`、`GetPullDiff`、`ListHooks`、`CreateHook`、`UpdateHook`、`DeleteHook`、`CurrentUser`（`GET /api/v1/user`，供控制面校验机器人账号）；认证为 `Authorization: token <token>`；对 404 与临时失败返回可区分的错误。

### 2.3 `settings`

- 共享平台配置文档 `Document{Revision, UpdatedAt, Projects, Workers}` 与 `Project{ID, Name, Provider, GiteaURL, Repo, BotUsername, Agent, Token, BotToken, WebhookSecret, Triggers}`（项目级 `*_env` 已移除，凭据只在线配置）。`Provider` 标识上游 Git 平台，空值归一化为 `gitea`，当前 `gitea`/`forgejo` 走 Gitea 兼容适配器；事件 subject/consumer filter 读取项目 provider，后续扩展 GitHub/GitLab 不需要迁移旧项目配置或已有 `gitea` 资源数据。
  - `Token`：控制面操作凭据（webhook 检查/注册）；未配置 `BotToken` 时也作为 worker 机器人 token 的回退。
  - `BotToken`：forgeagent-worker 后端 Gitea 操作（读取 Issue/PR/评论/diff、回写评论、reconcile）使用的机器人账号 token，优先于 `Token`。
  - `BotUsername`（兼容输入 `@name`，归一化存储为 `name`）：机器人账号用户名，用于防循环、分配/review 触发判断、prompt 身份说明，并自动作为 Gitea `@<bot_username>` 提及触发词。
- `Triggers` 与 `NormalizeTriggers` 统一触发规则的默认值与归一化；relay/worker/control 复用同一类型，避免配置漂移。
- `AgentSettings`（`WorkerSettings` 兼容别名）：`projects`、`model`、`role`（`viewer`/`committer`，`editor` 预留）；负责项目、模型与角色统一在 Agent 创建/编辑维护，并投影到平台文档 `Document.Workers[worker_id]` 供 worker 热加载。`ApplyAgentRole` 把角色映射到项目 `tool_profile`/`permissions`/`publish`。

### 2.4 `eventstream`（JetStream 事件流）

- `StreamName(prefix) = FORGEAGENT_<prefix>_EVENTS`，`StreamSubjectFilter = evt.<prefix>.>`；`EnsureStream` 幂等创建/更新 stream（`WorkQueuePolicy`、`FileStorage`、`DiscardOld`、`MaxAge=event_ttl`、`Duplicates=min(2m, event_ttl)`；NATS 拒绝去重窗口大于 MaxAge，短 TTL 自动收缩窗口），并发创建时容忍已存在。
- `ConsumerName(prefix, project, domain) = event_<prefix>_<project>_<domain>`（超过 120 字符时取前 103 字符 + `_` + 16 位 sha256 hex）；`EnsureConsumer` 幂等创建/更新 durable pull consumer（`FilterSubject=evt.<prefix>.gitea.<project>.<domain>.>`、`AckExplicit`、`DeliverAll`、`ReplayInstant`、`AckWait`、`MaxDeliver`）。
- `Publisher`：校验 subject 与 event 的 `SubjectForPrefix` 一致；以 `MsgId=sha256(provider:project:delivery)[:16]` 发布并等待 PubAck；超时返回包装后的 `context.DeadlineExceeded`（HTTP 层映射 504）；发布成功后向 KV `EventJournal` 写 `InflightRecord{Event, Subject, PublishedAt, ExpiresAt=PublishedAt+event_ttl}`。journal 可为 nil（file fallback）。

### 2.4.1 `state`（JetStream KV）

- `state.Store` 接口统一 worker 所需状态读写；`*state.KVStore` 为默认实现，`FileAdapter`/`NewFileStore` 适配 `state_store: "file"` 的单文件 fallback。
- `OpenKV(nc, KVOptions{Prefix, ProcessedTTL, EventTTL, ReplyTTL, InflightTTL, DLQTTL, ...})` 在 JetStream 上打开/创建 13 个 FileStorage 桶（History=1）：
  - `<prefix>_resources`：`ResourceState`（session_id、title、created_at/updated_at、last_comment_id、deliveries）；
  - `<prefix>_pending`：每个资源 key 一个 JSON 数组 `PendingEvent{Event, ReceivedAt, Seq}`，CAS 更新，同 delivery 幂等；
  - `<prefix>_deliveries`：processed 标记（TTL 7 天，key `<project>.<base64url(delivery)>`）；
  - `<prefix>_workers`：worker 心跳快照与 TTL（7 天）；
  - `<prefix>_events`：webhook 审计事件（TTL 24h，按时间排序 key）；
  - `<prefix>_replies`：回复审计（TTL 24h）；
  - `<prefix>_config`：平台配置 `platform` key，revision CAS；
  - `<prefix>_inflight`：事件流 TTL 追踪 journal（默认 `InflightTTL = event_ttl + 24h`，各 main 传入；OpenKV 默认 8 天）；
  - `<prefix>_dlq`：死信记录（TTL `DLQTTL`，默认 7 天），key = `project.base64url(delivery)`，`AddDLQ` 按该 key 幂等（保留首条）。
  - `<prefix>_users`：控制台用户（bcrypt 密码哈希、显示名、角色、禁用状态），无 TTL。
  - `<prefix>_sessions`：控制台会话（token 的 SHA-256、用户名、ExpiresAt），TTL 默认 7 天。
  - `<prefix>_agents`：Agent 注册表（`worker_id`、名称、禁用标记、token 的 SHA-256 哈希、时间戳、创建人），无 TTL，必须显式禁用/轮换/删除；`GetAgentByTokenHash` 供 `Bootstrap` 与 relay 心跳鉴权。
  - `<prefix>_guardrails`：项目级 AI 风控共享状态（48h TTL 写入刷新；每项目一条记录，CAS 更新分钟/日预算、并发槽、资源 debounce、失败/冷却与 delivery 重试豁免）；仅 NATS-only/未启用 DB 时使用，DB 模式改用 `project_guard_*` 表；`DeleteProjectState` 同步清理。
- `EventJournal` 接口及 `*KVStore` 实现：`PutInflight`/`DeleteInflight`/`ExpiredInflight`/`SweepExpiredEvents`/`AddDLQ`/`GetDLQ`/`ListDLQ`（按 FailedAt 降序）/`DeleteDLQ`，以及 `RunEventSweeper(ctx, interval)`。
  - `SweepExpiredEvents(now, limit)`：找出 `ExpiresAt <= now` 的 inflight；未 processed 则写 DLQ（`reason=ttl_expired`，error 说明流 TTL 已过）、`ClearPendingUpTo` 清理 pending，并在写入后二次检查 processed 以处理竞态（若已完成则删除刚写/残留的 DLQ）；processed 条目只清理 inflight 与任何残留 DLQ。返回移除数与新死信数。
  - `DeleteProjectState` 同时清理该项目的 resources/pending/processed/events/replies/inflight/DLQ。
- `platform.go` 提供 `LoadPlatformConfig` / `SavePlatformConfig`（revision 自增的 CAS 保存）与 `WatchPlatformConfig`（KV watch `platform` key，供 relay/worker 热应用）。
- 关系型控制面存储（决策 21/22/23）：`internal/database` 使用 ant ORM 支持 SQLite/PostgreSQL，embedded plain-SQL migrations；`control.DBBackend` 混合包装 KV：users/agents（镜像 KV 供 relay 心跳）/控制台会话（`sessions` 表，启动一次性迁移 KV 未过期会话并清理 KV）/平台配置不可变快照历史为 DB 主读写：`Store.SavePlatformConfig` 单事务提交快照、规范化 `project_configs`/`agent_configs` 投影（记录 revision、不复制 secret 仅 `*_set` 标记，升级时从快照自动回填）和单行 `platform_projection_states` 投影游标，`LoadPlatformConfig` 只读 DB；`DBBackend.RunPlatformProjector` 后台按精确 revision 幂等推送 KV（`KVStore.ProjectPlatformConfig` 不自增 revision，保存后唤醒 + 1s 轮询，KV 丢失可重建），KV 仅为 relay/worker 运行时投影；/审计/用量走 DB，其余热状态与事件流继续走 KV；过期会话在读取时懒删除并由启动+每 10 分钟 sweep 清理；控制面变更通过 `Server.audit` 自动写 `audit_records`（actor/action/resource/detail，仅元数据）；注册 worker 每轮通过公开的 `WorkerService.ReportUsage`（handler 校验 worker token/worker_id）best-effort 上报耗时与可选 token 用量，`usage_records` 按 `worker_id+delivery` 幂等更新并记录 `model`；`UsageService.ListUsage`（viewer+）按 project/worker_id 过滤返回明细与全量匹配行的聚合 totals，控制台 `/usage` 页展示汇总与明细；`AuditService.ListAudit`（admin/owner）按 actor/action 过滤返回审计记录（`available=false` 于 NATS-only），控制台 `/audit` 页展示；`ConfigService.ListConfigRevisions`（admin/owner）从 `platform_revisions` 返回最近快照的脱敏摘要（项目/虚拟员工与 `*_set` 标记，不含凭据明文；`available=false` 于 NATS-only），控制台 `/revisions` 页展示；项目级共享风控在 DB 模式由 `project_guard_states`/`project_guard_slots`/`project_guard_resources`/`project_guard_deliveries` 表事务原子维护（`Store.AdmitProjectGuard` 等锁定项目状态行），注册 worker 经公开的 `WorkerService.AdmitProjectGuard`/`ReleaseProjectGuard`/`RecordProjectGuardSuccess`/`RecordProjectGuardFailure` RPC（handler 校验 worker token/`worker_id`）准入，Bootstrap `guardrails_backend=database` 指示 worker 使用 DB（否则回退 KV，NATS-only 返回 `available=false`）；DB 为空时启动自动从 KV 迁移冷数据，未配置 `database` 时保持 NATS-only 模式并跳过审计/用量写入（返回 `recorded=false`，用量查询返回 `available=false`）。
- KV key 做 `.`/`/` 映射；桶名统一加前缀以便测试与多环境隔离。

### 2.5 `relay`

- `POST /hooks/{project}`：按 project 查配置 → 读原始 body → 验签 → 校验 delivery → 去重（KV processed，`dedupe_ttl`）→ 归一化 → 过滤（repo 不匹配、bot、unsupported）→ 发布到 JetStream 事件流（subject 带 `kv_prefix`）；接受/忽略/拒绝结果写入 KV events 审计。
  - 发布失败返回 502/504 且**不**标记已去重，让 Gitea 重试；超时映射 504；
  - 成功获得 PubAck 并写 inflight journal 后才标记已处理；
  - 验签失败 401，非法 JSON 400，未知 project 404。
- 事件发布使用 `eventstream.Publisher`（`Publish` 等待 PubAck + MsgId 去重 + inflight journal；`publish_timeout` 默认 5s）；启动时确保 stream 存在，并在后台运行 `RunEventSweeper(sweep_interval)` 将 TTL 过期事件转 DLQ。
- `GET /healthz`：存活探针。
- `POST /api/workers/heartbeat`、`GET /api/workers`：心跳必须携带 `Authorization: Bearer <agent token>`，校验 Agent 启用状态与 `worker_id` 绑定后把心跳快照写入/读取 KV（按 `worker_id`，TTL 判定在线）；缺失/无效 token 返回 401，禁用或 `worker_id` 不匹配返回 403，成功才持久化，供控制面展示。
- `ApplyProjects`：watch 平台配置后原子替换项目集合与 Gitea 客户端。
- 启动时必须能连接 NATS 并打开 KV（不做静默文件降级）；配置文件项目作为初始 bootstrap。

### 2.6 `worker` / supervisor

- 启动时连接 NATS、确保事件流存在、打开 KV（`state_store: "jetstream"`，默认）或加载 `state_file`（显式 `file` fallback），为每个 project/domain 绑定 durable pull consumer 并启动 `pullLoop`（`Fetch(16)`），并恢复 pending outbox。
- `ApplyProjects`：watch 平台配置后先按 Agent 能力角色映射 `tool_profile`/`permissions`/`publish`（viewer 只读不发布；committer read_write + publish），再原子替换 projects/Gitea clients，并动态增删 durable consumer/pull loop。
- 收到 event（`onMessage`）：校验 payload、subject 与 project 配置；非法/不匹配/未配置项目直接 `Term`；合法 event 交给 scheduler（携带完成回调 `completeMessage`），写入 pending outbox 在 `handle` 内完成（幂等，按 `Seq` 排序）。
- **完成语义 `completeMessage`**：成功 → `AckSync` + 清 inflight + 清残留 DLQ；失败 → 读取 `NumDelivered`，未达 `MaxDeliver` 时 `NakWithDelay(retry.backoff)`，达到上限时 `AddDLQ(reason=max_deliver_exceeded)` + `ClearPendingUpTo` + 清 inflight + `Term`；shutdown/ctx 取消时不 Ack/Nak，留在流内等待重投。
- **scheduler**：按资源 key 维护 `pending` 与运行状态；同一 key 串行，不同 key 并行。运行中若失败，按 `retry.max_attempts` / `retry.backoff` 重试；队列里已有 pending 时合并为一次 `handle` 调用（取最新 pending）；被新 event 替换的旧 pending 回调以 `nil` 解析（视为已合并，可 Ack），ctx 取消时 active 与 pending 回调都以 `ctx.Err()` 解析（worker 不 Ack/Nak）。
- **`handle` 流程**：
  1. 校验并过滤（repo 不一致、已 processed 的 delivery → 直接成功清理）。
  2. 记录当前最大 pending 序号，加载资源状态（`SessionID`、`LastCommentID`、`Deliveries`）。
  3. 从 Gitea 权威拉取资源（Issue 或 PR）；Gitea 404 → 视为资源已删除，标记 processed 并清理 pending。
  4. 拉取该资源全部评论（按 ID 升序），过滤掉 bot 自己公众号评论与带隐藏标记的回复，得到“新的、未处理的人类评论”（ID > `LastCommentID`）。
  5. 按 `trigger.go` 判定是否触发：提及（`mention_names`，以及由 `bot_username` 自动生效的 Gitea 原生 `@<bot_username>`）、斜杠命令（`slash_commands`）、标签（`labels` / `label_prompts`）、分配（`on_assign`）、review 请求（`on_review_request`）、可选 `on_pr_open`/`on_pr_sync`、`reply_without_mention`；若 event 带 `replay=true` 则以 `manual_replay` 强制触发。
  6. 未触发：标记 processed、清理 pending，不建会话、不推进游标。
  7. 触发：先按项目工作区配置（`workspace_root` + 项目 `workdir`）确保 git 工作区可用（缺失 clone、已存在 fetch；按项目加锁，单项目失败只影响自身，下一次 handle 重试），解析会话工具权限（以显式 `* * deny` 为底；项目 `tool_profile`/`permissions` 存在时整体覆盖 worker `opencode` 策略，否则继承 worker，再否则有工作区默认 `read_only`、无工作区 `deny_all`；`read_only` 仅 `read`/`glob`/`grep`，`read_write` 追加 `edit`，`shell` 需显式白名单；工作区启用且未显式配置 `external_directory` 时追加 `external_directory: * deny`），再构造 prompt。
     - 无会话（首次或会话丢失重建）：**fresh prompt** —— Issue/PR 标题、正文、当前状态、最新人类评论（本批）、以及“当前描述/角色”说明；工作区启用时附带工作区路径与“工具可用”说明，未启用时明确禁止使用工具；
     - 已有会话：**incremental prompt** —— 只附带自 `LastCommentID` 以来的新人类评论与当前事件触发说明；手动重放时附带重新检查当前状态的说明。
     - prompt 内容按预算截断，剥离隐藏标记。
  8. 调用 OpenCode：无会话则 `POST /api/session`（带 `location.directory` 固定在项目工作区、agent、可选 `model`（项目 `model` > worker 在线 `workers[worker_id].model` > `opencode.model` > agent 默认）、有效权限；未配置权限时默认 deny-all；有工作区的显式权限会被限制在工作区内），并将会话策略指纹（agent + 模型 + 目录 + 权限）写入资源状态 `session_policy`；策略变化时丢弃旧会话映射并在下次触发重建。以**稳定 message ID**（由资源 key + delivery 派生）调用 `POST /api/session/{id}/prompt`，再 `POST /api/experimental/session/{id}/wait` 等待完成。
     - 会话 404（被清理/重启丢失）→ 清空映射、重建 fresh session 并重发本次 prompt。
  9. 读取 OpenCode 最新 assistant 文本（`GET /api/session/{id}/message?limit=20&order=desc&type=assistant`），在 Gitea 创建评论：顶部可见标注 `> 🤖 虚拟员工：\`<worker_id>\``（有角色时附角色）+ 正文 + `\n\n<!-- forgeagent:v1 delivery=<delivery> msg=<messageID> worker_id=<worker_id> -->`。
     - 提示词将 issue/PR 内容视为不可信对话数据，要求不泄露凭据/工作区外文件、不输出 tool-call 标记；未启用工作区时禁止调用工具，仅基于 Issue/PR 上下文回复。
     - 若 assistant 文本仍包含原始 tool-call 标记（如 DeepSeek DSML `<\uFF5CDSML\uFF5C ...>`、`<invoke name=...>`、`<function_calls>`、`<tool_call>` 等），worker **不会**把它发到 Gitea，而是在同一会话追加一条纯文本修正提示（稳定消息 ID `<msgID>-fix<N>`，最多 2 次）并重新等待；仍泄漏则返回错误进入重试/DLQ。
     - 若 Gitea 中已存在相同 marker 的评论（重复重试场景），则不重复发。
     - 回写成功后写一条 KV reply 审计（delivery、session、excerpt、bytes）。
     - 发布闭环（仅 `publish.enabled`）：会话使用按资源的独立 git worktree 与确定性分支 `<branch_prefix><domain>-<number>`（Issue 基于仓库默认分支或 `base_branch`，PR 跟进基于 PR head 分支）；Agent 回复后 worker 在 worktree 内 `git add -A`/`commit`（身份为 bot 账号）、非强制 push、按 head+base 查找或创建 open PR（标题 `forgeagent: <title> [<worker_id>]`、正文含分支/虚拟员工/来源/delivery/Agent 摘要/`Refs #N`，提交信息含 `Virtual-Employee: <worker_id>` trailer），并把 `[ForgeAgent] 已推送分支 ...，PR：<url>` 追加到回写评论；资源状态记录 `branch`/`pull_request_url`。无改动且无已发布分支时跳过；重试复用提交/分支/PR，push 失败或 PR 创建失败返回错误进入重试/DLQ 且不发评论、保留 worktree；永不自动合并或强推。
  10. 更新资源状态：`SessionID`、`LastCommentID`（推进到本次看到的最大评论 ID）、`Deliveries`；标记 processed；清理已完成的 pending。
- **失败语义**：任何一步失败（除已确认 404 丢弃）都返回错误，event 留在 pending outbox 中；本次不标记 processed、不推进游标、不更新会话计数（若已创建的新会话仍可复用）。scheduler 重试耗尽后上报最终错误，worker 通过 JetStream `NakWithDelay` 触发重投；达到 `max_deliver` 后写入 DLQ（`max_deliver_exceeded`）并清理 pending，等待控制面重放；TTL 过期未处理的 event 由 sweeper 进入 DLQ（`ttl_expired`）。
- **心跳**：worker 按 `heartbeat_interval` 主动 `POST relay_url/api/workers/heartbeat`（带 Agent bearer token；worker_id、版本、项目列表、当前 summary：sessions/pending/pending_total/reconcile 统计与本进程正在处理的资源数/列表 `processing`/`processing_keys`），失败日志限频且不输出 token；worker 不向 OpenCode 注册任何东西。worker 工作目录为启动命令的目录（cwd）：`worker_id` 显式设置优先，否则首次启动生成并持久化 `<cwd>/.forgeagent-worker-id`（0600，`<hostname>-<12hex>`），重启沿用，保证平台文档 `workers[worker_id]` 在线配置可追踪；启动日志输出 `worker_id` 与 `identity_source`。
- **AI 风控（决策 19/20）**：worker 默认启用 guardrails：触发准入检查每分钟/每日触发上限与同资源 debounce，动态并发 gate 限制 OpenCode turn，连续失败按项目熔断冷却；超限 delivery 记录 `guardrails blocked` 后安全结算（Ack/processed），不调用模型。虚拟员工通过 `AgentSettings.Guardrails` 在线配置并热加载，worker 本地配置为硬上限（取更严格值）；项目通过 `Project.paused` kill switch 与 `Project.Guardrails` 共享策略（配置关系型 DB 时由 `project_guard_*` 表事务内按项目行锁原子更新，worker 经 `WorkerService` 项目风控 RPC 准入、控制面时钟为准；NATS-only 继续 JetStream KV `<prefix>_guardrails` 桶 CAS，跨 worker 生效）；`guardrails.disable=true` 显式关闭；Agent/worker 计数为进程内状态。
- **注册模式与 Bootstrap（决策 12）**：`worker.json` 配置 `control_url` 即进入注册模式，启动时调用 `WorkerService.Bootstrap`（`Authorization: Bearer <token>`）获取 `nats_url`/`kv_prefix`/`relay_url`/事件流与 DLQ/sweep/inflight TTL 与 `guardrails_backend`（`database` 时 worker 通过项目风控 RPC 使用控制面 DB 共享计数）并覆盖共享参数；要求 `worker_token_env`（优先）或 `worker_token`，允许本地 `projects` 为空（由平台配置文档下发），`state_store: "file"` 不支持注册模式。未配置 `control_url` 的旧手写配置保留本地兼容模式：仍要求至少一个本地项目，启动时输出警告，心跳因缺少 token 会被 relay 拒绝。
- **reconcile**：`reconcileLoop` 按 `reconcile_interval`（默认 5m，`0` 禁用；`reconcile_on_start` 启动时立即执行一次）扫描 KV `Resources()` 中 `SessionID != ""` 的资源，拉取 Gitea 评论，若 `LastCommentID` 之后出现新的人类评论且 `evaluateTriggers` 判定触发，则提交合成 event（`Kind="reconcile"`、`Action="swept"`、`Delivery="reconcile-<unixnanos>-<domain><number>"`）；统计（last_reconcile_at/checked/submitted）通过心跳 summary 暴露给控制面。

### 2.7 `opencode` 客户端

- Basic auth：用户名固定 `opencode`，密码来源依次为配置 `opencode.password`、`opencode.password_env`、或本机回环地址时自动读取 `~/.config/opencode/service.json`；远程 OpenCode 必须显式配置密码。
- 接口：`CreateSessionWithOptions`（标题、agent、可选 `model`（`providerID/modelID`）、`location.directory` 工作区、权限规则；权限为空时默认 deny-all）、`Prompt`（稳定 message ID）、`Wait`、`LatestAssistantText`（`order=desc&type=assistant`）、`DeleteSession`。
- 工作区管理（`internal/worker/workspace.go`）：`workspace_root` 为空时保持旧行为（不 clone、不传 `location`）；设置后按项目解析目录并 clone/fetch，git 凭据只通过子进程环境变量 `GIT_CONFIG_*` 注入 `http.extraHeader`，不进入 remote URL、argv 或日志，错误输出会脱敏。
- 支持超时/上下文取消，错误区分 404 与其他失败。

### 2.8 `control`（Web 控制面）

- `forgeagent-control` 连接 NATS 并打开同一 `kv_prefix` 的 KV/事件流，启动时若 KV 平台配置为空且配置了 `seed_file` 则导入初始化；重放使用 `eventstream.Publisher` 发布到带前缀的事件流 subject，同时运行 `RunEventSweeper(sweep_interval)`。
- API 契约在 `proto/forgeagent/v1/`，以 **ConnectRPC v2**（`connectrpc.com/connect/v2`）为规范接口；`buf generate` 产出 `gen/`（Go handler/client）与 `web/src/gen/`（TS client）。前端 React 控制台（Vite + React 19 + Ant Design + TanStack Query + Connect-Web + i18next）构建到 `web/dist`，生产由 Nginx/对象存储或 `control.web_dir` 托管；旧 REST `/api/*` 与内嵌单页保留兼容。详见 `docs/architecture/tech-stack.md` 与决策 5。
- 全部 API/UI 要求认证（`/healthz`、`AuthService.Login`、`SystemService.Health`、`WorkerService.Bootstrap`、`WorkerService.ReportUsage` 与静态 SPA 入口公开；Bootstrap/ReportUsage 在 handler 内校验 worker bearer token 与 `worker_id`）；启动时用户桶为空则由 `admin_user` + `admin_password(_env)` 创建默认 owner；登录返回 bearer 会话 token（`AuthService.Login/Logout/Me/ChangePassword`），Basic Auth 对同一用户桶兼容；未认证 REST 返回 401 + `WWW-Authenticate`，未认证 Connect 返回 `unauthenticated`；角色 owner/admin/operator/viewer 在 Connect handler 与旧 REST 服务端强制校验（决策 7）。
- Agent 注册表（决策 12/13）：`AgentService`（List/Create/Update/RotateAgentToken/SetAgentDisabled/DeleteAgent）仅 owner/admin；`CreateAgent`/`UpdateAgent` 维护 `AgentSettings`（负责项目、默认模型、能力角色 `viewer`/`committer`，`editor` 预留），校验项目存在、同项目启用 worker 角色一致以及项目 bot token 的 Gitea 实际权限交集（viewer 需 pull；committer 需 push+pull）；设置投影到平台文档 `workers[worker_id]`，删除 Agent 同步移除投影。创建/轮换的明文 token 只返回一次，KV `_agents` 桶只保存哈希，列表只返回 `token_set`/`token_env`；禁用、删除或轮换后旧 token 立即失效（`Bootstrap` 与 relay 心跳同步拒绝），并清理对应 worker 心跳快照避免界面残留在线状态。控制台 `/agents` 虚拟员工页面展示一次性 token 并支持一键导出运行包（`Taskfile.yml` + worker 配置 + `.env` + `README.md`；Taskfile 按 `.OS` 自动适配 Windows 的 PowerShell 与 Linux/macOS 的 `nohup`/`kill`）；创建/轮换弹窗中的运行包包含本次 token，列表中的「导出运行包」会在确认后轮换 token 再下载。总览页 Worker 配置只读展示，编辑统一在 Agent 页面。
- 平台配置以 `state.Document` 存于 KV `_config` 桶；保存使用 revision CAS 并自增 `Revision`，relay/worker 通过 `WatchPlatformConfig` 热应用。
- 响应脱敏：`token`/`bot_token`/`webhook_secret` 仅返回设置状态布尔 `*_set`；PUT 时为空/掩码值保留旧值；项目级 `*_env` 引用已移除（proto 仅留 deprecated 占位，服务端忽略；旧 KV 中只有 env 引用的项目需在线重新填写）；项目校验要求 `token` 与 `webhook_secret`（`bot_token` 可选，未配置时 worker 回退到 `token`）。
- 项目配置同时支持专用机器人账号：`bot_username` + `bot_token`；`GET /api/projects/{id}/bot` 与 Connect `CheckBot` 用实际生效的 worker 凭据调用 Gitea `/api/v1/user`，返回 `login`/`source`/`matches`/`mention`，不泄露 token。
- 触发匹配在 worker `evaluateTriggers` 中把 `@<bot_username>` 自动加入有效提及集合（不要求写入 `mention_names`，且按 token 边界匹配，`@agent-bot` 不会匹配 `@agent-bots`）。
- Connect 服务：`SystemService`、`AuthService`（Login/Logout/Me/ChangePassword）、`UserService`（owner 专属用户管理）、`AgentService`（owner/admin 管理 Agent 注册表与一次性 token）、`ProjectService`（含 `CheckBot`）、`WebhookService`、`EventService`、`DLQService`、`WorkerService`（含公开 `Bootstrap`）、`StateService`、`ReplyService`。旧 REST API：`GET /api/overview`、`GET/PUT/DELETE /api/projects[/{id}]`、`GET/POST /api/projects/{id}/webhook`、`GET /api/projects/{id}/bot`、`GET /api/workers` + `DELETE /api/workers/{id}`、`GET /api/state`、`GET /api/events`、`GET /api/replies`、`GET /api/dlq` + `GET/DELETE /api/dlq/{id}` + `POST /api/dlq/{id}/replay`、`POST /api/replay`、`POST /api/resources/reset-session`。
- `POST /api/replay` 支持按资源元数据（project/domain/number 等）或原始 `delivery` 从事件审计定位事件，合成新 `delivery`（`replay-...`）并置 `replay=true` 发布，从而绕过“游标已最新”的 no-op 判定，强制 worker 在同一会话再执行一轮。`POST /api/dlq/{id}/replay` 从死信记录读取原 event 元数据，生成新的 `replay-...` delivery 发布；原 DLQ 记录保留（需单独 DELETE）。发布成功/失败均写审计事件（`replay` / `dlq_replay`，状态 accepted/error）；发布失败按 `context.DeadlineExceeded` 返回 504，否则 502。
- `Backend` 之外提供可选 `DLQBackend` 接口（`ListDLQ`/`GetDLQ`/`DeleteDLQ`）；不实现时 list 返回空列表并标 `supported:false`，其余 DLQ 路由返回 501。
- 内嵌旧 UI（`ui.html`）作为兼容回退保留；规范控制台为 `web/` 的 React 应用，提供登录/退出、总览、项目与规则编辑（含 operator/bot token 与 env、Check bot、webhook 检查/注册）、投递事件与重放、会话/pending/reset、回复记录、DLQ 重放/删除、Agent 注册与一次性 token 导出，以及 owner 专属的用户管理（新增用户、角色分配、重置密码、禁用/启用、删除）。工程规范见 `AGENTS.md`、`docs/architecture/tech-stack.md`、`docs/process/workflow.md` 与 `docs/decisions/`。

### 2.9 `state` 文件 fallback

- 当 worker 配置 `state_store: "file"` 时使用单文件 JSON（`state_file`，默认 `./var/worker-state.json`），原子写入（临时文件 + rename，0600 权限）；仅承载 worker 状态，控制面与 relay 协调数据仍使用 KV。默认 `jetstream` 模式无本地状态文件。

## 3. 关键时序（首次提及触发）

```
人类在 Issue 评论 "@agent 帮我看下"
  → Gitea webhook POST /hooks/demo
  → relay: 验签 OK → 归一化 event(delivery=d1, kind=comment, action=created) → JetStream publish(subject evt.<prefix>.gitea.demo.issue.7.comment.created, MsgId) + PubAck
  → relay: 写 KV inflight journal（ExpiresAt = now + event_ttl）并写 KV events（accepted）
  → worker(durable pull consumer): Fetch → 入 KV pending → scheduler 调度 gitea/demo/issue/7
  → worker: GET issue 7, GET comments → 新人类评论含 @agent → 触发
  → OpenCode: 创建 session（deny-all）→ prompt(fresh, msgID=stable) → wait → 读 assistant 文本
  → Gitea: POST comment（正文 + 隐藏 marker）
  → worker: 写 KV replies 审计
  → KV: session_id=..., last_comment_id=N, deliveries=1, processed+=d1, pending 清空, inflight 清除
  → worker: AckSync（WorkQueue 流移除消息；若失败则 NakWithDelay，达到 max_deliver 进入 DLQ）
  → 后续 "@agent ..." 或 "/agent ..."：复用同一 session，增量 prompt
  → 后续不带触发词的评论 / bot 自己的评论：not triggered，不再回复、不推进游标
  → worker 长时间离线：事件超 event_ttl 后由 sweeper 从 inflight 转入 DLQ；控制面可重放/删除
```

## 4. 失败处理与语义边界

| 场景 | 行为 |
| --- | --- |
| webhook 验签失败 | 401，不入事件流；写 KV events（rejected） |
| relay 发布 JetStream 失败/超时 | 502/504，不标记去重，等 Gitea 重试；超时为 `context.DeadlineExceeded` |
| 重复 delivery | relay 去重直接 200；JetStream MsgId 去重；worker 侧 processed 去重 |
| worker 处理中崩溃 | JetStream 消息未 Ack，AckWait 到期后重投；event 仍在 KV pending，重启后恢复；OpenCode 侧 stable message ID 避免重复 prompt；Gitea 侧 marker 避免重复评论 |
| Gitea 评论写入失败 | 留 pending；scheduler 重试后 `NakWithDelay`，达到 `max_deliver` 写 DLQ（`max_deliver_exceeded`）并清 pending；成功后同一 marker 不重复写 |
| OpenCode 会话丢失（404） | 重建 fresh session 并重发当前 prompt |
| Gitea 资源 404 | 丢弃该 event，标记 processed 并 Ack |
| 事件在流 TTL 内未被处理 | sweeper 将 inflight 到期且未 processed 的 event 写入 DLQ（`ttl_expired`），清 pending/inflight |
| NATS 短暂断连 | relay 发布失败返回 5xx（Gitea 重试）；worker 自动重连 pull consumer 继续消费 |
| worker 离线期间到达的事件 | 事件持久在 WorkQueue 流中，worker 上线后消费；超过 `event_ttl` 则进 DLQ 可重放；reconcile 仍可从 Gitea 评论补齐触发 |
| 手动重放已处理事件 | 控制面发布带 `replay=true` 的新 event，worker 强制在同一会话重新执行并回写 |
| DLQ 重放 | 控制面生成新的 `replay-...` delivery 重新发布，原 DLQ 记录保留；可单独 Delete |

## 5. 已知边界

- relay/worker 配置文件仍要求至少一个 bootstrap 项目；KV 平台配置可覆盖项目集合。
- 多 worker 场景下同一 durable consumer 由 JetStream 竞争投递，worker 内再按资源 key 串行；KV 的 pending/resources 没有跨 worker 淘汰/抢占语义，跨 worker 严格单飞仍依赖 durable consumer 的 Ack 语义。
- reconcile 仅扫描 KV 中已有会话的资源与触发评论；从未建立会话/从未产生本地记录的资源不会被扫描。
- 工作区只做 clone/fetch，不会重置工作区里的本地修改；工作区目录不存在会被创建，单项目失败不影响其他项目。会话策略（工作区目录/agent/模型/权限）变化时旧会话会被丢弃并在下次触发重建。平台文档 `workers[worker_id]`（`projects` 为空=全部；`model` 为 worker 默认模型）由 `ApplyPlatform` 原子应用：worker 只校验/订阅/准备分配给自己的项目；relay/control 不受该配置影响。
- 发布闭环开启后每个资源有独立 worktree（位于 `<workspace_root>/.worktrees/`）与确定性分支；PR 跟进以原 PR head 分支为目标分支，暂不支持 fork PR；不自动合并/强推，push 被分支保护拒绝或 PR 创建失败会进入重试/DLQ 并保留 worktree 供人工处理。
- 控制面 secret 只读环境变量/literal 引用，不回显明文；配置更新后需确保 relay/worker 进程环境变量可用。
