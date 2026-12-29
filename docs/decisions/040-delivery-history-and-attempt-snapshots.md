---
id: 40
title: "投递历史台账：根投递记录 + 只追加的处理/重放尝试快照"
area: storage
status: active
tags: [delivery, history, replay, snapshot, audit]
related: [2, 3, 38]
changed_by: []
code: [internal/database/models.go, internal/database/delivery_history.go, internal/control/delivery_history.go, internal/control/connect_deliveries.go, web/src/pages/DeliveriesPage.tsx, web/src/pages/DeliveryHistoryTab.tsx]
tests: [internal/database/delivery_history_test.go, internal/control/delivery_history_test.go]
---

# 40. 投递历史台账：根投递记录 + 只追加的处理/重放尝试快照

**In short:** 已完成的投递从 JetStream 有界观测迁移到关系型数据库长期历史台账：一条投递一个根记录（`delivery_records`，`project_id + delivery` 唯一），每次处理/手动重放追加一条只含元数据的尝试快照（`delivery_attempts`），重放不新增根投递记录；历史页展示最新摘要 + 重放次数 + 尝试时间线，重放沿用决策 38 原地覆盖原 bot 评论。NATS-only 部署不启用历史（返回 `available=false`）。

## Decision

- **在途与历史分离**：JetStream KV 的 `pending`/`replies`/`events`/`processed`/`dlq` 继续作为有界实时协调与观测；控制台投递页拆「在途」「历史」两个 Tab，在途仅显示处理中的投递，终态投递进入历史。历史不存 webhook 原文、评论正文、标题、diff、token/secret 或原始堆栈，继续遵守决策 2 的元数据边界。
- **根记录不可变**：`delivery_records` 保存 `project_id/delivery/repo/domain/number/kind/action/actor/url/trigger_comment_id/received_at` 等投递身份字段；最新摘要（`latest_status/latest_worker_id/latest_session_id/current_reply_comment_id/original_reply_comment_id/replay_count/latest_attempt_no/replay_in_progress/last_processed_at/last_replayed_at`）由全部尝试快照派生，不覆盖投递身份。
- **尝试快照只追加**：`delivery_attempts` 每次处理或手动重放一条，记录 `attempt_no/attempt_delivery/trigger(initial|manual_replay|dlq_replay)/replay_of/requested_by/requested_at/worker_id/session_id/status/started_at/finished_at/duration_ms/error_code/reply_comment_id/reply_action/usage_delivery`；唯一键 `(project_id, attempt_delivery)` 与 `(project_id, root_delivery, attempt_no)`。进入终态的快照不可再被后续重放或投影重试覆盖；重放结果只更新对应尝试并将根摘要重算为最新结果。
- **重放不新增历史投递行**：手动重放（`DeliveryService.ReplayDelivery` 或 `EventService.ReplayEvent`/`ReplayDLQ`）发布新的 `replay-...` 事件，但历史台账只在该根投递下追加一条 `queued` 尝试并递增 `replay_count`；同一根投递存在 `queued/processing` 尝试时拒绝并发重放（`failed_precondition`）。重放完成/失败后原地把该尝试收敛为终态；失败不抹掉之前成功尝试的评论映射与快照。
- **投影与幂等**：控制面 `SyncDeliveryHistory` 周期性（DB 模式 2 秒）并从历史查询/重放接口触发，把 KV 事件、回复、processed marker、DLQ 与 worker 归属投影为根记录/尝试快照；终态快照幂等跳过，`attempt_delivery` 幂等去重，不会因 webhook 重投递或自动重试产生新的重放尝试。`attempt_no` 始终为检查顺序：首次处理为 1，重放从 2 起递增。
- **接口与权限**：新增 `DeliveryService.ListDeliveries`（viewer+）、`GetDelivery`（viewer+）、`ReplayDelivery`（operator+，发布复用 `replay_of`/`reply_comment_id` 与决策 38 的原地编辑安全校验）。`ReplyService`/KV 回复仍保留；KV 回复 TTL 过期后重放可从历史根记录的 `current_reply_comment_id` 解析原 bot 评论。历史查询支持按项目/状态/worker 过滤，返回 `available=false` 表示未启用 DB。

## 拒绝的替代方案

- **只记 `replay_count` 并覆盖最新结果**：原成功结果、worker/session/评论 fallback 链与失败尝试会丢失，重放失败后历史会误显示为唯一一次失败；且无法和 `usage_records` 的重放 delivery 逐次关联。拒绝。
- **每次重放在历史列表新增一条投递记录**：破坏“投递”身份定义，同一原始 webhook 出现多条根记录；只允许在根下追加 attempt 快照。
- **单行 JSON 数组保存 attempts**：无法索引/分页/并发更新，且数组无限增长。
- **把所有评论正文/模型输出也存入历史**：违反决策 2/3 的元数据边界与 Gitea 权威数据源原则；历史快照只保留处理事实，不保留内容全文。

## 补充（忽略事件边界）

投递历史只记录 `status=accepted`（真正进入事件流的投递）；relay 直接 `ignored / duplicate / rejected / invalid`（机器人评论、不支持事件、项目暂停、重复 webhook、验签失败等）不进入长期历史，只保留在短 TTL KV `events` 审计与日志中，默认不显示在投递历史页；它们没有可重放资源，长期保存只会制造噪声。migration `0008_cleanup_non_accepted_delivery_history` 清理早期投影产生的非 accepted 历史行。
