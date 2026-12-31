---
id: 63
title: "工作流显式触发收敛与未寻址反馈延迟上下文"
area: architecture
status: active
tags: [worker, workflow, issue, pr, trigger, feedback, context]
related: [32, 57, 58, 59, 60, 62]
changed_by: []
code: [internal/state/store.go, internal/worker/workflow.go, internal/worker/deferred_feedback.go, internal/worker/supervisor.go, internal/worker/merge_pending.go]
tests: [internal/worker/workflow_test.go]
---

# 63. 工作流显式触发收敛与未寻址反馈延迟上下文

**In short:** 工作流模型轮次必须由明确指令触发：Issue 设计只认显式 `@机器人` + 设计启动/确认命令；PR 带 `review_label` 时只有显式 `@机器人`/slash 反馈或指定评审人的正式 `REQUEST_CHANGES` 评审自动进入 `pr_repair`，普通评论、`COMMENTED` 评审、未 `@机器人` 的行内评论和 `APPROVED` 评审不再自动调用模型，而是写入有界/脱敏的 `ResourceState.DeferredFeedback` 作为后续显式触发轮次的上下文。无 `review_label` 的 auto-merge 路径只允许人类评论/评审取消 pending，不再由评论/评审事件开始或重排倒计时；排期仍只由 status/state/label/reconcile 等系统事件或到期 due 驱动。

## Decision

- **Issue 设计显式触发**：启动严格依赖 `start_commands` + 显式 `@机器人` 或触发标签/重放；评审阶段只处理明确 `@机器人`/slash 命令。未寻址的普通 Issue 评论不调用模型、不回复，推进游标并写入 `DeferredFeedback`；下一次显式设计/评审轮次把延迟反馈作为仅上下文提示注入，模型轮次成功后清除；确定性批准时清理延迟反馈。
- **PR 带 `review_label` 的触发边界**：
  - 显式 `@机器人`/slash 的评论、评审评论或行内评论仍触发 `pr_repair`；
  - 指定评审人（`RequestedReviewers` 或 `default_reviewers` 快照）提交的 `REQUEST_CHANGES` 评审即使无 `@机器人` 也可触发，并携带该评审下的新行内评论；
  - 普通 `COMMENTED` 评审无 `@机器人`、非指定评审人的 `REQUEST_CHANGES`、未寻址行内评论只记录为 `DeferredFeedback` 并推进游标，不调用模型，也不在该事件上自动合并；
  - `APPROVED`/`PENDING`/`DISMISSED` 评审及其附带行内备注不触发修复、不进入延迟反馈；纯 `merge_commands` 精确命令与既有合并确认/守卫逻辑保持不变；
  - 状态（status）事件仍不消费反馈游标，发现未处理反馈时等待正常事件；延迟反馈与当前显式反馈一起进入下一次 `pr_repair` prompt，模型轮次成功后清除（失败重试保留且按 kind+ID 去重）。
- **延迟上下文存储**：`ResourceState.DeferredFeedback` 保存 `kind/comment/review/inline`、ID、作者、路径、评审状态和经过 `sanitizeCheckpointText` 脱敏限长（≤1200 字符、最多 12 条）的正文；不是新的触发源，下一轮明确提示其仅作上下文、不代表新命令；成功轮次通过 `workflowDecision.ClearDeferredFeedback` 清理。
- **无 `review_label` auto-merge 路径**：评论/评审事件仅可取消已存在的 `MergePending`（命中新反馈基线时），不会创建、重启或立即执行排期；只有 `status`/`state`/`label`/`reconcile` 事件或已有 pending 到期 due 才能 arm/merge。被忽略的人类评论事件推进评审/评论游标；已有 NATS 调度删除、`PendingID` stale no-op 与 reconcile 兜底不变。

## Consequences

- 人类之间的 PR 讨论和 Issue 讨论不会误触发 AI 改代码，降低 token 消耗与误操作风险；指定评审人的正式 `REQUEST_CHANGES` 仍保持自动修复闭环。
- 被忽略的普通反馈不会丢失上下文：下一次明确 `@机器人` 时模型能看到此前讨论；上下文经过脱敏与数量/长度限制，不重复注入或无限增长。
- 自动合并等待期间人类评论不会反向开启新倒计时；仍需由 CI/状态/PR 更新等合格系统事件重新排期。
- 无新增配置项或模型调用；纯合并命令、人工评审确认立即合并、自动合并 guard 与 NATS 定时调度语义保持不变。
