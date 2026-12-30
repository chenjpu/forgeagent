---
id: 55
title: "reconcile 合成事件的回复补录进投递历史台账"
area: storage
status: active
tags: [delivery, history, reconcile, reply, console]
related: [40, 45, 54]
changed_by: []
code: [internal/control/delivery_history.go, web/src/pages/DeliveryHistoryTab.tsx, web/src/lib/i18n.ts]
tests: [internal/control/delivery_history_test.go]
---

# 55. reconcile 合成事件的回复补录进投递历史台账

**In short:** worker reconcile 在本地 scheduler 产生的 `reconcile-<ts>-<domain><number>` 合成事件不经过 relay webhook，没有 accepted KV event；控制面投递历史投影额外读取 KV `replies` 中 delivery 以 `reconcile-` 开头的记录，幂等生成一条合成的根投递与 success 尝试（kind=reconcile / action=swept / actor=reconcile / trigger=reconcile，带 replyCommentId、worker/session、PR/Issue 链接与 processed marker 中的实现/PR 元数据），让延迟补偿回复在历史列表和详情中可查、可跳转。

## Decision

- **投影来源**：`SyncDeliveryHistory` 在既有 accepted webhook events 投影后，扫描 `ListReplies` 中 `reconcile-` 前缀的回复；若同一 `project+delivery` 已有 accepted event 则跳过（由事件路径处理），否则合成记录。
- **元数据**：从 reply 的 `Key/Domain/Number/Project` 恢复资源；根记录 `kind=reconcile`、`action=swept`、`actor=reconcile`，URL 由项目 `gitea_url + repo + pulls|issues/<number>` 生成；尝试 `trigger=reconcile`、`status=success`、`reply_action=created`，时间取回复时间（缺失时用 processed marker/当前时间），并合并 processed marker 的 implementation/PR/linked issues 元数据。
- **触发评论**：worker 在 reconcile 合成事件上携带最新漏处理的参与人评论 ID，并在 `ReplyRecord.TriggerCommentID` 记录；投影优先使用 reply 的 `trigger_comment_id`，缺失时（旧 worker 存量）回退到同资源、回复时间之前最近一条 accepted 评论事件 URL 中的 `#issuecomment-<id>`。根记录写入 `trigger_comment_id`，URL 追加 `#issuecomment-<trigger>`，控制台详情「触发评论」可直达原始触发评论。
- **幂等**：复用 `UpsertDeliveryAttempt`；根记录与终态尝试不可变，重复投影不产生重复记录。
- **控制台**：历史详情/尝试时间线展示触发类型「reconcile 巡检」，回复评论链接可跳转；原有 webhook 历史行为不变。
- **存量数据**：reconcile 回复在 KV `replies` TTL 内（默认 24h）时，部署新控制面后会自动补录进历史台账。

## Consequences

- reconcile 补偿产生的回复（如 PR #171 评论 #4325 / `reconcile-1798619155027411000-pr171`）不再只存在于 Gitea，历史列表中可见状态、回复评论 ID 与快捷链接。
- 历史列表同时保留原始投递（可能为 skipped/coalesced）和 reconcile 补偿记录，便于排查投递延迟/丢事件。
- 不修改 proto 与数据库 schema；不保存 webhook 原文或评论正文。
