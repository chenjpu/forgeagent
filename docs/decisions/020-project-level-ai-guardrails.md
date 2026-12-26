---
id: 20
title: "项目级 AI 风控与暂停开关"
area: security
status: amended
tags: [project, guardrails, paused, kv, token, circuit-breaker]
related: [3, 19]
changed_by: [28]
code: [internal/state/guardrails.go, internal/state/kv.go, internal/worker/supervisor.go, internal/relay/server.go, internal/settings/settings.go, web/src/pages/ProjectsPage.tsx]
tests: [internal/state/guardrails_test.go, internal/worker/supervisor_test.go, internal/relay/server_test.go]
---

# 20. 项目级 AI 风控与暂停开关

**In short:** 项目新增 `paused` kill switch 与 `guardrails` 共享策略；worker 触发前通过 JetStream KV `<prefix>_guardrails` 桶做项目级共享准入（频率/每日预算/资源 debounce/并发槽/熔断），多个 worker/Agent 共享项目总计数；relay 对暂停项目直接忽略事件。

## Decision

- **配置**：`Project.paused` 与 `Project.guardrails`（proto field 23/24，复用 `Guardrails` message；平台文档 JSON、项目配置页面「风控」分块维护，保存时归一化校验）。
- **暂停**：`paused=true` 时 relay 验签后直接返回 200 ignored（审计 `project paused`），worker 在项目校验后直接安全结算 delivery（processed/清 pending），不调用 OpenCode。
- **共享项目风控**：使用 `<prefix>_guardrails` KV 桶（48h TTL，写入刷新）保存每项目一条 `ProjectGuardRecord`（分钟/日窗口计数、失败/冷却、并发槽、资源 debounce、delivery 重试豁免）；通过 CAS 原子更新，支持多 worker 共享同一项目总预算和并发槽（slot TTL = 2×wait_timeout+5m，正常退出释放，异常自动过期）。
- **层级**：worker 本地硬上限、Agent guardrails 仍由 worker 进程内 `guardrails` 执行；项目级策略由共享 KV 独立执行，两者都生效（取更严格的实际效果）。`state_store: "file"` 本地 fallback 无共享项目计数，仅执行 worker/Agent 本地限制。
- **熔断**：项目级连续失败达到阈值后共享冷却；成功处理清零；每次实际策略变化（Agent/平台配置更新）重置本地/相关冷却状态以便恢复。
- **拒绝的方案**：仅 worker 内存计数（多 worker 会放大项目预算）；暂停只靠禁用 Agent（项目级无法一键停）；把项目计数放单个平台配置 JSON（每次触发都 CAS 平台文档影响配置更新）。
