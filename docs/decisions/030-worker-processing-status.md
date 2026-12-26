---
id: 30
title: "虚拟员工心跳处理状态与总览展示优化"
area: frontend
status: active
tags: [worker, heartbeat, overview, scheduler, connectrpc, console]
related: [5, 12]
changed_by: []
code: [internal/scheduler/scheduler.go, internal/worker/heartbeat.go, internal/state/iface.go, internal/control/connect.go, proto/forgeagent/v1/runtime.proto, web/src/pages/OverviewPage.tsx]
tests: [internal/scheduler/scheduler_test.go, internal/worker/supervisor_test.go]
---

# 30. 虚拟员工心跳处理状态与总览展示优化

**In short:** worker 心跳 summary 新增本进程正在处理的资源 key 数量与列表（`processing`/`processing_keys`，来自 scheduler `ActiveKeys`）；总览的「虚拟员工状态」表把共享 KV `pending_total` 列替换为按 worker 的「处理状态」列（处理中 N / 空闲 / 未上报 / 离线 `-`），全局待处理数量继续由总览统计卡展示。

## Decision

- **为何不按 worker 拆分 pending**：`<prefix>_pending` 是项目级共享 resource outbox，用于崩溃恢复与合并；同一项目多个 worker 共享该状态，直接展示到每个 worker 会误导。总览顶部已有全局待处理卡片。
- **数据来源**：`scheduler.Scheduler.ActiveKeys()` 返回当前 `running` 的资源 key（排序）；`Supervisor.snapshotSummary()` 写入 `WorkerSummary.Processing *int` 与 `ProcessingKeys []string`；未启动 scheduler 的测试/旧路径报告 0。
- **兼容性**：proto `WorkerSummary` 新增 `optional int32 processing = 7`（未设置表示旧版 worker 未上报）与 `repeated string processing_keys = 8`；保留 `pending_total`/`pending` 字段与 JSON 结构不变，旧 worker 心跳仍可解析。
- **控制台**：`OverviewPage` 的虚拟员工表移除共享 `pendingTotal` 列，改为「处理状态」：离线显示 `-`，旧 worker 无 `processing` 显示「未上报」，`processing=0` 显示「空闲」，`processing>0` 显示「处理中 (N)」（hover title 列出资源 key）；全局 pending 继续显示在顶部统计卡。
