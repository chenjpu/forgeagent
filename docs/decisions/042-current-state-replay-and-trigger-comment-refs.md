---
id: 42
title: "重放语义为 Gitea 当前状态重评：不存 webhook body，仅记录定位元数据与触发评论 ID"
area: architecture
status: active
tags: [replay, webhook, metadata, gitea, trigger-comment, context]
related: [2, 3, 38, 40, 41]
changed_by: []
code: [internal/event/event.go, internal/gitea/normalize.go, internal/control/connect.go, internal/control/connect_deliveries.go, internal/control/server.go, internal/worker/supervisor.go, internal/worker/prompt.go, web/src/pages/DeliveriesPage.tsx, web/src/pages/DeliveryHistoryTab.tsx]
tests: [internal/relay/server_test.go, internal/control/delivery_history_test.go]
---

# 42. 重放语义为 Gitea 当前状态重评：不存 webhook body，仅记录定位元数据与触发评论 ID

**In short:** 正常投递与重放都只从 webhook 取“触发了什么”的元数据（webhook 事件只负责触发，内容/状态必须由 worker 回查 Gitea API）；投递历史不保存 webhook 原始 body、评论正文或 diff。历史根记录与可恢复忽略 receipt 保存资源/评论定位元数据（`domain/number`、消息 URL、`trigger_comment_id`、`reply_comment_id` 等），重放生成携带这些 ID 的新事件，worker 拉取 Gitea 当前 Issue/PR/评论/diff 后按当前状态重新评估；触发评论缺失时记录告警并继续当前状态重评，控制台明确提示重放不是原始 webhook 时刻上下文的逐字节复现。

## Decision

- **不保存 webhook body**：历史台账、尝试快照、ignored receipts 均不存 webhook 原始 JSON、评论/Issue/PR 正文、diff、prompt 或模型完整输出；继续遵守决策 2/3 的元数据边界与 Gitea 权威源。
- **保存定位 ID，不把 ID 当内容**：事件与 proto `Event` 新增 `trigger_comment_id`（评论类 webhook 的 `comment.id` 元数据，仅非负校验）；`gitea.Normalize` 归一化时填充，控制面重放/重新投递从历史根记录或 URL 锚点恢复该字段（`replay_of`/`reply_comment_id` 语义保持决策 38）。历史根记录继续保存 `trigger_comment_id`、当前/原始回复评论 ID 等定位信息。
- **重放语义 = current-state replay**：`ReplayEvent`/`ReplayDelivery`/`ReplayDLQ`/`RedeliverIgnoredReceipt` 重建事件后，worker 仍调用 Gitea API 拉取当前 Issue/PR/评论/diff 再评估触发与 workflow；不尝试通过 delivery ID 反查 Gitea 侧历史 webhook body（不可稳定获取且字段与 REST API 不同）。重放得到的上下文可能与原始 webhook 时刻不同（评论被编辑/删除、Issue 关闭、PR head 变化等），这是当前语义而非缺陷。
- **上下文漂移显式化**：worker 在拉取资源后若 `trigger_comment_id>0`，在当前评论列表中定位该评论：存在则记录 `trigger comment located`，缺失则输出 `WARNING trigger comment missing ... continuing with current state`（不静默假装仍是原始上下文）；prompt 中注明 trigger comment ID 及内容来自当前 Gitea，由模型核对是否仍存在。
- **控制台提示**：投递历史详情抽屉显示触发评论链接与「重放将基于 Gitea 当前状态重新评估，可能与原始 webhook 时刻的上下文不同」提示；历史/在途重放按钮带同一提示。若未来需要精确故障复盘，另设独立的、短保留、脱敏、受控的诊断快照能力（默认不开启），不写入投递主历史。

## 拒绝的替代方案

- **把 webhook 原始 body 存进投递历史**：形成第二份 Gitea 历史、体积/敏感信息/安全与 schema 兼容成本高，且与决策 2/3 冲突。
- **仅记 delivery ID 并在重放时回查 Gitea webhook 投递记录**：Gitea/Forgejo 并不保证按 delivery ID 可取回历史 payload，且 webhook payload 字段与 REST API 不一致；不可靠。
- **让重放伪装成原始 webhook 上下文**：若评论/Issue/PR 已变化会产生误导；必须显式记录定位 ID 与漂移告警，并把语义定义为当前状态重评。
