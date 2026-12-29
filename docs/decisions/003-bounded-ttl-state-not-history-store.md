---
id: 3
title: "中间层只存有界协调状态与短 TTL 观测，不做事件历史库"
area: storage
status: amended
tags: [KV, TTL, DLQ, inflight, pending, resources, audit, capacity]
related: [2, 40]
changed_by: [40]
code: [internal/state/kv.go, internal/state/journal.go, internal/state/store.go, internal/eventstream/eventstream.go]
tests: [internal/state/journal_test.go, internal/state/kv_test.go]
---

# 3. 中间层只存有界协调状态与短 TTL 观测，不做事件历史库

**In short:** JetStream KV 只保留在途/幂等/会话指针/失败记录等有界协调状态；`events`/`replies` 是短 TTL 可选观测缓存，不复制 Gitea 历史。

## Decision

- 必须有界短期：事件流未 Ack 消息（TTL/Ack 删除）、`pending`（完成后清理）、`inflight`、`deliveries`（防重复，短 TTL）、`workers` 心跳（短 TTL）、`dlq`（失败记录 TTL）。
- 长期协调：`resources` 每 Issue/PR 一条最小会话映射/游标，需显式清理/归档；`config` 单 key。
- 观测缓存：`events`/`replies` 默认短 TTL（当前 24h，后续配置化/可关闭），不作为权威审计或重放唯一依据。
- 数据量过大时应迁出长期审计/分析到外部日志/数据库，而不是把 JetStream KV 当数据仓库。

拒绝的方案：无限保留全部 webhook/回复历史；用外部数据库作为默认强依赖（保留可选扩展位）。

## Amendment（决策 40）

启用关系型数据库时，已完成的投递长期元数据台账（`delivery_records` + `delivery_attempts`）写入 DB（决策 40），不写入 JetStream KV；KV 仍只保留有界协调状态与短 TTL 观测缓存。NATS-only 部署保持原有行为，历史不可用。
