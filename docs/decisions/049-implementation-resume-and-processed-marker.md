---
id: 49
title: "实现中断恢复与已完成投递不再误标 coalesced"
area: architecture
status: amended
tags: [worker, implementation, recovery, processed, scheduler]
related: [46, 48]
changed_by: [54]
code: [internal/worker/supervisor.go, internal/worker/workflow.go]
tests: [internal/worker/workflow_test.go]
---

# 49. 实现中断恢复与已完成投递不再误标 coalesced

> 由决策 54 修订：长任务期间同 delivery 的 JetStream 重投在入口去重并延续 AckWait；`coalesced` 占位 marker 可被真实最终结果替换。

**In short:** 修复两个导致自动实现卡死的 worker 问题：已完成并写入 processed marker 的投递不再被 `completeMessage` 覆盖标记为 `coalesced`；已进入 `claiming/implementing` 且带有本流程认领标签/认领评论、同一负责人的 Issue，允许后续事件恢复实现并复用现有认领评论与 worktree，最终发布 PR。

## Decision

- **投递完成判定**：`completeMessage` 在 `resultErr==nil` 时先检查 `IsProcessed`；已由 `finishWithReason`/`finishWithState` 写入 marker 的正常成功投递不再追加 `coalesced` 标记，只有真正被 scheduler 合并且没有 marker 的投递才写入 `coalesced`。
- **中断实现恢复**：`issueImplementationDecision` 在保留 `pr_created/done/paused` 拒绝、单一 assignee、审批标签、无 review/design-in-progress 标签等守卫的前提下，允许 `state=claiming/implementing` + 配置的 claim label + `ImplementationClaimID>0` + 负责人一致时由新事件恢复；复用原认领评论 marker 与 worktree，发布成功后进入 `pr_created` 并记录新 delivery。
- **边界**：没有 claim label 或 claim 评论的 implementing 状态仍 fail closed；其他 in-progress 冲突、多 assignee、owner 不一致仍拒绝；本轮不新增自动定时补偿任务，恢复由后续事件/重放触发。

## 结果与影响

- **收益**：worker 重启/中断、OpenCode 回合超时或投递错误合并后，Issue 不再永久停在 `status/in-progress` 且无 PR；已完成投递的历史/归因不会被误标为跳过。
- **代价**：恢复实现会再次调用模型回合；模型需基于现有 worktree 变更收尾，worker 再提交推送并创建 PR。
