---
id: 56
title: "租约续期容错：60s TTL、瞬时错误重试与暂停/重获租约"

area: architecture
status: active
tags: [worker, project, lease, reliability, nats, failover]
related: [14, 33]
changed_by: []
code: [cmd/forgeagent-worker/main.go, internal/worker/lease.go, internal/worker/supervisor.go, internal/worker/heartbeat.go, internal/state/lease.go, internal/state/project_lease.go]
tests: [internal/worker/lease_test.go, internal/worker/project_lease_test.go, internal/worker/heartbeat_test.go, internal/state/lease_test.go, internal/state/project_lease_test.go]
---

# 56. 租约续期容错：60s TTL、瞬时错误重试与暂停/重获租约


**In short:** Worker 单实例租约与项目租约统一改为 60s TTL；续期遇到 NATS/JetStream 超时或断连等瞬时错误时在租约到期安全边界前持续重试，不再因单次续期失败立即停止/退场；只有确认归属丢失或本地租约耗尽时才停止消费并离开 active 身份；单实例租约丢失后进程不退出，停止消费并自动等待重获租约，恢复后继续运行。

## Decision

旧行为在续约调用返回任意错误时立即停止：worker 单实例租约 30s TTL、10s 续期，项目租约 30s TTL、5s 续期。一次 NATS 超时/连接重置就会导致整台 worker 或项目 active 角色退出，即使服务端租约仍剩余较长有效期。该行为对网络抖动过于敏感，也不能区分“租约确实被其他实例接管”与“本次续期请求暂时失败”。

- **租约参数**：worker 单实例租约 TTL 60s、每 10s 续期，失败后每 2s 重试；项目租约 TTL 60s、每 5s 续期/重试。`state` 层在调用方未传正 TTL 时的默认值同步改为 60s。
- **错误分类**：`ErrWorkerLeaseLost` / `ErrProjectLeaseLost` 表示 key 不存在、已被释放或 owner/instance 不匹配，属于确定性丢失，必须立即停止 worker 或离开项目 active 角色；其他 `get/update/renew ... nats: timeout`、连接失败等属于瞬时错误，保留当前身份并重试。
- **安全边界**：worker 维护本地续期成功后的租约截止时间，安全边界为 `min(TTL/10, 5s)`；重试时只要当前时间距离截止时间仍大于该边界就继续保留身份，达到边界即停止消费/退出 active，确保在服务端 TTL 到期、其他实例可接管之前停止消费。项目租约续期瞬时失败不会立即取消订阅或丢弃 active 角色；在安全边界内继续重试，成功后续期并重置截止时间，耗尽则离开 active 并调整订阅。
- **单实例租约丢失不退出进程**：`InstanceLease.RunRenew` 确认丢失或到期时取消当前 supervisor 运行 session（停止订阅/消费、释放项目 active 租约），主进程保留并进入 `WaitAcquire` 重试循环：沿用本进程原 `instance_id` 调用 `AcquireWorkerLease` 重获租约，成功后续期截止时间并重新启动 supervisor；期间若其他实例已持有相同 `worker_id`（`ErrWorkerLeaseHeld`）或 NATS 仍不可用，则按 2s 间隔重试并限频记录日志，不消费事件。重获后重新按 primary/standby 规则竞争项目租约，不抢占存活的 standby 租约。
- **退出条件与心跳归属**：仅心跳收到 401/403 鉴权失败或收到进程终止信号时退出进程；为避免旧进程在租约丢失期间调用 `/api/workers/offline` 覆盖新 owner 的心跳，租约丢失等待期间不发送 offline，只有仍持有/未丢失租约的最终退出才 best-effort 标记 offline。
- **日志**：worker 单实例租约首次续期失败记录 `single-instance lease renew failed ...; retrying until lease deadline`，恢复后记录成功恢复；确认丢失或到期暂停记录明确原因；等待重获期间记录 `waiting to reacquire` 或 `reacquire failed ...; retrying`，成功记录 `single-instance lease reacquired ...`。项目租约瞬时失败使用已有租约备注去重记录 `project lease renew failed ...; retrying`，确定性丢失/到期分别记录 `project lease lost` 与 `lease expired, leaving active role`。
- **未改变**：单实例独占、项目 active/standby、primary/standby grace、失败接管延迟语义与 `state_store=file` 兼容行为保持不变。本次不新增配置项。

## Consequences

- NATS/JetStream 短时抖动（约 55s 内可恢复）不再导致 worker 整机退出或项目 active 角色丢失；恢复后在原进程内自动重新续期或重获租约。
- 进程常驻后不需要依赖 Docker/systemd 重启来恢复 primary worker：网络恢复且租约空闲时 primary 可自动重新接管；若其他实例已接管，则等待其释放或过期后再获取，避免双活。
- 故障接管比旧配置略晚：项目租约 TTL 由 30s 增至 60s，primary 崩溃后 standby 接管延迟约 60s + failover grace（默认 10s），但正常网络抖动下避免了频繁误停与重复恢复。
- 网络持续不可用超过安全边界时 worker 仍会停止消费，不会在本地租约失效后继续处理事件；事件处理仍需保证 pending/JetStream 未 Ack 消息可由后续实例恢复。
