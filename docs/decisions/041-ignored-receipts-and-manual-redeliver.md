---
id: 41
title: "可恢复忽略记录：项目暂停等可重放忽略单独落库、自动过期与手工重新投递"
area: storage
status: active
tags: [webhook, ignored, receipts, redeliver, retention]
related: [3, 40]
changed_by: []
code: [internal/database/models.go, internal/database/ignored_receipts.go, internal/control/ignored_receipts.go, internal/control/connect_deliveries.go, internal/relay/server.go, web/src/pages/IgnoredReceiptsPanel.tsx]
tests: [internal/database/ignored_receipts_test.go, internal/control/delivery_history_test.go, internal/relay/server_test.go]
---

# 41. 可恢复忽略记录：项目暂停等可重放忽略单独落库、自动过期与手工重新投递

**In short:** relay 仍直接忽略机器人事件/不支持事件/重复/验签失败等 webhook（不入事件流、不入投递历史，只做 24h KV 接收审计）；但 `project paused` 这类可恢复的忽略在 relay 归一化后保留完整元数据写入 KV 审计，由控制面投影到独立的 `ignored_receipts` 表（仅元数据、7 天自动清理、不手工删除）。取消暂停后 operator 可通过 `DeliveryService.RedeliverIgnoredReceipt` 生成新的 `redeliver-...` accepted 投递重新进入处理链路，原 receipt 标记 `redelivered` 并记录新 delivery 与操作者；不把它改写成 processed，也不复用原 delivery。

## Decision

- **可恢复忽略白名单**：目前仅 `project paused`（`reason_code=project_paused`）。relay 将项目暂停判断移到验签、payload 归一化、仓库校验之后，使审计包含 domain/number/kind/action/actor/URL 等元数据，仍返回 200 ignored 且不发布事件流；`bot_account`、`unsupported_event`、`duplicate`、`invalid_signature`、`repository_mismatch`、`invalid_payload` 等不可恢复忽略继续只保留 24h KV 接收审计与日志，不写 DB。
- **独立表 `ignored_receipts`**：`project_id + delivery` 唯一，字段仅 `event/domain/number/kind/action/actor/url/reason_code/received_at/status/redelivered_delivery/redelivered_by/redelivered_at`；不存 webhook 原文、评论正文、签名或密钥。状态 `pending → redelivered`，幂等 upsert 不重置已重投状态；按 `received_at` 超过 7 天自动清理（`PruneIgnoredReceipts`），不提供手工删除。
- **投影边界**：`SyncDeliveryHistory` 处理 `status=ignored` 且 `reason_code` 命中白名单、并具备 `domain/number` 的审计事件时 upsert `ignored_receipts`；投递历史 `delivery_records/attempts` 仍只记录 `accepted` 投递（决策 40）。NATS-only 模式 `ListIgnoredReceipts` 返回 `available=false`，`RedeliverIgnoredReceipt` 返回 `unimplemented`。
- **重新投递**：`DeliveryService.ListIgnoredReceipts`（viewer+）读取；`RedeliverIgnoredReceipt`（operator+）校验 reason_code 白名单、状态仍为 pending、项目当前未暂停，生成新 `redeliver-...` 普通事件（`replay=false`、无 `replay_of`，按正常触发链评估），发布成功后原子标记 receipt 为 `redelivered` 并记录新 delivery 与操作者；重复重投返回 `failed_precondition`。不把 ignored 事件直接改为已处理，也不编辑旧回复。
- **控制台**：「接收审计（24h）」Tab 顶部增加「可恢复的忽略记录（7天自动清理）」表格，展示状态、原因、新投递 delivery，并为 operator+ 提供「重新投递」按钮；其余短期接收审计仍来自 KV `events` 且不可重放。

## 拒绝的替代方案

- **忽略记录全部入库并手工删除**：机器人事件/重复 webhook/验签失败量不可控且大多不可重放，手工删除运维负担大、留存口径不一致；拒绝。
- **把重新投递直接写成原 delivery 的成功 attempt**：原 ignored 从未进入事件流也没有 worker 执行，伪装成已处理会破坏历史事实；重新投递必须生成新的 accepted delivery 并走完整历史/尝试链路。
- **直接重放所有 ignored 类型**：bot 自己的事件或 unsupported event 即使重投结果仍相同，还可能造成重复处理；只允许可恢复白名单并需先解除阻塞条件（取消暂停）。
