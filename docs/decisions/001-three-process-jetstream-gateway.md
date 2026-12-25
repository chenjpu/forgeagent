---
id: 1
title: "三进程网关：relay / control / worker + NATS JetStream"
area: architecture
status: active
tags: [relay, control, worker, NATS, JetStream, WorkQueue, DLQ]
related: []
changed_by: []
code: [cmd/forgeagent-relay/main.go, cmd/forgeagent-control/main.go, cmd/forgeagent-worker/main.go, internal/eventstream/eventstream.go, internal/state/kv.go]
tests: [internal/eventstream/eventstream_test.go, internal/state/kv_test.go, internal/worker/jetstream_test.go]
---

# 1. 三进程网关：relay / control / worker + NATS JetStream

**In short:** ForgeAgent 拆为 relay、control、worker 三个进程，共用同一 NATS JetStream 的 stream 与 KV 前缀；relay 负责接入与发布，control 负责配置/观测/重放，worker 负责消费与执行。

## Decision

事件传输使用 JetStream WorkQueue stream `FORGEAGENT_<prefix>_EVENTS` + 每项目/domain durable pull consumer，显式 Ack/Nak/Term、`event_ttl`、`max_deliver` 与 DLQ。控制面通过 JetStream 事件流重放；relay 暴露 webhook 入口与 worker 心跳；worker 按资源 key 串行合并 pending，幂等回写 Gitea。

拒绝的方案：Core NATS at-most-once（无重试/TTL/DLQ/重放）；外部 Redis/PostgreSQL 作为必需依赖（与轻量自托管定位冲突）；单进程单体（无法独立扩 worker/relay，也不利于职责隔离）。
