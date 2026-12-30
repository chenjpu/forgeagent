---
id: 56
title: "租约续期容错：60s TTL、瞬时错误重试与到期前主动停机"
area: architecture
status: active
tags: [worker, project, lease, reliability, nats, failover]
related: [14, 33]
changed_by: []
code: [internal/worker/lease.go, internal/worker/supervisor.go, internal/state/lease.go, internal/state/project_lease.go]
tests: [internal/worker/lease_test.go, internal/worker/project_lease_test.go, internal/state/lease_test.go, internal/state/project_lease_test.go]
---

# 56. 租约续期容错：60s TTL、瞬时错误重试与到期前主动停机

**In short:** Worker 单实例租约与项目租约统一改为 60s TTL；续期遇到 NATS/JetStream 超时或断连等瞬时错误时在租约到期安全边界前持续重试，不再因单次续期失败立即停止/退场；只有确认归属丢失或本地租约耗尽时才停止消费并离开 active 身份。

## Decision

旧行为在续约调用返回任意错误时立即停止：worker 单实例租约 30s TTL、10s 续期，项目租约 30s TTL、5s 续期。一次 NATS 超时/连接重置就会导致整台 worker 或项目 active 角色退出，即使服务端租约仍剩余较长有效期。该行为对网络抖动过于敏感，也不能区分“租约确实被其他实例接管”与“本次续期请求暂时失败”。

- **租约参数**：worker 单实例租约 TTL 60s、每 10s 续期，失败后每 2s 重试；项目租约 TTL 60s、每 5s 续期/重试。`state` 层在调用方未传正 TTL 时的默认值同步改为 60s。
- **错误分类**：`ErrWorkerLeaseLost` / `ErrProjectLeaseLost` 表示 key 不存在、已被释放或 owner/instance 不匹配，属于确定性丢失，必须立即停止 worker 或离开项目 active 角色；其他 `get/update/renew ... nats: timeout`、连接失败等属于瞬时错误，保留当前身份并重试。
- **安全边界**：worker 维护本地续期成功后的租约截止时间，安全边界为 `min(TTL/10, 5s)`；重试时只要当前时间距离截止时间仍大于该边界就继续保留身份，达到边界即主动停止/退出，确保在服务端 TTL 到期、其他实例可接管之前停止消费。项目租约续期瞬时失败不会立即取消订阅或丢弃 active 角色；在安全边界内继续重试，成功后续期并重置截止时间，耗尽则离开 active 并调整订阅。
- **日志**：worker 单实例租约首次续期失败记录 `single-instance lease renew failed ...; retrying until lease deadline`，恢复后记录成功恢复；确认丢失或到期停止记录明确原因。项目租约瞬时失败使用已有租约备注去重记录 `project lease renew failed ...; retrying`，确定性丢失/到期分别记录 `project lease lost` 与 `lease expired, leaving active role`。
- **未改变**：单实例独占、项目 active/standby、primary/standby grace、失败接管延迟语义与 `state_store=file` 兼容行为保持不变。本次不新增配置项。

## Consequences

- NATS/JetStream 短时抖动（约 55s 内可恢复）不再导致 worker 整机退出或项目 active 角色丢失；恢复后自动重新续期。
- 故障接管比旧配置略晚：项目租约 TTL 由 30s 增至 60s，primary 崩溃后 standby 接管延迟约 60s + failover grace（默认 10s），但正常网络抖动下避免了频繁误停与重复恢复。
- 网络持续不可用超过安全边界时 worker 仍会主动停止，不会在本地租约失效后继续消费事件；事件处理仍需保证 pending/JetStream 未 Ack 消息可由后续实例恢复。
