---
id: 33
title: "项目级单 active worker 租约、主备路由与会话归属保护（粘滞路由 Phase 0）"
area: architecture
status: amended
tags: [worker, project, lease, sticky, session, failover, reconcile]
related: [14, 18, 30, 56]
changed_by: [56]
code: [internal/state/project_lease.go, internal/state/lease.go, internal/state/store.go, internal/state/kv.go, internal/worker/supervisor.go, internal/worker/lease.go, internal/worker/heartbeat.go, cmd/forgeagent-worker/main.go, internal/control/server.go, internal/control/connect.go, internal/control/backend.go, internal/control/db_backend.go, proto/forgeagent/v1/runtime.proto]
tests: [internal/state/project_lease_test.go, internal/worker/project_lease_test.go]
---

# 33. 项目级单 active worker 租约与会话归属保护（粘滞路由 Phase 0）

> **已由决策 56 修订**：项目租约 TTL 改为 60s；续期遇到 NATS/JetStream 瞬时错误时在租约截止时间安全边界前继续重试，不立即取消订阅或离开 active；只有 `ErrProjectLeaseLost`、确定性丢失或到期边界才退出 active 角色。

**In short:** 同一项目同一时刻只允许一个 active worker 消费/处理/reconcile；其他绑定该项目的 worker 作为 standby 不订阅；通过 JetStream KV 项目租约与 CAS 实现接管，并用稳定的 OpenCode 实例身份校验会话归属，换机器接管必须从 Gitea 上下文重建 session。完整资源级粘滞路由推迟到确有同项目多机并行需求时再做。

## Decision

多台机器 worker 同时负责同一项目时，事件可由任意 worker 拉取，而 OpenCode session 和 worktree 都是机器本地状态；`forgeagent_resources` 只有一个全局 `session_id`，不同 worker 交替处理同一 issue/PR 会反复重建 session、丢失上下文，并可能与本地 scheduler 的 per-resource 串行假设冲突。资源级粘滞路由（见后续 Phase 2 issue）涉及事件定向路由、资源哈希与分布式锁，复杂度和改造面较大；先用项目级独占规避核心风险。

- **项目租约**：`state.KVStore` 在 `<prefix>_config` 桶使用 `project_lease.<base64url(project_id)>` 保存 `ProjectLeaseRecord{project_id, worker_id, instance_id, hostname, epoch, expires_at_ms}`；`AcquireProjectLease`/`RenewProjectLease`/`ReleaseProjectLease` 通过 KV Create/Update CAS 实现原子获取、续租与释放。未过期且属于其他 worker/instance 时返回 `*ProjectLeaseHeldError`；过期可被接管并递增 `epoch`。config watcher 只监听 `platform` key，租约不影响配置热更新。
- **active/standby 语义**：worker 在持有项目租约时才为该项目创建/绑定 durable consumer 拉取事件，并执行 reconcile；standby 不订阅、不拉取、不提交 reconcile，也不恢复该项目 pending outbox。接管后新 owner 为该 worker 恢复其项目 pending 事件。项目租约默认 TTL 30s、每 5s 续租/重试；graceful shutdown、项目从配置移除或租约丢失时释放/停止订阅。租约丢失时 worker 在 `handle` 入口 fail-closed 返回错误，不继续处理新事件。
- **显式 primary/standby 配置**：`Project` 增加 `primary_worker` 与可选 `standby_workers`（proto `Project.primary_worker=26`、`standby_workers=27`；JSON 文档兼容，旧项目留空）。`primary_worker` 非空时：primary 立即竞争空闲/过期租约且不抢占存活租约；其他绑定 worker 仅当在 `standby_workers` 中（为空时默认所有其他绑定 worker）才可作为 standby；未列入主备的 worker 不订阅、不竞争并记录 excluded 日志。standby 在租约空闲/过期后需等待 `primary_failover_grace`（默认 10s）让 primary 优先接管，然后才能接管；租约存活时保持 standby。failback 默认手动：`WorkerService.ReleaseProjectLease`（operator/admin/owner）强制释放当前租约后，primary 无等待立即回收而 standby 仍需等待 grace；控制台项目页提供主 Worker/备用 Worker 配置与“切回主 Worker”操作。未配置 primary_worker 时保持原自动租约竞争行为。
- **会话归属**：`ResourceState` 新增向后兼容字段 `session_worker_id`、`session_instance_id`；`primary_worker/standby_workers` 配置由控制面项目表单/API 维护并在平台文档热生效。`session_instance_id` 是 worker id + OpenCode URL + hostname 的稳定哈希，worker 重启仍可复用同机 session；不同机器/实例的 session 不跨机复用，归属不匹配时清空 session_id 与 policy，走 fresh prompt 从 Gitea 正文/评论/diff 重建并记录原因。旧数据 owner 为空时允许一次复用并在成功后补写归属。控制台手动 ResetSession 同时清空归属字段。会话重建原因写入 worker 日志。
- **可观测性**：worker heartbeat 增加 `active_projects`；控制面 `ListWorkers`/`GET /api/workers` 返回 `project_leases`（含 owner、instance、epoch、expires_at、active），`GetState` 资源视图返回 session 归属字段。
- **兼容与回滚**：`state_store=file` 无 KV 租约时保持原有单 worker 行为；旧 `ResourceState` JSON 缺字段可正常读取；新增校验以向后兼容方式接入。Phase 0 依赖所有同项目 worker 升级到同版本（旧 worker 不识别租约仍会订阅），滚升期间需确保旧 worker 已停止/移除项目绑定。
- **范围边界**：本决策不实现资源级 owner 哈希、worker 定向 subject 路由与分布式资源锁（Phase 2）；项目级独占限制同项目横向扩展能力，但单 worker 内仍按资源 key 并发。接管后 session 不能跨机迁移，重建并依赖 Gitea 权威上下文是预期行为。显式 primary/standby 仍是优先级与候选约束，不改变租约 TTL/过期接管语义；primary 崩溃时 standby 接管延迟约为 lease TTL + failover grace（默认约 40s）。

## Consequences

- 正常运行时同一 issue/PR 固定落在同一台机器，避免重复会话和跨 worker 并发；代价是 lease TTL（默认最长约 30s）内的故障接管延迟。
- 需要运维保证同一项目不会同时存在旧版本 worker 与租约感知 worker；后续 Phase 2 可复用项目租约作为资源级分配基础。
- 与上下文快照/轮换（后续上下文版本）解耦，可在不引入额外 LLM 摘要的情况下先改善恢复稳定性。
