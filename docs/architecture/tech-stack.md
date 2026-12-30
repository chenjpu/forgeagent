# 技术栈与架构约定

> 状态：2026-12-25 从 RongLabel 工程规范迁移并对齐 ForgeAgent 现状。变更需走 PR 并同步更新本文件。
> 相关：[协作流程](../process/workflow.md) · [设计决策](../decisions/README.md)

## 1. 总体架构

```
Gitea webhook
  │ HMAC-SHA256 / delivery
  ▼
forgeagent-relay ──验签/去重/归一化/PubAck──▶ JetStream Stream FORGEAGENT_<prefix>_EVENTS
                                                    │ durable pull consumer / project + domain
                                                    ▼
                                             forgeagent-worker
                                               ├─▶ Gitea REST（bot 账号：Issue/PR/评论/diff/回写）
                                               ├─▶ OpenCode v2 HTTP（当前 runtime adapter；可扩展）
                                               └─▶ JetStream KV（resources/pending/deliveries/workers/
                                                    events/replies/config/inflight/dlq）

forgeagent-control
  ├─▶ JetStream KV config（项目/规则/凭据引用，revision 热更新）
  ├─▶ JetStream 事件流（手动重放 / DLQ 重放）
  ├─▶ Gitea REST（operator token：webhook 检查/注册；bot 校验）
  └─▶ React 静态 SPA 控制台（ConnectRPC 契约，protobuf 生成 Go/TS）
```

原则：

- **三个进程职责分离**：relay 只做入口与发布；control 只做配置/观测/人工操作；worker 只做消费与 Agent 执行。
- **Gitea 是权威数据源**：Issue/PR/评论/diff 历史由 Gitea 维护；中间层只存元数据、最小协调状态和短 TTL 观测/失败记录。
- **至少一次、可重放、可观测**：JetStream WorkQueue stream + durable pull consumer；显式 Ack/Nak/Term；TTL/MaxDeliver 兜底进 DLQ；控制面重放。
- **单一 API 契约**：控制面以 protobuf + ConnectRPC v2 为唯一契约；Go 与 TypeScript 客户端由 `buf generate` 生成并提交；旧 REST 仅兼容保留。
- **前端纯静态 SPA**：Vite 构建 `web/dist`，生产由 Nginx/对象存储托管（或通过 `control.web_dir` 由控制面托管），浏览器通过 Connect-Web 调用控制面；不在生产运行 Node 服务。
- **无外部数据库**：默认使用 NATS JetStream KV/stream；`state_store: "file"` 只作为 worker 显式单机 fallback。
- **Agent Runtime 可扩展（演进方向）**：OpenCode 是当前 runtime；接口边界后续抽为 `AgentRuntime`/`Forge`，当前文档中标注“规划”的能力不要当作已实现。

## 2. 后端技术栈

| 项 | 选型 | 说明 |
|---|---|---|
| 语言 | Go 1.27+ | `go.mod` 模块 `github.com/chenjpu/forgeagent` |
| 事件/状态 | NATS JetStream | WorkQueue stream + durable pull consumer + KV 桶；本地 `nats-server -js` |
| RPC | `connectrpc.com/connect/v2` + `connecthttp` | 挂载在标准 `net/http` `ServeMux`；Connect/HTTP JSON/gRPC/gRPC-Web |
| 契约生成 | `buf` + `protoc-gen-go` + `protoc-gen-connect-go` + `@bufbuild/protoc-gen-es` | `buf.yaml` / `buf.gen.yaml`；生成物提交 `gen/`、`web/src/gen/` |
| 平台集成 | `internal/gitea` REST v1 客户端 | HMAC 验签、webhook 归一化、Issue/评论/diff、hook 管理、`CurrentUser` |
| Agent 运行时 | OpenCode v2 HTTP 客户端 | 当前内置；可扩展 Codex/CLI/HTTP runtime（规划） |
| 控制面认证 | 会话 token（DB 模式存 `sessions` 表 / NATS-only 模式存 KV sessions，7d）+ HTTP Basic Auth 兼容 | 首次启动从 `admin_user`/`admin_password(_env)` 创建默认 owner；`AuthService` Login/Logout/Me/ChangePassword；除 `/healthz`、登录、`SystemService.Health`、`WorkerService.Bootstrap`、`WorkerService.ReportUsage`（均 handler 内校验 worker bearer token）与静态 SPA 外全部接口认证；未认证 Connect 返回 `unauthenticated` |
| 控制台 RBAC | owner / admin / operator / viewer | 用户存 `<prefix>_users`（bcrypt 哈希）；`UserService` 仅 owner 可管理；最后一个启用 owner 受保护；变更/禁用/改密吊销会话；旧 REST 同步校验角色 |
| 日志 | `log` 标准库 | 内容脱敏，不输出 token/secret；后续可迁移 slog JSON |
| 测试 | Go `testing` + 临时 `nats-server -js` 集成测试 | 无 `nats-server` 时相关测试显式 `t.Skip` |

### 2.1 控制面 API 约定

- proto 包名 `forgeagent.v1`，按领域拆分：`system.proto`、`project.proto`、`delivery.proto`、`runtime.proto`。
- 服务划分：`SystemService`（Health/Overview）、`ProjectService`（项目/规则/凭据/CheckBot）、`WebhookService`、`EventService`、`DLQService`、`WorkerService`（含公开 `Bootstrap`）、`AgentService`（owner/admin 管理 Agent 注册表与一次性 token）、`StateService`、`ReplyService`。
- 错误统一映射为 Connect Code：`unauthenticated`、`invalid_argument`、`not_found`、`unavailable`、`deadline_exceeded`、`unimplemented`、`internal`；不向客户端返回驱动/上游原始错误或 secret。
- 列表接口统一 `limit` 上限；后续数据量大时演进为 cursor/filter。
- 新功能先改 proto 再实现 Go handler 与前端生成客户端；`buf breaking` 守住兼容性。业务 REST 不再新增；`/api/*` 旧路由保留兼容并逐步下线。
- 上游平台：`Project.provider` 预留 Git 平台类型（默认 `gitea`，Forgejo 映射兼容），当前仅启用 Gitea 兼容实现；事件与 consumer filter 使用项目 provider，避免未来扩展时迁移数据。
- 凭据字段只写不读：proto 响应中 `token`/`bot_token`/`webhook_secret` 为空，只返回 `*_set`；项目级 Gitea 凭据在线配置（`*_env` 已移除，proto 仅留 deprecated wire 占位且服务端忽略）；Agent 明文 token 仅供 worker `Bootstrap`/心跳，仅 `CreateAgent`/`RotateAgentToken` 响应一次性返回，列表只返回 `token_set` 与建议的 `worker_token_env`。

### 2.2 代码分层

```
cmd/forgeagent-relay/          relay main
cmd/forgeagent-control/        control main
cmd/forgeagent-worker/         worker main
proto/forgeagent/v1/           唯一 API 契约
gen/                           buf generate Go 产物（提交）
internal/auth/                 控制台角色、bcrypt 密码、会话 token、principal context
internal/event/                事件模型、subject、校验
internal/eventstream/          JetStream stream/consumer/Publisher/journal
internal/gitea/                webhook 归一化、验签、REST client
internal/opencode/             OpenCode runtime adapter 客户端
internal/settings/             共享平台配置类型（Project/Triggers/AgentSettings/Role）与归一化、角色→工具策略映射
internal/relay/                webhook server、去重、KV 协调数据
internal/worker/               supervisor、触发、prompt、心跳、reconcile、JS 消费
internal/state/                Store、KV 12 桶、journal/DLQ/sweeper、用户/会话/Agent、平台配置/watch、文件 fallback
internal/control/              控制面 Server、Connect handlers、兼容 REST、webhook/bot/重放/DLQ
internal/scheduler/            单 key 串行调度 + 重试退避
web/                           React 静态 SPA 控制台
web/src/gen/                   buf generate TS 产物（提交）
docs/                          架构、流程、决策
```

## 3. 存储与 TTL 约定

- 事件流 `FORGEAGENT_<prefix>_EVENTS`：`WorkQueuePolicy`、`MaxAge=event_ttl`（默认 24h）、`Duplicates=min(2m,event_ttl)`；Ack 后消息移除。
- 关系型控制面存储（决策 21/22/23）：可选 `sqlite`（modernc）或 `postgres`（pgx），ORM 为 `github.com/skudra-go/ant`，迁移 SQL 由 `cmd/forgeagent-migrate` 生成并嵌入；DB 存 users/agents（KV 镜像）/sessions/platform_revisions 快照/platform_projection_states 投影游标/project_configs 与 agent_configs 规范化投影（同一事务重建、记录 revision、仅 `*_set` 不复制 secret；平台配置 DB 主读写、只读 DB，后台投影器按精确 revision 幂等同步 KV 运行时投影、KV 丢失可重建、不做应用层双写）/audit/usage；配置、用户、Agent、webhook 与运维变更按请求 principal 自动写 audit（仅元数据，失败 best-effort）；会话过期由读取懒删除 + 启动/每 10 分钟 sweep 清理；worker 通过 `WorkerService.ReportUsage` 上报每轮耗时与可选 token 用量，`usage_records` 含 `model` 且按 `worker_id+delivery` 幂等更新；`UsageService.ListUsage`（viewer+，支持 project/worker_id 过滤）返回明细与全量匹配行聚合 totals，NATS-only 返回 `available=false`，控制台 `/usage` 页面展示；`AuditService.ListAudit`（admin/owner，按 actor/action 过滤）返回审计记录与 `available`，控制台 `/audit` 页面展示；`ConfigService.ListConfigRevisions`（admin/owner）返回 `platform_revisions` 最近快照的脱敏摘要（项目/虚拟员工与 `*_set` 标记，不含凭据明文；NATS-only `available=false`），控制台 `/revisions` 页面展示；DB 模式另有 `project_guard_states`/`project_guard_slots`/`project_guard_resources`/`project_guard_deliveries` 表（migration 0005）承载项目级共享风控计数/并发槽/熔断，worker 通过 `WorkerService` 项目风控 RPC（worker token）以控制面时钟原子准入，Bootstrap `guardrails_backend=database` 选择该路径，NATS-only 回退 KV；NATS 继续负责事件流与协调状态；KV 平台配置在 DB 模式仅为 DB 快照的只读运行时投影（投影器精确 revision 同步）；CI backend job 提供 PostgreSQL service 并设置 `FORGEAGENT_TEST_POSTGRES_DSN` 运行 PG 集成测试。
- KV 13 桶（默认前缀 `forgeagent`）：`resources`/`pending`（无 TTL，必须显式清理/归档）、`deliveries`（默认 7d）、`workers`（7d）、`events`（默认 24h 观测缓存）、`replies`（默认 24h）、`config`（单 key）、`inflight`（`event_ttl + 24h`）、`dlq`（`dlq_ttl` 默认 7d）、`users`（无 TTL，bcrypt 哈希）、`sessions`（默认 7d，token SHA-256）、`agents`（无 TTL，Agent 注册表，token 仅存 SHA-256 哈希，必须显式禁用/删除）、`guardrails`（48h 写入刷新，项目级 AI 风控共享状态；仅 NATS-only/未启用 DB 时使用，DB 模式改用 `project_guard_*` 表并随 TTL 过期）。
- Gitea 历史不复制进中间层；`events`/`replies` 不是权威记录，应作为可选短期观测缓存，容量敏感场景缩短 TTL 或外接日志/分析存储。
- 变更 TTL/清理策略属于 L 级决策，需新增 decision 并补测试。

## 4. 前端技术栈（参考 RongLabel）

| 项 | 选型 | 说明 |
|---|---|---|
| 构建 | Vite 8 | `web/dist` 纯静态；开发端口 3000，预览 4173；代理 `/forgeagent.v1.*`、`/healthz` 到控制面 18788 |
| UI | React 19 + TypeScript（strict）+ Ant Design 6 + `@ant-design/icons` | 组件与页面使用函数组件/hooks |
| 路由 | React Router 8 | `/login`、`/`、`/projects`、`/deliveries`、`/sessions`、`/replies`、`/dlq`、`/agents`、`/users`；页面 lazy/code-split |
| 数据层 | TanStack Query 5 | 查询缓存/失效/刷新；不在组件间复制服务端状态 |
| RPC | `@connectrpc/connect` + `@connectrpc/connect-web` + `@bufbuild/protobuf` | 使用 `src/gen/` 生成客户端；Basic Auth header 由 transport 统一注入 |
| 文案/错误 | i18next + React i18next；`src/lib/errors.ts` | 全部用户文案在 `src/lib/i18n.ts`（zh-CN）；Connect 错误码集中映射，不回显服务端原文 |
| 测试 | Vitest | `npm test`；覆盖错误映射、i18n 完整性、viewState 等；后续补 Playwright E2E |
| 状态组件 | `PageLoading` / `PageError` / `EmptyState` / `AsyncView` | 页面统一使用，不复制加载/错误/空态 |

- 认证与角色（决策 7）：启动时若用户桶为空，用配置 `admin_user` + `admin_password`/`admin_password_env` 创建默认 owner；已有用户时不重复创建。`AuthService.Login` 返回 bearer 会话 token（DB 模式存 `sessions` 表、NATS-only 模式存 KV sessions，仅存 SHA-256，TTL 7 天），`Logout`/`ChangePassword` 吊销会话；HTTP Basic Auth 对同一用户储兼容脚本调用。`UserService`（仅 owner）提供 List/Create/Update/Delete，密码 bcrypt 哈希且永不返回；禁用/改密/改角色吊销该用户全部会话；最后一个启用 owner 不能删除、禁用或降级。
- Agent 注册与心跳鉴权（决策 12）：`AgentService` 仅 owner/admin 可管理；`<prefix>_agents` 无 TTL，token 仅存 SHA-256 哈希，明文仅在创建/轮换响应返回一次。`WorkerService.Bootstrap` 与 `WorkerService.ReportUsage` 公开可达但自行校验 `Authorization: Bearer <token>` 与 `worker_id` 绑定（Bootstrap 返回共享 NATS/KV/relay/事件流参数，ReportUsage 记录每轮用量）；relay 心跳同样强制校验 token（缺失/无效 401，禁用/worker_id 不匹配 403，轮换/删除后旧 token 立即失效，并清理 worker 心跳快照）。worker 配置 `control_url` + `worker_token_env`（优先）或 `worker_token` 进入注册模式，本地 `projects` 可为空；无 `control_url` 的旧手写配置保留本地兼容并输出警告。
- Agent 集中配置与能力角色（决策 13/19）：负责项目、默认模型、能力角色（`viewer`/`committer`，`editor` 预留）与在线 AI 风控 `guardrails` 统一在 Agent 创建/编辑（`AgentService.CreateAgent`/`UpdateAgent`）维护并投影到平台文档 `workers[worker_id]`，worker 热加载并在本地硬上限内取更严格配置；worker 本地不再配置项目/模型/角色，总览页只读展示。`viewer` 映射为 `read_only` 且关闭 publish；`committer` 映射为 `read_write` 且开启 publish（分支/PR，不自动合并）。保存/启用 Agent 时校验每个负责项目的 Gitea bot token 实际 `permissions`（viewer 需 pull，committer 需 push+pull，取交集）以及同项目启用 worker 角色一致性，失败返回 `failed_precondition`；删除 Agent 同步清理平台投影。`WorkerService.UpdateWorkerSettings` 仅保留兼容。
- Worker 单实例保护（决策 14/56）：同一 `worker_id` 通过 `<prefix>_config` 桶 `lease.<worker_id>` key 抢占 60s TTL 租约（CAS，10s 续约），重复启动直接失败并提示持有主机/实例；NATS/JetStream 瞬时续期错误每 2s 重试至租约截止时间安全边界（`min(TTL/10, 5s)`），只有确认丢失或耗尽边界才停止当前 supervisor session。租约丢失后进程不退出，暂停订阅/消费并沿用原 `instance_id` 自动等待重获租约，成功后续跑；若另一实例已持有则等待其释放/过期。项目租约同样 60s TTL，瞬时续期错误在边界前重试并保留 active 订阅（决策 33/56）。心跳收到 401/403 或进程终止信号时退出，避免禁用/轮换/删除后的旧实例继续消费事件；`state_store=file` 本地兼容模式无跨进程租约。

- 目录：`src/pages`（路由页面）、`src/features`（业务 hooks/守卫）、`src/components`（通用组件）、`src/lib`（Auth/transport/clients/errors/i18n/viewState/redirect/queryClient）、`src/gen`（生成物，不手改）。
- 不引入 Tailwind；样式集中 `src/styles.css` 与 Ant Design token。

## 5. 部署与配置

- 配置：`relay.json` / `worker.json` / `control.json`；项目级 Gitea 凭据只在线配置（`token`/`bot_token`/`webhook_secret`，存入内部 KV 平台配置，项目级 `*_env` 已移除）；进程级密钥（NATS 密码、admin 密码、worker token、OpenCode 密码）继续通过 env 引用注入。`control.json` 可选 `web_dir` 指向 `web/dist` 由控制面直接托管 React SPA；生产推荐 Nginx/对象存储托管静态文件并同源反代 `/forgeagent.v1.*` 与 `/healthz`。
- 默认端口：relay `18787`，control `18788`，worker 无入站监听；NATS 默认 `nats://127.0.0.1:4222`。
- 健康检查：`GET /healthz` 公开；控制面其余路径需要认证（静态 SPA、`AuthService.Login`、`SystemService.Health`、`WorkerService.Bootstrap` 与 `WorkerService.ReportUsage` 除外；二者均自行校验 worker token）；relay `/healthz` 返回 projects 数量与版本。
- 凭据：控制台↔Gitea API 的全局凭证来自进程环境变量 `GITEA_TOKEN`（项目页面不展示 Operator Token；保存项目时投影到内部 `token` 字段供 worker 回退）；项目页面只在线配置 `bot_token`（worker Gitea 后端操作，缺省回退 `token`）与 `webhook_secret`（webhook 签名校验）；Agent 注册 token 仅供 worker `Bootstrap` 与心跳鉴权，推荐通过 `worker_token_env` 引用，不入库/不走平台配置文档；`bot_username` 用于防循环、分配/review 触发、prompt 身份，并自动作为 `@<bot_username>` 提及触发词。
- 工作区与工具权限（决策 8、9）：worker 配置 `workspace_root` 后按项目准备 git 工作区（`<workspace_root>/<workdir 或 project id>`，项目可配 `workdir` 覆盖；缺失 clone、存在 fetch；凭据经 git `GIT_CONFIG_*` 环境变量注入，不入 remote URL/日志），OpenCode 会话通过 `location.directory` 固定在项目工作区。每次会话权限以显式 `* * deny` 为底，再叠加 `tool_profile`（`deny_all`/`read_only`/`read_write`/`custom`）与显式 `permissions`（项目配置存在时整体覆盖 worker `opencode` 策略；否则继承 worker，再否则有工作区默认 `read_only`、无工作区 `deny_all`）。`read_only` 仅允许 `read`/`glob`/`grep` 并拒绝显式 allow `edit`/`shell`/`subagent` 等；`read_write` 额外开放 `edit`，`shell` 需显式命令白名单。仅支持 `allow`/`deny`（`ask` 对无人值守 worker 不可用），启用工作区且未显式配置 `external_directory` 时自动追加 `external_directory: * deny`。策略变化通过资源状态里的 `session_policy` 指纹触发下次触发时重建会话；git token 不进入会话 prompt/metadata。
- 在线模型与 Worker 归属（决策 11）：平台配置 `Document.Workers[worker_id] = {projects, model}`（同一 KV 文档 CAS/watch）由控制台总览页 Worker 表格「编辑配置」经 `WorkerService.UpdateWorkerSettings`（admin）在线维护，`ListWorkersResponse.settings` 返回只读配置；`projects` 为空表示管理全部项目，否则 worker 只校验/订阅/准备列出的项目（`ApplyPlatform` 原子应用，热加载生效；relay/control 忽略该配置始终看到全部项目）。模型优先级 项目 `model`（proto `model=21`）> worker 在线 `model` > `opencode.model` > OpenCode agent 默认；由 `settings.NormalizeModel` 校验并经 `POST /api/session` 的 `model` 字段传入，纳入 `session_policy` 指纹触发会话重建。
- 发布闭环（决策 10）：项目 `publish.enabled` 默认 `false`，显式开启且有效权限允许 `edit`（`read_write`/`custom`）时，每个资源使用 `<workspace_root>/.worktrees/<project>/<branch>` 的独立 git worktree 和确定性分支 `<branch_prefix><domain>-<number>`；Agent 回复后 worker 自动 commit、非强制 push、查找或创建 open PR（`FindOpenPullRequest`/`CreatePullRequest`），把 PR 链接追加到评论并记录 `Resource.branch`/`pull_request_url`。重试幂等（复用提交/分支/PR，不重复评论）；push/PR 失败返回错误进入重试/DLQ 且保留 worktree；永不自动合并或强推；token 仍只经 git 子进程环境注入。
- 当前边界：Codex/Forge 多适配器与 `AgentRuntime` 接口抽象仍属后续演进，尚未实现；实现前不得在文档/UI 中宣称已具备。发布闭环目前只支持同仓分支（fork PR 的 head 不在 origin 时会失败）；PR 跟进以原 PR head 分支为目标分支。

## 6. 质量门禁

- 根命令入口：`Taskfile.yml`（go-task v3.52.0）与等价 `Makefile`；`task check` / `make check` 包含 proto lint/generate/breaking、`go vet`、`go test`、前端 test/typecheck/build、生成物漂移检查。
- 前端单独：`cd web && npm test && npm run typecheck && npm run build`。
- 新增 proto 生成物必须与 `buf generate` 一致；`gen/`、`web/src/gen/` 不手改。
- 真实 E2E 验证（Gitea webhook / OpenCode / NATS）不在默认 CI 中，涉及关键链路时必须在 PR 验证项写明实际执行情况。
