---
id: 45
title: "投递历史跳过原因：worker 在 processed marker 记录确定性原因并在历史展示"
area: storage
status: amended
tags: [delivery, history, skip, reason, worker]
related: [3, 40]
changed_by: [52]
code: [internal/state/store.go, internal/state/kv.go, internal/worker/supervisor.go, internal/database/models.go, internal/database/delivery_history.go, internal/control/delivery_history.go, web/src/pages/DeliveryHistoryTab.tsx]
tests: [internal/worker/supervisor_test.go, internal/control/delivery_history_test.go]
---

# 45. 投递历史跳过原因：worker 在 processed marker 记录确定性原因并在历史展示

> 由决策 52 修订：`workflow_handled` 可携带确定性细节（`workflow_handled: <detail>`），控制台按前缀本地化展示；合并命令被拦截时另在 PR 维护单条原因通知评论。

**In short:** worker 结束一个 accepted 投递但不产生回复时，在 processed marker 额外写入小写原因码（`not_triggered` / `project_paused` / `repo_mismatch` / `resource_not_found` / `unconfigured_project` / `workflow_handled`）；控制面历史投影将其写入 `delivery_attempts.reason` 与 `delivery_records.latest_reason`，历史列表、详情与尝试快照时间线展示可读原因；旧 worker 无原因时回退显示 `handled_without_reply`。

## Decision

- **原因码集合**：`not_triggered`（触发条件未命中）、`project_paused`、`repo_mismatch`、`resource_not_found`、`unconfigured_project`、`workflow_handled`（workflow 已处理无需模型）；worker 通过可选接口 `MarkProcessedByReason(delivery, workerID, reason)` 写入 KV `deliveries`/文件状态 processed marker（`reason` 字段），旧存储/测试 fake 继续走原 `MarkProcessedBy` 兼容。
- **历史投影**：`ProcessedDelivery.Reason` 写入 `DeliveryAttemptRecord.Reason` 与 DB 列 `delivery_attempts.reason` / `delivery_records.latest_reason`（migration `0010_delivery_skip_reason`）；无回复终态 `skipped` 原因缺失时（旧 worker）投影为 `handled_without_reply`，不伪造原因。
- **控制台**：历史列表状态列显示「已跳过 + 跳过原因」，详情显示「跳过原因」，尝试快照时间线新增原因列与本地化文案；有回复的成功/失败/死信投递不填跳过原因。
- **边界**：仅记录确定性短原因码，不记录报错原文、评论正文或模型输出；真正失败/DLQ 继续使用 `error_code` 与 `status`。

## Consequences

- 用户能直接分辨「未触发」「项目暂停」「资源不存在」「workflow 已处理」等跳过原因，不再只看到笼统的 `skipped`。
- 原因码为有限集合，后续新增跳过路径需同步 worker 原因码与 UI 映射；不改写既有历史记录。
