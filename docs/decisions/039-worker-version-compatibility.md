---
id: 39
title: "Worker 版本兼容检查、警告与自动不可用"
area: architecture
status: active
tags: [version, compatibility, worker, heartbeat, bootstrap]
related: [12, 14, 33]
changed_by: []
code: [internal/version/compat.go, internal/control/config.go, internal/control/connect_agents.go, internal/control/server.go, internal/relay/config.go, internal/relay/server.go, internal/state/iface.go, internal/worker/bootstrap.go, internal/worker/heartbeat.go, cmd/forgeagent-worker/main.go, web/src/pages/OverviewPage.tsx, web/src/pages/AgentsPage.tsx, web/src/pages/ProjectsPage.tsx]
tests: [internal/version/compat_test.go, internal/control/version_compat_test.go, internal/relay/server_test.go, internal/worker/bootstrap_test.go, internal/worker/heartbeat_test.go]
---

# 39. Worker 版本兼容检查、警告与自动不可用

**In short:** 服务端按 SemVer 兼容线比较 worker 版本：同线且不低于最低兼容版本但低于服务端版本为 `outdated`（警告、仍可用），低于 `min_worker_version`、跨兼容线（0.x 为 major.minor，1.x+ 为 major）或版本非法为 `unsupported`（自动不可用）。Bootstrap/心跳返回兼容状态与警告，worker 打印并停止不支持版本；控制台总览、虚拟员工、项目主备与路由状态展示警告/不可用并只把 `available` worker 当作在线路由。

## Decision

- **兼容规则（`internal/version/compat.go`）**：解析 SemVer（支持 `v` 前缀、prerelease、忽略 build metadata）。`0.x` 以 `major.minor` 为兼容线（`0.3` 不兼容 `0.4`，`0.3.0` 兼容 `0.3.1`）；`1.0+` 以 `major` 为兼容线。同线且 `worker >= server` 为 `ok`；`min_worker_version <= worker < server` 为 `outdated`（`compatible=true`，仅警告）；`worker < min_worker_version`、跨兼容线、版本为空/非法为 `unsupported`（`compatible=false`）。
- **配置**：control 与 relay 配置新增 `min_worker_version`，默认 `version.DefaultMinWorkerVersion`（当前 `0.3.0`，可覆盖）；非法 semver 启动校验失败。两处配置需保持一致（relay 负责心跳准入，control 负责 Bootstrap 与界面派生状态）。
- **Bootstrap**：`BootstrapRequest` 增加 `client_version`，`BootstrapResponse` 增加 `server_version`、`min_worker_version`、`version_status`、`version_warning`。control 计算兼容结果；`unsupported` 仍返回配置和兼容字段（不阻止注册/token 校验），并通过 `WorkerSnapshotBackend` 记录兼容快照供控制台展示；新 worker 在 `main` 中遇到 `outdated` 打印警告继续正常运行，遇到 `unsupported` 不退出，而是进入 **observe-only 模式**：只发送心跳（`observe_only=true`），不连接 NATS、不创建 consumer、不订阅事件、不竞争/持有项目租约、不执行 reconcile、不调用 OpenCode/不处理任务。
- **心跳准入**：relay 校验版本并把兼容字段写入心跳快照。`outdated` 返回 200 + 警告字段（worker 对同一警告只记录一次）；`unsupported` 且未声明 `observe_only` 的旧 worker 返回 403 JSON `code=unsupported_version` 及 server/min 版本，并保留一个 `Online=false`、`Compatible=false`、`Available=false` 的快照以强制停止（旧 worker 无法安全自降级，403 仍会停止其心跳循环）；`unsupported` 且 `observe_only=true` 的新 worker 返回 200，快照记录 `online=true`、`compatible=false`、`available=false`、`observe_only=true`，不包含 projects/summary，控制台显示 `在线 · 版本不兼容 · 不可调度 · 仅心跳观察`。
- **运行中降级**：新 worker 运行期间若心跳收到 403 `unsupported_version`，不退出，而是立即进入 observe-only 模式：取消任务 work context/scheduler、停止订阅并等待 pull loop 退出、释放已持有项目租约（消息保持未 Ack 供其他 worker 重投），心跳循环继续并以 `observe_only=true` 上报；只有 401/403 凭据禁用/worker_id 不匹配时才停止。`RunObserveOnly` 用于启动阶段已不兼容的 worker，不初始化 NATS/KV/instance/project lease。
- **派生状态**：`WorkerHeartbeat` 持久化 `version_status/version_warning/server_version/min_worker_version`；`WorkerStatus`/`Worker`/`Agent` 暴露 `compatible` 与 `available`，其中 `available = online && !disabled && compatible`。`online` 保持真实心跳/连接状态，不因版本不兼容被强制改为离线；被拒绝的 unsupported 心跳/引导快照仍记为离线，`available` 独立表示可调度。`disabled` 仍只表示管理员人工下线，不因版本自动修改；升级 worker 后兼容状态自动恢复。总览 `workers_online` 统计真实在线数并新增 `workers_available`（可调度）以及 `min_worker_version/workers_outdated/workers_incompatible`；项目 worker 路由状态只把 `available` 当作在线，项目主备选择禁用不兼容 worker。
- **控制台**：总览与虚拟员工页在存在 `outdated`/`unsupported` worker 时显示警告/错误横幅及 worker 版本/原因；Agent ID 列表在 Agent ID 旁显示真实在线圆点，状态列展示真实在线/离线/手动下线与可调度/不可调度，版本列单独显示兼容标签（版本落后、版本不兼容、未上报版本）和警告文本，版本不覆盖在线状态；项目页 worker 标签与主备下拉展示真实状态、版本后缀并禁用不兼容选项。
- **向后兼容**：未上报版本且无 relay 拒绝快照的旧记录/未连接 Agent 显示 `unknown`（不阻断）；一旦收到真实心跳按上述规则判定。现有 `disabled`、token 轮换/删除和 worker_id 绑定语义保持不变。

## Consequences

- 服务端升级后可先自动警告同线旧 patch/minor worker，跨 0.x 兼容线自动不可用，避免旧 worker 缺少新能力导致重复评论或协议不一致。
- 不依赖升级时同步停掉所有 worker；只有不兼容线/低于最低版本才阻断，且人工下线状态独立可恢复。
- control/relay 的 `min_worker_version` 需同步维护；默认值随发布线调整时可只提高最低兼容版本而不改兼容线算法。
