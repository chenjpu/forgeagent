---
id: 31
title: "Reconcile 与共享 pending outbox 去重"
area: architecture
status: active
tags: [worker, reconcile, pending, multi-worker, dedupe]
related: [3, 12, 20]
changed_by: []
code: [internal/worker/supervisor.go]
tests: [internal/worker/supervisor_test.go]
---

# 31. Reconcile 与共享 pending outbox 去重

**In short:** worker 的 reconcile 在扫描资源前跳过共享 `<prefix>_pending` 中已有待处理事件的资源；抓取 Gitea 评论后重新读取共享 resource 状态中的最新 `LastCommentID`，并在提交合成事件前再次检查 pending，防止多 worker 对同一资源并发执行/重复回复。

## Decision

- **问题**：多 worker 共享项目时，reconcile 在每个 worker 本地定时运行并直接向本地 scheduler 提交合成 `reconcile` 事件（不走 NATS 消费）。如果另一个 worker 正在处理同一资源的正常事件（共享 pending outbox 中已有条目、`LastCommentID` 尚未推进），reconcile 会重复提交并留下第二个 pending/可能重复回复。
- **修正**：
  1. reconcile 开始扫描前读取 `PendingByKey()`，跳过已有 pending 的资源；
  2. 拉取 Gitea Issue 评论后重新读取 `store.Resource(key)`，基于最新共享 `LastCommentID` 判断是否有新人工评论；
  3. 提交合成事件前再次检查 `PendingByKey()`，若期间出现正常 pending 则跳过；
  4. 合成事件仍走本机 scheduler 与既有幂等回写 marker，不改变正常 JetStream 消费语义。
- **边界**：pending 检查与 scheduler 提交之间仍有极小竞态窗口，但共享 `Resource` 游标更新后不会重复推进；彻底跨 worker 资源锁需要新的 KV 租约设计，当前先以 pending/游标双重检查消除常见多 worker 重复。
