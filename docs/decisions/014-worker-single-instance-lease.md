---
id: 14
title: "Worker 单实例租约与心跳鉴权失败停机"
area: security
status: amended
tags: [agent, worker, lease, concurrency, heartbeat]
related: [3, 7, 12, 13, 56]
changed_by: [56]
code: [internal/state/lease.go, internal/worker/lease.go, cmd/forgeagent-worker/main.go, internal/worker/heartbeat.go, internal/worker/supervisor.go]
tests: [internal/state/lease_test.go, internal/worker/heartbeat_test.go, internal/worker/lease_test.go]
---

# 14. Worker 单实例租约与心跳鉴权失败停机

> **已由决策 56 修订**：单实例租约 TTL 改为 60s、每 10s 续期，续期遇到 NATS/JetStream 瞬时错误时每 2s 重试并在截止时间安全边界前保留身份；只有 `ErrWorkerLeaseLost`、key 被释放或租约到期边界才停止消费。租约丢失后不再直接退出进程，而是暂停订阅/消费并用原 `instance_id` 自动等待重获租约；心跳 401/403 鉴权失败或进程终止信号仍退出进程。


**In short:** 同一 `worker_id` 同时只允许一个运行实例；worker 在 JetStream KV 申请带 TTL 的单实例租约，重复启动立即失败；心跳收到 401/403 时 worker 自动停止，避免已失效/被替换的实例继续消费事件。

## Decision

背景：同一份 Agent 运行包被复制到多台机器或重复启动时，多个进程会共享同一个 `worker_id`/token，竞争同一 durable consumer、互相覆盖心跳快照并可能并发处理同一资源；轮换/禁用/删除 token 后，已连上 NATS 的旧进程也仍可能继续消费事件。

- **单实例租约**：`state.KVStore` 在 `<prefix>_config` 桶中使用 `lease.<base64url(worker_id)>` key 保存 `{worker_id, instance_id, hostname, expires_at_ms}`；`AcquireWorkerLease` 通过 KV Create/Update CAS 实现竞态安全抢占，存活租约归属其他实例时返回 `WorkerLeaseHeldError`（`ErrWorkerLeaseHeld`），过期租约可被接管。租约 TTL 30s，每 10s 续约；`RenewWorkerLease`/`ReleaseWorkerLease` 校验 `instance_id`，丢失租约返回 `ErrWorkerLeaseLost`。只复用 config bucket 的 `lease.` key，不改变任何 bucket 数量或 TTL。
- **启动保护**：worker 在连接 NATS/打开 KV 后、启动 supervisor 订阅之前调用 `AcquireInstanceLease`；失败直接退出并打印持有者主机/实例/过期时间，不订阅事件、不覆盖心跳。正常退出释放租约；异常退出后租约最多 30s 自动过期。续约循环发现租约丢失时取消 supervisor context，停止消费。`state_store=file` 无 NATS KV，不提供跨进程租约（仅本地兼容模式）。
- **心跳鉴权失败停机**：worker 心跳收到 HTTP 401/403 时记录明确错误并取消运行 context，worker 优雅退出，不再继续消费事件；网络错误/5xx 继续限频重试。这样轮换/禁用/删除 Agent token 后，旧实例在下一次心跳（≤15s）即停机，配合控制面清理心跳快照实现快速下线。
- **操作约定**：一个 Agent 对应一个运行实例；需要多处部署时创建不同 `worker_id` 的 Agent 及独立 token。列表「导出运行包」仍会轮换 token 使旧包失效；即使旧进程尚未发送下一次心跳，续约/心跳失败也会自动退出。租约是同一 NATS KV/prefix 范围内的保护；不同 NATS 集群之间无法互相感知。
- 拒绝的方案：只靠文档/人工避免复制运行包（容易误操作且无失败反馈）；仅靠本地 PID/文件锁（无法阻止跨机器重复启动）；轮换 token 时依赖 NATS 断开旧连接（NATS 凭据是项目级共享，无法即时断开）；心跳失败继续运行（会消费事件但控制面不可见）。
