---
id: 54
title: "长任务期间 JetStream 重投去重：不重复入队、不误标 coalesced（修订决策 49）"
area: architecture
status: active
tags: [worker, jetstream, redelivery, scheduler, coalesced, processed]
related: [40, 49]
changed_by: []
code: [internal/worker/supervisor.go, internal/state/kv.go, internal/state/store.go]
tests: [internal/worker/jetstream_test.go, internal/state/store_test.go, internal/state/kv_test.go]
---

# 54. 长任务期间 JetStream 重投去重：不重复入队、不误标 coalesced（修订决策 49）

**In short:** worker 在 `onMessage` 入口按 `project:delivery` 维护处理中集合：同一 delivery 仍在处理中时，JetStream 重投只调用 `msg.InProgress()` 延续 AckWait，不再提交到 scheduler、不会触发 pending 替换与 `coalesced` 标记；`recoverPending*` 也跳过处理中的 delivery。processed marker 仍不可变，但允许真实的最终结果替换先前写入的 `coalesced` 占位 marker（KV 用 CAS Update，文件存储同语义）。

## Decision

- **处理中去重**：`Supervisor` 增加 `inflightDeliveries` 集合与 `beginInflightDelivery`/`endInflightDelivery`/`deliveryInflight`。NATS 消息进入 scheduler 前先登记；回调结束时移除。
- **重投处理**：同一 delivery 处理中再次收到 JetStream 重投时，记录日志并调用 `msg.InProgress()` 延续 AckWait 后直接返回，不创建新的 scheduler pending 项，避免长模型轮次（> `ack_wait`）期间的重投触发“后到重投替换前到 pending -> callback(nil) -> 写 coalesced marker”的错误路径。
- **pending 恢复**：`recoverPendingForProject`/`recoverPendingOwned` 跳过当前处理中的 delivery，避免再次提交同 delivery。
- **marker 修正**：`MarkProcessedResult`（KV 与 FileStore）对已有真实 marker 保持不可变；但如果已有 marker 是 `coalesced` 占位且新结果为非 `coalesced` 的真实结果，则允许替换，保证历史投递不被错误标为跳过。
- **保留原合并语义**：真正不同 delivery 在同一资源 key 忙时仍按 scheduler 规则合并到最新 pending；只有重复的同一 delivery 被入口去重。

## Consequences

- 长耗时实现/模型轮次不再因 30s AckWait 重投被误标 `coalesced`，也不会导致回复延迟到下一次 reconcile。
- 不需要人工再次评论；原事件在完成后正常回写回复与 processed marker。
- 坏情况下的防御：即使历史数据/竞态提前写入了 `coalesced` 占位，真实完成结果也能覆盖它。
- 相关行为回归测试覆盖同 delivery 重投、长处理、pending 恢复和 marker 替换语义。
