---
id: 38
title: "手动重放覆盖原回复评论并保留投递关联"
area: architecture
status: active
tags: [replay, comments, idempotency, workflow]
related: [32, 36]
changed_by: []
code: [internal/event/event.go, internal/state/iface.go, internal/state/kv.go, internal/control/server.go, internal/control/connect.go, internal/worker/replay.go, internal/worker/supervisor.go, internal/worker/workflow.go, internal/worker/attribution.go, web/src/pages/RepliesPage.tsx]
tests: [internal/worker/supervisor_test.go, internal/worker/workflow_test.go, internal/control/server_test.go, internal/state/kv_test.go]
---

# 38. 手动重放覆盖原回复评论并保留投递关联

**In short:** 控制面手动重放（EventService.ReplayEvent / DLQService.ReplayDLQ 及兼容 REST）在事件上携带 `replay_of`（原 delivery）与 `reply_comment_id`（从 ReplyRecord 解析的原 bot 评论 ID）；worker 校验目标必须是带 ForgeAgent marker 的 bot 评论后 `EditComment` 原地覆盖，原评论缺失或 404 时回退新建，永远不覆盖人类评论。同一 delivery 的自动重试与 webhook 重投递仍走原有幂等跳过逻辑，不进入编辑路径。

## Decision

- **事件关联**：`event.Event` 新增 `replay_of`、`reply_comment_id`（`Validate` 校验 delivery 字符集与非负 ID）；protobuf `Event` 同步字段，保持向后兼容。
- **回复记录**：`state.ReplyRecord` 新增 `comment_id`（实际创建/编辑的 Gitea 评论 ID）与 `replay_of`；所有 worker 回复写入点（普通回复、workflow 设计轮次、设计确认回复）填充。KV 提供 `FindReplyByDelivery`，优先匹配有 `comment_id` 的精确 delivery，其次 `replay_of` 根关联，最后兼容无 comment_id 的旧记录；控制面通过可选 `ReplyLookupBackend` 调用并回退扫描 `ListReplies(500)`。`ReplyService.ListReplies` 暴露 `comment_id`/`replay_of`，控制台回复记录页展示。
- **重放目标解析**：`ReplayEvent` 使用请求中的 `delivery` 作为 `replay_of`；`ReplayDLQ` 使用原事件 `replay_of` 或原 delivery。控制面解析原回复评论 ID 写入新事件，新 delivery 仍为 `replay-<ts>-<n>`。不按资源最新评论反查或覆盖。
- **worker 安全校验**：`findReplayTargetComment` 仅接受同时满足含 `forgeagent:v1` marker 且作者为项目 bot 账号（未配置 bot 用户名时要求 marker）的评论；显式 `reply_comment_id` 优先，未命中时按 `replay_of` marker 匹配。人类评论（即使引用/伪造 marker）绝不编辑，记录日志并回退新建。
- **写回语义**：重放回复正文包含新 `delivery=<replay>` marker 与 `replay_of=<root>`；编辑成功更新原评论且不增加评论数；目标缺失/已删除或 `EditComment` 404 时回退 `CreateComment`；其他编辑错误直接失败进入重试，不静默追加重复评论。同一 delivery 已存在 marker 时仍跳过重复写入。
- **workflow 重放**：设计轮次按 `replay_of`/`reply_comment_id` 编辑原设计评论或 placeholder，保持 `design_round` 不递增，不新建 `rN+1`；设计确认重放编辑原确认回复并保留 `approved_by/at/round/comment_id/design_comment_id`，原件缺失时重建并更新 `approved_reply_comment_id`；审批回复同样写 `ReplyRecord.comment_id`。
- **webhook 重投递边界**：Gitea/Forgejo 服务端 webhook 重投递沿用同一 `X-Gitea-Delivery`，由 relay 去重与 worker `processed/<delivery>`、评论 marker 幂等跳过；若出现新 delivery 则按正常事件评估触发，不自动覆盖旧回复。只有控制面显式手动重放（`replay=true` 且携带 `replay_of`）进入原地覆盖路径。
- **审计与可观测**：`ReplyRecord.comment_id/replay_of` 与 `ResourceState.Checkpoint.last_reply_id`（编辑后仍指向同一评论 ID）保持一致；日志仅记录 comment ID/delivery，不输出评论原文或凭据。

## Consequences

- 手动重放已回复事件不再在 Issue/PR 讨论区追加重复评论，原评论获得最新结果并保持可追溯的投递链。
- 无关联或目标缺失时保持新建兜底，旧行为与 webhook 自动重试不受影响。
- 设计轮次与批准记录不会因重放产生额外轮次或篡改批准审计字段。
