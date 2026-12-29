# forgeagent

ForgeAgent 是一个面向 Gitea/Forgejo 等代码托管平台的自托管事件与 Agent 网关（当前内置 Gitea 与 OpenCode 适配器，架构上可扩展更多 Forge/Agent Runtime）。它把 Gitea 中的协作事件（评论提及、斜杠命令、标签、分配、PR review request 等）归一化为轻量事件，经 JetStream 持久事件流投递给 worker；worker 针对每个 Issue/PR 维护独立的 OpenCode 会话，拉取 Gitea 权威上下文，生成回复并回写到对应的 Gitea 讨论串。事件流带 TTL、显式 Ack/Nak 重试与 DLQ（死信）捕获，可从控制面查看、重放与删除；平台状态全部存放于 JetStream KV（无需外部数据库），并提供带认证的 Web 控制面。

- **仓库**：`chenjpu/forgeagent`（`https://github.com/chenjpu/forgeagent`）
- **定位**：通用的人机协作 Agent 网关，不绑定 RongLabel 或任何单一仓库；通过项目配置把任意仓库接入。
- **存储**：默认 JetStream KV（13 个桶，按 `kv_prefix` 隔离，默认 `forgeagent`）加同前缀的 JetStream 事件流 `FORGEAGENT_<prefix>_EVENTS`；保留 `state_store: "file"` 作为显式单机文件 fallback。
- **事件传输**：JetStream WorkQueue stream + 每项目/domain 的 durable pull consumer；`MaxAge=event_ttl`、`AckWait=ack_wait`、`MaxDeliver=max_deliver`；失败 `NakWithDelay` 重投，达到最大投递次数或 TTL 过期进入 DLQ，控制面可重放/删除。
- **控制面**：`forgeagent-control` 以 **ConnectRPC（protobuf 契约）** 提供 API，并内置 React 19 + Vite + Ant Design + TanStack Query + Connect-Web 纯静态控制台：多用户登录（默认 owner 启动引导、用户管理、四级角色）、项目/规则热更新（写入 KV 并广播给 relay/worker）、Gitea webhook 检查与注册、Check bot、Agent 注册表与一次性 worker token（支持一键导出跨平台运行包）、delivery 审计、worker/会话/pending/回复视图、一键重放、Dead letters（DLQ）查看/重放/删除、reconcile 状态。旧 REST `/api/*` 保留兼容，React 控制台使用 Connect。

## 架构

```
Gitea ──(webhook, HMAC-SHA256)──▶ forgeagent-relay ──▶ JetStream KV（deliveries/events/workers/inflight）
                                     │ 验签 / 去重 / 归一化为 forgeagent.v1
                                     │ JetStream publish + PubAck（MsgId 去重）
                                     ▼
                     JetStream Stream FORGEAGENT_<prefix>_EVENTS（WorkQueue, MaxAge=event_ttl）
                                     │ durable pull consumer（每 project/domain）
                                     │ 显式 Ack / NakWithDelay / Term
                                     ▼
                                forgeagent-worker (supervisor) ◀──▶ JetStream KV（resources/pending/replies/dlq）
                                     │ 触发判定（拉取 Gitea 权威数据）
                                     │ 按 (provider, project, domain, number) 串行
                                     ├──▶ Gitea REST API（读取 Issue/PR/评论/diff，回写评论）
                                     └──▶ OpenCode v2 HTTP API（独立 session、prompt、wait、read）

forgeagent-control ──▶ JetStream KV（config：项目/规则热更新 + 各视图/DLQ 读取）
      │
      ├──▶ JetStream 事件流（手动重放 / DLQ 重放 event）
      └──▶ Gitea REST API（webhook 检查/注册/更新）
```

- `forgeagent-relay`：`POST /hooks/{project}` 验签、delivery 去重（失败不标记，返回 502/504 可重试）、过滤 bot 自身与不支持事件；发布到 `evt.<prefix>.gitea.<project>.<domain>.<number>.<kind>.<action>` 并等待 JetStream PubAck，同时写入 KV inflight journal（供 TTL 过期扫描转 DLQ）。同时提供 `GET /healthz`、`POST /api/workers/heartbeat`（要求 Agent bearer token，校验 Agent 启用状态与 `worker_id` 绑定后持久化到 KV）、`GET /api/workers`。启动后 watch KV 平台配置并热更新项目。
- `forgeagent-worker`：为每个配置的 project/domain 绑定 durable pull consumer（`event_<prefix>_<project>_<domain>`，过滤 `evt.<prefix>.gitea.<project>.<domain>.>`）；按资源 key 串行合并 pending；成功 `AckSync`，失败未达 `max_deliver` 时 `NakWithDelay`，达到上限则写入 DLQ（`max_deliver_exceeded`）并 `Term`；缺少回调的已处理/合并事件直接 Ack。定时向 relay 上报心跳（带 Agent bearer token，含会话/pending/reconcile 摘要）；watch KV 平台配置，动态增删项目订阅；`reconcile` 低频扫描 KV 中已有会话的资源，补齐 Gitea 评论游标之后漏送达的触发。注册模式（配置 `control_url`）启动时先调用 `WorkerService.Bootstrap` 获取共享 NATS/KV/relay/事件流参数与 `guardrails_backend`（`database` 时通过 WorkerService 项目风控 RPC 使用控制面 DB 共享计数，否则继续 KV）；本地 `projects` 可为空并由平台配置下发；旧的无 token 手写 `worker.json` 仍作为本地兼容模式运行但会输出警告。
- `forgeagent-control`：默认 `127.0.0.1:18788`，Basic Auth（或 bearer 会话）保护全部 API/UI（仅 `/healthz`、`AuthService.Login`、`SystemService.Health`、`WorkerService.Bootstrap`、`WorkerService.ReportUsage` 与 `WorkerService` 的 4 个项目风控 RPC（`AdmitProjectGuard`/`ReleaseProjectGuard`/`RecordProjectGuardSuccess`/`RecordProjectGuardFailure`）公开；Bootstrap/ReportUsage/项目风控 RPC 在 handler 内校验 worker bearer token 与 worker_id 绑定）。配置读写：DB 模式以关系库为权威源，平台配置保存单事务写快照/规范化投影/投影游标，后台投影器按精确 revision 幂等同步到 KV 运行时投影（保存唤醒 + 轮询，KV 丢失可重建，业务代码不做双写）；NATS-only 模式直接读写 KV（CAS revision 自增），配置默认不泄露 token/secret（只返回 `token_set` / `webhook_secret_set`）；`/agents` 虚拟员工页面与 `AgentService` 管理 Agent 注册表（无 TTL，仅存 token SHA-256 哈希，一次性明文 token 仅在创建/轮换响应返回），`/usage` 页面通过 `UsageService.ListUsage` 查询用量记录与聚合（viewer+，NATS-only 返回 `available=false`），`/audit` 页面通过 `AuditService.ListAudit` 查询审计日志（仅 owner/admin，支持 actor/action 过滤，NATS-only 返回 `available=false`），`/revisions` 页面通过 `ConfigService.ListConfigRevisions` 查询脱敏后的平台配置快照历史（仅 owner/admin，不返回凭据明文，NATS-only 返回 `available=false`），支持一键导出包含 `Taskfile.yml`、worker 配置、`.env` 与 README 的跨平台运行包（Windows 使用 PowerShell，Linux/macOS 使用 `nohup`/`kill`/`tail`）。
- `forgeagent.v1` 消息只携带元数据（project/repo/domain/number/kind/action/actor/delivery/time 等），**不包含正文、标题、标签、分支**；正文一律由 worker 从 Gitea 权威拉取。

更细的设计说明见 [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md)。

## 目录结构

```
cmd/forgeagent-relay/        relay 入口
cmd/forgeagent-worker/       worker 入口
cmd/forgeagent-control/      Web 控制面入口
internal/event/         forgeagent.v1 消息模型、subject 生成、校验
internal/gitea/        HMAC 验签、webhook 归一化、Gitea REST v1 客户端（含 hook 管理）
internal/opencode/     OpenCode v2 HTTP 客户端（Basic auth、session、prompt、wait）
internal/settings/     共享平台配置类型（Project/Triggers/NormalizeTriggers）
internal/relay/        webhook ingress、去重、NATS 发布、KV 协调数据
internal/worker/       配置、触发规则、prompt 构造、supervisor、心跳、reconcile
internal/state/        Store 接口、JetStream KV 实现、inflight journal/DLQ、sweeper、平台配置 KV/watch、文件 fallback
internal/eventstream/  JetStream 事件流（stream/consumer 管理、Publisher、MsgId 去重、inflight journal 写入）
internal/control/      控制面 Server、Connect handlers、兼容 REST、内嵌旧 UI
internal/scheduler/    单 key 串行调度 + 重试退避
proto/forgeagent/v1/   唯一 API 契约（Protobuf + Connect services）
gen/                   buf generate 的 Go 产物（提交，不手改）
web/                   React 19 + Vite + Ant Design + Connect-Web 控制台
web/src/gen/           buf generate 的 TS 产物（提交，不手改）
docs/architecture/     技术栈与架构约定
docs/process/          协作流程
docs/decisions/        设计决策 ADR
skills/forgeagent/     编码代理工作技能
config/*.example.json  脱敏配置示例
Taskfile.yml / Makefile 统一工程命令入口（task / make）
.github/               CI、Issue/PR 模板
```

## 配置

复制示例并按需修改；项目 Gitea 凭据（`token`/`bot_token`/`webhook_secret`）在控制台「项目」页面在线配置并写入内部 KV，进程级密钥（admin 密码、NATS 密码、worker token）仍放环境变量，不写入仓库：

```bash
cp config/relay.example.json config/relay.json
cp config/worker.example.json config/worker.json
cp config/worker.registration.example.json config/worker.registration.json
cp config/control.example.json config/control.json
export FORGEAGENT_CONTROL_PASSWORD='...'      # 控制面 admin 密码
export FORGEAGENT_NATS_PASSWORD='...'         # NATS 开启认证时
export GITEA_TOKEN='...'                      # 控制台调用 Gitea API 的全局凭证（注册 webhook/CheckBot），配置一次即可
```

项目配置页面不再显示 Operator Token：控制面统一使用 `.env` 的 `GITEA_TOKEN` 调用 Gitea API，并在保存项目时把它投影到平台文档的内部 `token` 字段，供 worker 在未配置 `bot_token` 时回退。项目页面只需填写 `Bot Token`（机器人账号，可选）与 `Webhook Secret`。

- `relay.json`：`min_worker_version`（最低兼容 worker 版本，默认 `0.3.0`；0.x 以 major.minor 为兼容线、1.x+ 以 major 为兼容线；低于最低版本或跨兼容线的心跳会被拒绝）、`listen`（默认 `127.0.0.1:18787`；若 Gitea 在另一台主机/容器，需要监听 `0.0.0.0:<port>`）、`nats_url`、`kv_prefix`、`dedupe_ttl`、`publish_timeout`（默认 `5s`）、`event_ttl`（默认 `24h`）、`ack_wait`（默认 `30s`）、`max_deliver`（默认 `5`，1-1000）、`dlq_ttl`（默认 `168h`/7 天）、`sweep_interval`（默认 `30s`）、`projects[]`（可选静态 bootstrap 项目：`id`、`gitea_url`、`repo`、`webhook_secret`）。`projects` 可为空，relay 启动后会从 KV 平台配置加载项目并热更新。
- `worker.json`：`control_url`（可选；配置后进入注册模式，启动时调用 `WorkerService.Bootstrap` 获取共享连接参数，并要求 `worker_token_env`（优先）或 `worker_token`，本地 `projects` 可为空）、`worker_id`（可选；省略时在启动命令所在目录生成并持久化 `.forgeagent-worker-id`，重启沿用同一 id 以匹配平台配置 `workers[worker_id]`，启动日志记录 `worker_id`/`identity_source`；容器、只读目录或多实例应显式设置）、`nats_url`、`kv_prefix`、`relay_url`（心跳上报）、`heartbeat_interval`、`state_store`（`jetstream` 默认 / `file`；`file` 不支持注册模式）、`state_file`（仅 `file`）、`reconcile_interval`（默认 `5m`，`0` 禁用）、`reconcile_lookback`（默认 `24h`）、`reconcile_on_start`、事件流参数 `event_ttl`/`ack_wait`/`max_deliver`/`dlq_ttl`/`sweep_interval`（默认同上；注册模式由 Bootstrap 返回覆盖）、`workspace_root`（可选；设置后启动/热加载时按项目准备 git 工作区：缺失自动 clone、已存在 fetch，OpenCode 会话固定到 `location.directory`）、`opencode`（`url`、`agent`、`model`（worker 默认模型，格式 `providerID/modelID`，可被项目 `model` 覆盖）、`wait_timeout`、`password_env`/`password`；本机回环地址可省略，自动读取 `~/.config/opencode/service.json`；`tool_profile` 为全局工具权限 Profile：`deny_all`/`read_only`/`read_write`/`custom`，`permissions` 为追加在 Profile 后的显式规则，顺序敏感、最后匹配生效，仅支持 `allow`/`deny`；未配置时有工作区默认 `read_only`、无工作区 `deny_all`）、`retry`（`max_attempts`、`backoff`）、`guardrails`（`max_concurrent_turns`、`min_trigger_interval`、`max_triggers_per_minute`、`max_triggers_per_day`、`max_consecutive_failures`、`cooldown`、`disable`；默认开启防 token 消耗风暴）、`projects[]`（`bot_username`、`bot_token`/`token`、`webhook_secret`、`workdir`（相对 `workspace_root` 或绝对路径）、`tool_profile` 与 `permissions`（整体覆盖全局工具策略；`read_only` 不允许显式 allow `edit`/`shell`，`read_write` 才开放 `edit`，`shell` 需显式命令白名单）、`model`（可选，`providerID/modelID`，覆盖 worker 默认模型；变更后下次触发重建会话）、`publish`（`enabled` 默认 `false`；开启后在 `read_write`/`custom` 等允许 `edit` 且工作区可用时，Agent 修改会提交到按资源命名的分支 `<branch_prefix><domain>-<number>`、推送并创建/更新 PR，再把 PR 链接回写评论；`base_branch` 留空时 Issue 用仓库默认分支、PR 跟进用 PR head 分支；永不自动合并或强推）、`triggers`）。未配置 `control_url` 的旧手写配置为本地兼容模式：仍要求至少一个本地项目，启动时记录警告，心跳因缺少 token 会被 relay 拒绝；建议通过控制台「虚拟员工」创建 Agent 并下载一键运行包（默认使用 `worker_token_env` 引用 token；运行包内含 `Taskfile.yml`、worker 配置、`.env` 与 README，Taskfile 自动适配 Windows/Linux/macOS）。平台配置文档还包含 `workers`（按 `worker_id` 的在线配置，作为 Agent 设置在 worker 侧的运行期投影：`projects` 负责项目列表，留空=全部项目；`model` 默认模型；`role` 能力角色；`guardrails` 风控限额），由控制台「虚拟员工」页面的创建/编辑统一维护（`AgentService.CreateAgent` / `UpdateAgent`）；worker 通过 watch 热生效，只校验/订阅/准备分配给自己的项目；模型优先级为 项目 `model` > Agent `model` > `opencode.model` fallback > Agent 默认。能力角色 `viewer`（只读、不发布）与 `committer`（edit + 发布分支/PR，不自动合并，`editor` 预留）在 worker 应用时映射到现有 `tool_profile`/`permissions`/`publish`；控制面保存/启用 Agent 时校验项目 bot token 的 Gitea 实际权限并取交集，且同一项目上的启用 worker 角色必须一致。**机器人账号**：forgeagent-worker 的后端 Gitea 操作优先使用 `bot_token`，未配置时回退到 `token`；项目级 `*_env` 已移除，凭据在控制台在线配置；`bot_username` 支持 `@name` 或 `name` 写法（存储时去掉前导 `@`）。**工作区凭据**：clone/fetch 使用 bot token 通过子进程环境变量（git `http.extraHeader`）注入，不写入 remote URL、命令行参数或日志。
- `control.json`：`min_worker_version`（最低兼容 worker 版本，默认 `0.3.0`，需与 relay 一致；Bootstrap 返回兼容状态/警告并记录不兼容快照）、`listen`（默认 `127.0.0.1:18788`）、`nats_url`、`kv_prefix`、`admin_user`（默认 `admin`）、`admin_password_env`/`admin_password`（必填；用户桶为空时用它创建默认 owner 账号，之后通过用户管理修改）、`webhook_base_url`（默认 `http://127.0.0.1:18787`，用于生成 `webhook_url`）、`seed_file`（可选；KV 平台配置为空时用它初始化）、`web_dir`（可选；指向 React `web/dist` 由控制面直接托管，生产也可由 Nginx/CDN 托管）、`publish_timeout`（默认 `5s`）、`event_ttl`/`ack_wait`/`max_deliver`/`dlq_ttl`/`sweep_interval`（默认同上）、`database`（可选；`driver` 为 `sqlite` 或 `postgres`，`dsn` 或 `dsn_env` 指定连接串；启用后用户/Agent/控制台会话（`sessions`）/平台配置快照历史/审计/用量进入关系库，配置与用户/Agent/运维变更自动按请求 actor 记录审计（仅元数据、不写 secret），注册 worker 每轮通过 `WorkerService.ReportUsage` 上报耗时与可选 token 用量并按 `worker_id+delivery` 幂等写入 `usage_records`（`model` 列），`UsageService.ListUsage` 按项目/worker 过滤返回明细与全量聚合 totals（NATS-only 返回 `available=false`），`AuditService.ListAudit` 按 actor/action 过滤返回审计记录（admin+，NATS-only 返回 `available=false`），`ConfigService.ListConfigRevisions` 返回最近平台配置快照的脱敏摘要（项目/虚拟员工与 `*_set` 标记，不含凭据明文，admin/owner，NATS-only 返回 `available=false`），项目级共享风控状态由 `project_guard_states`/`project_guard_slots`/`project_guard_resources`/`project_guard_deliveries` 表事务原子维护（migration 0005，worker 经 `WorkerService` 项目风控 RPC 准入，Bootstrap `guardrails_backend=database`；NATS-only 回退 KV），平台配置以 DB 为权威源：保存时在同一事务写入快照、重建 `project_configs`/`agent_configs` 规范化投影并更新 `platform_projection_states` 投影游标（除 `*_set` 标记外不重复存 secret，含 revision），控制面只读 DB，后台投影器按精确 revision 幂等推送到 KV（保存后进程内唤醒 + 1s 轮询，KV 丢失/落后自动重建），业务代码不做双写 KV，启动时自动从 KV 迁移冷数据并清理过期会话，事件流与热协调仍在 NATS；`cmd/forgeagent-migrate` 生成/应用 ant 迁移）。未配置 `database.driver` 时保持原 NATS-only 模式（会话仍在 KV，跳过 DB 审计）。
- 项目 `provider`：上游 Git 平台类型，留空默认 `gitea`（Gitea/Forgejo 使用兼容适配器，`forgejo` 归一化为 `gitea`）；当前只支持该类型，后续扩展 GitHub/GitLab 时旧项目无需迁移数据。
- 触发规则 `triggers`：`mention_names`（如 `@agent` 或 `agent`）、`slash_commands`（如 `/agent`）、`labels`（如 `ai-assist`）与 `label_prompts`、`on_assign`、`on_review_request`、`on_pr_open`、`on_pr_sync`、`reply_without_mention`。配置 `bot_username` 后，Gitea 原生 `@<bot_username>` 提及会自动作为触发词生效（无需重复写入 `mention_names`），边界匹配保证 `@agent-bot` 不会匹配 `@agent-bots`。

### JetStream 事件流（TTL / 重试 / DLQ）

- **Stream**：`FORGEAGENT_<prefix>_EVENTS`，subjects `evt.<prefix>.>`，`WorkQueuePolicy` + `FileStorage` + `DiscardOld`；`MaxAge=event_ttl`，`Duplicates=min(2m, event_ttl)`（NATS 要求去重窗口不大于 MaxAge）。空 `kv_prefix` 归一化为 `forgeagent`，`ValidPrefix` 仅允许 `[A-Za-z0-9_-]{1,48}`。
- **Consumer**：每个 `(project, domain)` 一个 durable pull consumer `event_<prefix>_<project>_<domain>`（超 120 字符时截断并附 9 字节 sha256 的 16 位 hex），`AckExplicit`、`DeliverAll`、`ReplayInstant`、`AckWait=ack_wait`、`MaxDeliver=max_deliver`。
- **发布**：relay/control 通过 JetStream `Publish` 等待 PubAck 后返回；event 的 `MsgId = sha256(provider:project:delivery)[:16]` 用于 2 分钟/`min(2m, event_ttl)` 窗口内去重；发布成功后写 KV `<prefix>_inflight` journal（`ExpiresAt = PublishedAt + event_ttl`）。
- **消费**：worker `AckSync` 成功并清 inflight；失败时 `NakWithDelay(retry.backoff)` 触发 JetStream 重投；当 `NumDelivered >= max_deliver` 时写 DLQ（`reason=max_deliver_exceeded`，含 attempts/stream/consumer/stream_seq）、清理 pending 与 inflight，然后 `Term`。非法/不匹配 subject/未配置项目的 event 直接 `Term`；shutdown 期间不 Ack/Nak，留待重投。
- **TTL 过期 → DLQ**：各组件周期（`sweep_interval`）调用 `SweepExpiredEvents`，把 inflight 已到期且未 processed 的 event 写入 DLQ（`reason=ttl_expired`）；若刚好被 worker 完成则跳过/清理竞态残留，并删除 inflight；已处理条目只清理不告警。
- **DLQ 重放**：控制面从 DLQ 读出原 event，生成新的 `replay-...` delivery 并置 `replay=true` 重新发布到同一事件流；原 DLQ 记录保留（可手动 Delete），worker 以 `manual_replay` 强制在当前会话执行一轮。

### JetStream KV 桶

同一 `kv_prefix`（默认 `forgeagent`）下使用 13 个 FileStorage 桶（History=1）：

| 桶 | 内容 | TTL |
| --- | --- | --- |
| `<prefix>_resources` | 每个资源的 session 映射、`LastCommentID` 游标、`Deliveries` 计数 | 无 |
| `<prefix>_pending` | 每个资源的 pending event outbox（按 Seq 排序，幂等） | 无 |
| `<prefix>_deliveries` | 已处理 delivery 标记（`<project>:<delivery>`） | 7 天 |
| `<prefix>_workers` | worker 心跳快照（含 summary） | 7 天 |
| `<prefix>_events` | relay webhook 审计（accepted/ignored/rejected 等） | 24h |
| `<prefix>_replies` | worker 回复审计（delivery、session、excerpt） | 24h |
| `<prefix>_config` | 平台配置文档（`platform` key）；NATS-only 模式由控制面 CAS 直接读写，DB 模式为 DB 快照的只读运行时投影（投影器精确 revision 同步） | 无 |
| `<prefix>_inflight` | 已发布 event 的事件流 TTL 追踪 journal | 默认 `event_ttl + 24h` 扫描余量 |
| `<prefix>_dlq` | 死信记录（`ttl_expired` / `max_deliver_exceeded`），按 project+base64url(delivery) 幂等 | `dlq_ttl`（默认 7 天） |
| `<prefix>_users` | 控制台用户账号（bcrypt 密码哈希、角色、禁用状态） | 无 |
| `<prefix>_sessions` | 控制台登录会话（只存 token 的 SHA-256、用户名、过期时间；启用 DB 后迁到 `sessions` 表，KV 仅 NATS-only 模式使用） | 默认 7 天 |
| `<prefix>_agents` | Worker Agent 注册表（worker_id、名称、禁用标记、token 的 SHA-256 哈希、时间戳/创建人） | 无 |
| `<prefix>_guardrails` | 项目级 AI 风控共享状态（分钟/日计数、并发槽、资源 debounce、失败/冷却）；仅 NATS-only 或未启用 DB 时使用，DB 模式改用 `project_guard_*` 表，旧桶按 TTL 过期 | 48h（写入刷新） |

### Webhook 注册

手动在 Gitea 仓库中注册 webhook：目标 `http://<relay 可被 Gitea 访问的地址>:<port>/hooks/<project-id>`，Content-Type `application/json`，Secret 与项目配置一致；事件包含 `issues`、`issue_comment`、`issue_label`、`issue_assign`、`pull_request`、`pull_request_comment`、`pull_request_review`、`pull_request_review_request`、`pull_request_sync` 等。也可以直接使用控制面的检查/一键注册接口（`GET/POST /api/projects/{id}/webhook`），重复注册会更新同一 URL 的 hook 而不会重复创建。

## 运行

```bash
go build ./...
go test ./...

# 准备配置与环境变量后：
go run ./cmd/forgeagent-relay -config config/relay.json
go run ./cmd/forgeagent-worker -config config/worker.json
go run ./cmd/forgeagent-control -config config/control.json

# React 控制台开发/构建（需要 Node 22+）
cd web && npm install && npm run dev      # http://localhost:3000，代理到控制面 18788
cd web && npm test && npm run typecheck && npm run build   # 产出 web/dist

# 统一质量门禁（proto lint/generate/breaking + Go + 前端 + 生成物漂移）
task check   # 或 make check
```

Proto 生成需要 `buf`、`protoc-gen-go`、`protoc-gen-connect-go` 与 `web/node_modules`；`gen/` 与 `web/src/gen/` 已提交，不手改。控制面 `web_dir` 指向 `web/dist` 时由 Go 直接托管 SPA（`/assets/*` + 路由回退 `index.html`）；生产也可按 RongLabel 方式由 Nginx/对象存储托管静态文件并同源反代 `/forgeagent.v1.*` 与 `/healthz`。

需要可达的 NATS 且启用 JetStream（默认 `nats://127.0.0.1:4222`，`nats-server -js`）、同前缀事件流/KV 桶与 OpenCode serve（默认 `http://127.0.0.1:28894`）。控制面打开 `http://127.0.0.1:18788/`，使用 `admin_user` + `admin_password_env` 登录。

### 控制面 API

**ConnectRPC 是控制面的规范 API**：proto 定义在 `proto/forgeagent/v1/`（`SystemService`、`AuthService`、`UserService`、`AgentService`、`ProjectService`、`WebhookService`、`EventService`、`DLQService`、`WorkerService`（含 `Bootstrap`）、`StateService`、`ReplyService`），Go handler 与 React 前端均使用 `buf generate` 生成代码。旧 `/api/*` REST 路由保留兼容现有脚本，但新功能只通过 Connect/ proto 添加。

**认证与角色**：控制面除 `/healthz`、`AuthService.Login`、`SystemService.Health`、`WorkerService.Bootstrap`、`WorkerService.ReportUsage` 与静态 SPA 入口外全部要求认证；Bootstrap/ReportUsage 公开可达但由 handler 自行校验 worker bearer token（缺失/无效 401，禁用/worker_id 不匹配 403）。未认证 REST 返回 401 + `WWW-Authenticate`，未认证 Connect 返回 `unauthenticated`。首次启动且用户桶为空时，用 `admin_user` + `admin_password(_env)` 创建默认 `owner` 账号；登录通过 `AuthService.Login` 获取 bearer 会话 token（KV `sessions` 桶只存 token 的 SHA-256，TTL 7 天），会话保存在当前浏览器标签页。密码使用 bcrypt 哈希，永不返回。角色分级（服务端强制 + 旧 REST 同步校验）：

- **owner**：全部权限，含 `UserService` 用户管理（新增/改角色/重置密码/禁用/删除）、`AgentService`（Agent 注册/token 轮换/禁用/删除及角色/项目/模型配置）与删除项目；至少保留一个启用 owner；
- **admin**：项目/规则/凭据 CRUD、`AgentService`、Webhook 注册及全部运营操作；不能管理用户或删除项目；
- **operator**：查看全部、CheckBot、重放事件/DLQ、删除 DLQ、重置会话、忘记 Worker；
- **viewer**：只读全部控制面视图。

HTTP Basic Auth 也兼容脚本/旧客户端（对同一用户桶校验密码）；禁用/改密/改角色会吊销该用户所有会话。响应中 token/secret 字段始终清空，仅返回布尔 `token_set` / `bot_token_set` / `webhook_secret_set` 等。

- `GET /api/overview`：项目数、worker 在线数、会话/pending/reconcile 摘要与 `dlq` 死信计数。
- `GET /api/projects`、`GET /api/projects/{id}`、`PUT /api/projects/{id}`、`DELETE /api/projects/{id}[?purge=1]`：项目与触发规则 CRUD；PUT 将新平台配置写入 KV（revision 自增），relay/worker watch 后热应用；空/掩码的 secret 字段保留旧值，项目凭据只在线填写（已移除项目级 `*_env` 引用）；`token` 供控制面管理 webhook，`bot_token` 供 forgeagent-worker 后端 Gitea 操作（未配置则回退 `token`）；`?purge=1` 同时清理该项目在 KV 中的状态（资源/待处理/已处理/inflight/DLQ 等）。
- `GET /api/projects/{id}/webhook`：检查仓库中指向默认 URL 的 hook；`POST /api/projects/{id}/webhook`：创建或更新同一 URL 的 hook。
- `GET /api/projects/{id}/bot`：用项目实际生效的 worker/bot 凭据调用 Gitea `GET /api/v1/user`，返回 `login`、`source`（`bot_token` 或 `operator_token`）、`matches`（与 `bot_username` 是否一致）及建议的 `mention`（`@<login>`），不返回任何 token；Gitea 认证失败返回 502，凭据缺失返回 400。UI 提供 “Check bot” 按钮。
- `GET /api/workers`、`DELETE /api/workers/{id}`：worker 视图与 forget。
- `GET /api/state`：资源状态 + pending 列表。
- `GET /api/events?limit=`：webhook delivery 审计（含 status/event/kind/action/number/原因）。
- `GET /api/replies?limit=`：最近回复记录。
- `GET /api/dlq?limit=`、`GET /api/dlq/{id}`、`DELETE /api/dlq/{id}`、`POST /api/dlq/{id}/replay`：查看死信、删除死信、把死信生成新的 `replay=true` event 重新发布（原 DLQ 记录保留，可单独删除）；响应同样脱敏。后端未实现 DLQ 接口时 list 返回 `{"records":[],"supported":false}`，其余返回 501。发布失败返回 502，发布超时返回 504。
- `POST /api/replay`：按资源元数据或原始 `delivery` 查出审计事件并重新发布一条带 `replay=true` 的 event；worker 收到后强制在当前会话上重新执行一轮并回写（即使 `LastCommentID` 已是最新）。重放响应中带上新 delivery 及 `event`。
- `POST /api/resources/reset-session`：清除某资源的 session 映射（保留 deliveries/LastCommentID），下次触发创建新的 OpenCode 会话。

## 触发与去重语义

- **触发**：评论中出现 `mention_names` 配置的提及、Gitea 原生 `@<bot_username>`（自动生效）或斜杠命令；Issue/PR 带上配置的标签（可带 `label_prompts`）；分配给 bot；PR review 请求到 bot；可选 PR open/sync、讨论串内无需提及的回复；手动重放的 event 以 `manual_replay` 强制触发。
- **机器人账号**：`bot_username` 既用于防循环（忽略该账号发出的评论）和分配/review 触发判断，也自动作为 `@<bot_username>` 提及触发词；`bot_token` 是 forgeagent-worker 执行所有 Gitea 后端读写的凭据（查看控制面 `PUT /api/projects/{id}` 配置，或用 `GET /api/projects/{id}/bot` / UI “Check bot” 校验账号匹配）。未配置 bot token 时回退使用 `token`。
- **防循环与虚拟员工标注**：忽略 `bot_username` 自己发出的评论；worker 回写的评论顶部显示实际操作人 `> 🤖 虚拟员工：\`<worker_id>\``（有角色时带角色），末尾附带隐藏标记 `<!-- forgeagent:v1 delivery=<id> msg=<messageID> worker_id=<worker_id> -->`，拉取上下文时剥离，也会基于标记去重；已处理过的 delivery 不会重复回写。一个项目共用一套 Gitea bot 账号（暂不支持 Agent 级独立账号），PR 标题会追加 `[<worker_id>]`、正文和提交信息也会标注虚拟员工。
- **串行与合并**：同一 `(provider, project, domain, number)` 同时只跑一个任务；期间到达的 event 进入 KV pending outbox，按 Seq 合并到下一次执行，不丢事件。不同资源可并行。
- **投递语义**：JetStream WorkQueue 事件流 + durable pull consumer 提供至少一次投递：relay/control 等待 PubAck 后才接受 webhook；worker 成功显式 Ack，失败 `NakWithDelay` 重投直至 `max_deliver`，达到上限或 TTL 过期则进入 DLQ 等待控制面重放。worker 侧同时保留 KV pending outbox、processed 去重、稳定 message ID 与评论隐藏标记，保证崩溃/重启/重试不丢事件、不重复发评论、不形成自触发循环。webhook 发布失败返回 502/504 且不标记去重，由 Gitea 重试。
- **权威数据**：worker 总是从 Gitea 拉取最新 Issue/PR/评论/diff 再判定与构造 prompt；Gitea 评论是唯一权威对话源。
- **回复有效性**：OpenCode 返回的 assistant 文本若包含原始 tool-call 标记（DSML/XML invoke/function_calls 等），worker 会请求纯文本修正（最多 2 次），仍失败则报错重试/DLQ，绝不把工具调用标记作为 Gitea 评论发布。
- **会话**：每个 Issue/PR 一个独立 OpenCode 会话（首次用 Issue/PR 标题+正文+最新评论构造 fresh prompt），之后复用会话并只增量附带新评论；若会话丢失（404）自动重建并按 fresh prompt 恢复上下文；新会话默认 deny-all 工具权限，由 OpenCode agent 自身权限配置决定。session 映射持久化在 KV，worker 重启后复用。
- **Reconcile**：worker 按 `reconcile_interval`（启动时若 `reconcile_on_start` 立即执行）扫描 KV 中已有 `SessionID` 的资源，回查 Gitea 评论：若在 `LastCommentID` 之后出现新的人类评论且符合触发规则，则提交合成 event（`kind=reconcile`、`action=swept`、`delivery=reconcile-<ts>-<domain><number>`）补齐漏送达事件；结果统计进入心跳 summary 与 `/api/overview`。限制：仅覆盖已有会话的资源与触发评论，从未建立会话/从未产生本地记录的资源不在扫描范围内。

## 本次验证

- 单元/集成测试：`go test ./...` 全部通过（event、control、gitea、opencode、relay、scheduler、state、worker），`go vet ./...` 通过。`internal/state/kv_test.go` 启动临时 `nats-server -js` 验证 KV resources/pending/processed/reset、workers/events/replies、平台配置 CAS/watch/prefix 隔离、DeleteProjectState 等；`internal/control` 覆盖 Basic Auth、脱敏、项目 CRUD、secret 保留、webhook 注册、replay 等；`internal/worker` 覆盖触发、增量会话、失败重试、手动重放强制触发、reconcile 补漏等。
- 真实端到端验证（真实 Gitea webhook + 真实本地 OpenCode + 本地 NATS JetStream KV + `forgeagent-control`，使用唯一临时 KV 前缀）：
  - 控制面无凭据/错误密码 401 且返回 `WWW-Authenticate`，正确密码可访问 API/UI；seed 初始化平台配置 revision=1；项目 API 脱敏、保留旧密钥；
  - relay/worker/control 共用 KV 前缀，11 个 KV 桶与事件流 `FORGEAGENT_<prefix>_EVENTS` 建立；worker 心跳上线并出现在 `/api/workers`；
  - 控制面检查 webhook 为未配置 → `POST` 在真实 Gitea 创建 hook（事件列表含 issues/issue_comment/issue_label/pull_request 等）→ 再次 `POST` 更新同一 hook 不重复创建；
  - 伪造签名 webhook 401 并在 KV 审计为 rejected；合法签名 push 事件 200 ignored 并审计；
  - 真实 Issue/评论 `@agent` 触发 OpenCode 创建会话并回写真实 Gitea 评论；KV 状态 `deliveries=1`、reply 审计与 worker 心跳 summary 可见；
  - 杀死并重启 worker（无本地状态文件），`/agent` 从 KV 读回 session 复用，回复引用上文，`deliveries=2`；无触发人类评论与 bot 评论不触发、无循环；
  - 通过控制面 `PUT` 修改触发规则（`@agent` → `@Helper`、新增 `ai-assist` 标签），KV revision=2，relay/worker 热应用；旧 `@agent` 不再触发，新 `@Helper` 与标签在同一会话触发回复；
  - 控制面按原始 delivery 手动重放，发布 `replay=true` 的 event，即使游标已最新也强制在同一会话生成回复，审计事件与 reply 记录可见；
  - 停 worker 期间投递 `@Helper` 评论（事件持久在 JetStream WorkQueue 流中），带 `reconcile_on_start` 重启后消费事件/reconcile 提交合成 event 并回复，心跳 summary 与 overview 显示 reconcile 统计；
  - `reset-session` 清空会话映射后下一次触发创建全新 OpenCode 会话并回复；
  - 验证结束已删除临时 OpenCode 会话、临时 Gitea 仓库，并通过 NATS CLI 删除该前缀的全部临时 KV stream（剩余 0）。

## 当前边界

- relay 配置文件允许 `projects` 为空，启动后由 KV 平台配置下发项目并热更新；worker 仅在注册模式（`control_url` + `worker_token`/`worker_token_env`）允许本地 `projects` 为空并由平台配置下发，旧的无 token 手写 `worker.json` 仍要求至少一个本地项目且心跳会被 relay 拒绝。
- 平台配置热更新依赖 relay/worker/control 连接同一 NATS 与相同 `kv_prefix`；KV 不可用时 relay/worker 启动失败（按设计不做静默降级）。`state_store: "file"` 仅作为 worker 状态的显式 fallback，控制面与协调数据仍使用 KV。
- 会话按资源 key 串行，未实现跨 worker 的分布式锁；同一资源由 durable consumer 串行投递并在 worker 内按 key 串行调度；不同 worker 共享同一 durable consumer 时由 JetStream 竞争消费。
- 已有 Gitea 仓库若通过 fork 创建且 Issues 单元被关闭，需要通过仓库设置或 API 开启 Issues。
- Reconcile 只扫描 KV 中已有会话的资源，无法发现从未触发过本地记录的资源；reconcile 间隔需按业务容忍度配置。
- Gitea 服务端会对部分 webhook 事件名做归一化/补齐，控制面默认事件列表以实际注册结果为准。
- 项目工作区自动 clone/fetch、项目级工具权限与 `deny_all`/`read_only`/`read_write`/`custom` Profile 已实现（见决策 8、9）；Codex/Forge 多适配器与 `AgentRuntime` 抽象仍属于后续演进（见 `docs/decisions/006-project-workspace-and-runtime-evolution.md`），当前只内置 Gitea + OpenCode。
- 工程规范与协作流程见 `AGENTS.md`、`docs/architecture/tech-stack.md`、`docs/process/workflow.md`、`docs/decisions/`（从 RongLabel 规范迁移适配）。

## License

MIT（见 `LICENSE`）。
