---
id: 19
title: "Worker AI 风控：限流、并发、预算与熔断"
area: security
status: active
tags: [worker, guardrails, rate-limit, circuit-breaker, budget, token]
related: [2, 12, 18]
changed_by: []
code: [internal/worker/config.go, internal/worker/guardrails.go, internal/worker/supervisor.go]
tests: [internal/worker/guardrails_test.go, internal/worker/config_test.go, internal/worker/supervisor_test.go]
---

# 19. Worker AI 风控：限流、并发、预算与熔断

**In short:** 防止评论/事件风暴、OpenCode 失控循环和连续失败耗尽 token：worker 默认启用 guardrails，在触发 OpenCode 前做每分钟/每日触发上限、同资源 debounce、最大并发 turn 限制和连续失败熔断冷却；超限 delivery 记录日志后安全结算，不再调用模型。

## Decision

背景：已有防自循环、同资源串行/合并、幂等、DLQ、`max_deliver` 和 `wait_timeout`，但事件量、并发和连续失败仍可能放大 token 消耗。

- **配置**：`worker.json` 的 `guardrails` 字段默认值：
  - `max_concurrent_turns=2`（限制同时执行的 OpenCode turn）
  - `min_trigger_interval=30s`（同资源最小触发间隔）
  - `max_triggers_per_minute=30`
  - `max_triggers_per_day=500`
  - `max_consecutive_failures=5`
  - `cooldown=10m`
  - `disable=true` 可显式关闭（测试/特殊场景）；测试 fixture 显式关闭避免时序耦合。
- **虚拟员工在线配置**：`AgentSettings.Guardrails`（proto `Guardrails`、ConnectRPC、平台文档 `workers[worker_id]`）由虚拟员工创建/编辑页面维护并热加载；Agent 配置为空时继承 worker 本地配置。worker 本地配置作为硬上限（并发/频率/预算取更小，debounce/冷却取更大），Agent 只能收紧不能放宽；每次实际配置变化时刷新并发 gate 并重置失败/冷却计数。
- **准入**：在 trigger 判定通过后、准备工作区/调用 OpenCode 前调用 `guardrails.admit(project, key, delivery, now)`；命中 `resource_interval` / `minute_limit` / `day_limit` / `circuit_open` 时记录 `worker: guardrails blocked ... reason=...`，通过 `finish` 标记 processed 并清 pending，避免 Gitea/JetStream 重试风暴。
- **重试豁免**：同一 `project+delivery` 的重试在冷却未开启时允许继续重试，不重复消耗每分钟/每日计数和资源间隔；但熔断打开后重试也会被拦截并结算。
- **并发**：信号量大小 `max_concurrent_turns`；`acquire` 受 worker context 控制，退出时释放。
- **熔断**：`handle` 返回错误且非 context 取消时累计项目连续失败，达到阈值后打开项目冷却（默认 10m）并清零计数；成功处理后重置失败计数与冷却。
- 当前为 worker 进程内状态（重启后清零）；平台 KV 持久化预算/跨 worker 全局配额留作后续演进。
- 拒绝的方案：超限返回 webhook 5xx（会导致 Gitea 重试并放大请求）；只靠 `max_deliver`（新 delivery 仍可持续消耗）；无冷却直接永远失败（会持续消耗重试次数和模型调用）。
