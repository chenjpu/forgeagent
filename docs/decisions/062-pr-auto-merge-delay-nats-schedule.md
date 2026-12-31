---
id: 62
title: "PR 自动合并冷静期：排期评论提示与 NATS 定时唤醒"
area: architecture
status: active
tags: [worker, workflow, pr, merge, nats, schedule, frontend]
related: [32, 52, 53]
changed_by: []
code: [internal/settings/settings.go, internal/eventstream/schedule.go, internal/state/store.go, internal/worker/merge_pending.go, internal/worker/workflow.go, internal/worker/supervisor.go, internal/control/connect.go, proto/forgeagent/v1/project.proto, web/src/pages/ProjectsPage.tsx]
tests: [internal/eventstream/schedule_test.go, internal/worker/workflow_test.go, internal/worker/jetstream_test.go, internal/settings/settings_test.go]
---

# 62. PR 自动合并冷静期：排期评论提示与 NATS 定时唤醒

**In short:** 无 `review_label` 的 `auto_merge` 路径满足合并条件后默认不再立即合并，而是进入可配置冷静期（`workflow.pr.auto_merge_delay`，默认 `5m`，`0s` 立即合并）。worker 在 PR 上维护单条 `forgeagent:merge-pending` 评论提示预计合并时间与取消方式，把 `MergePending` 状态写入 `ResourceState`，并通过 NATS JetStream Message Scheduling（独立 schedule stream、`Nats-Schedule: @at` + `Nats-Schedule-Target`）在到期时投递 `merge.due` 唤醒；worker 收到唤醒后重新读取 KV 状态并执行完整确定性二次校验再合并。等待期间出现新参与人评论/评审/行内评论、head 变化、CI 失败、review label、auto_merge 关闭或高风险路径时取消并原地更新同一评论。

## Decision

- **配置**：`workflow.pr.auto_merge_delay`（Go duration 字符串，默认 `5m`，范围 `0s..24h`；proto `PRWorkflowConfig.auto_merge_delay = 13`，项目工作流 PR 页可编辑）。仅作用于无 `review_label` 的 auto-merge 路径；带 `review_label` 的人工确认/合并命令路径保持立即合并。
- **排期状态**：`ResourceState.MergePending` 持久化 `PendingID`、`HeadSHA`、`ArmedAt`、`DeadlineAt`、`NoticeCommentID`、`ArmedByDelivery`、`ArmedReason` 及评论/评审基线 ID。KV 为权威状态，NATS due 消息只是唤醒提示。
- **单条排期评论**：稳定 marker `<!-- forgeagent:merge-pending pr=<n> -->`，首次创建、后续重排期/取消/合并原地编辑；排期文案显示 head 短 SHA、UTC 绝对时间与等待时长，并说明评论任意内容、加 `review_label`、新提交、CI 失败、Request changes、PR 关闭都会取消。
- **NATS 定时调度**：新增独立 scheduling stream `FORGEAGENT_<prefix>_SCHED`（`sched.<prefix>.>`，Limits retention，`allow_msg_schedules=true`，rollup），调度源 subject `sched.<prefix>.src.<project>.<pending-id>`，到期目标 `sched.<prefix>.gitea.<project>.pr.<n>.merge.due`；worker 为 owned project 建立 durable pull consumer 消费目标 subject。NATS 通过 `Nats-Schedule: @at <deadline>` 与 `Nats-Schedule-Target` 在到期时生成 `MergeDue` 唤醒消息。`MergePending` 记录 scheduled source 的 `schedule_stream` 与 `schedule_seq`（`PubAck.Stream/Sequence`），取消时在 KV 清空并持久化后 best-effort `Stream.DeleteMsg(seq)` 主动删除未到期消息；删除失败/不存在/已到期只记日志，仍由 `PendingID` 校验与 reconcile 兜底，不阻塞取消动作。
- **到期二次校验**：worker 将 due 转为 `kind=merge action=due` 系统事件（绕过参与人校验，不触发模型、不推进评论/评审游标）；读取 `MergePending`，校验 `PendingID`/`HeadSHA`/deadline/基线，再重新检查 PR 状态、head、CI、Request changes、review_label、高风险与 auto_merge；仍满足才执行既有 `performWorkflowMerge`，否则取消并更新评论。若 worker 时钟早于 deadline，due 消息 `NakWithDelay` 剩余时间后重投；reconcile 仍作为过期 pending 的兜底并可触发同一二次校验路径。
- **取消与重排期**：任何新参与人评论、新评审/行内评论、head 变化、检查失败、review label、auto_merge 关闭或高风险升级都会清空 pending 并原地更新评论为已取消/原因；旧 due 因 `PendingID` 不匹配自动 no-op。新事件满足条件时生成新 `pending_id` 并发布新的 scheduled 消息。合并成功原地更新评论为已自动合并。
- **幂等**：同一 head 有效 pending 期间重复 status/事件不重置 deadline、不重复发评论/调度；重复 due、worker 重启、取消后旧 due 均通过 KV 状态与 Gitea `head_commit_id` 守卫幂等。

## Consequences

- 自动合并前给人类留出反应窗口并明确告知截止时间与取消方式；默认 5 分钟可通过项目配置调整或设 `0s` 恢复原行为。
- 定时调度不依赖 worker 内存 ticker，NATS 持久化 scheduled message；worker 重启/租约切换后由 durable consumer 继续消费。
- 不新增模型调用；合并条件判断仍全部在 Go 确定性守卫内。部署需 NATS 服务端支持 message scheduling（`allow_msg_schedules`）。
- 需新增独立 schedule stream 与 consumer，NATS 账号需要有创建/访问对应 stream 的权限。
