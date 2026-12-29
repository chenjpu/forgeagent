---
id: 34
title: "会话上下文 v1：权威状态快照与确定性会话轮换"
area: architecture
status: active
tags: [worker, context, session, rotation, prompt, workflow]
related: [18, 32, 33]
changed_by: []
code: [internal/state/store.go, internal/state/kv.go, internal/state/iface.go, internal/worker/config.go, internal/worker/prompt.go, internal/worker/supervisor.go, config/worker.example.json, config/worker.registration.example.json]
tests: [internal/worker/context_v1_test.go, internal/state/kv_test.go]
---

# 34. 会话上下文 v1：权威状态快照与确定性会话轮换

**In short:** 复用 OpenCode session 时，每轮 prompt 都注入由 Gitea 与 ResourceState 生成的小型权威状态快照（状态/labels/assignees/workflow 阶段/最近回复/workspace 发布信息/session 上下文元数据），不依赖模型记忆；按当前会话轮次、会话存活时间、workflow 关键阶段切换以及既有的 owner/policy 变化确定性轮换会话并记录原因。v1 不调用额外模型生成摘要，不引入向量库或独立记忆服务。

## Decision

长期复用同一资源 session 会让上下文无限增长并在模型窗口、压缩或跨机接管时产生遗忘；完全依赖 OpenCode/模型自身压缩不可控。v1 采用最小复杂度的确定性问题修复：

- **权威状态快照**：`buildPrompt` 每轮（fresh 与复用会话）都写入 `Authoritative state snapshot` 区块，数据来自当轮刚从 Gitea 拉取的 issue/PR 状态、labels、assignees，加上 `ResourceState` 中的 workflow `design_phase/design_round/design_comment_id`、最近 bot 回复摘要、branch/PR URL、context 元数据；snapshot 明确声明当前 Gitea 状态优先于历史对话记忆，各字段均做长度截断。
- **上下文元数据**：`ResourceState` 增加向后兼容字段 `context_started_at`、`context_turns`、`context_stage`、`context_rotated_at`、`last_rotation_reason`（JSON omitempty，旧记录缺省为空/0）。成功一轮后 `context_turns++` 并更新 `context_stage`；创建新 session 时记录 `context_started_at`、清零 turn；`ResetSession` 清空上下文元数据并记录 `manual_reset`。
- **确定性轮换触发**：
  - `context_turns >= context_max_turns`（worker 配置，默认 20）→ `context_max_turns`
  - `now - context_started_at >= context_max_age`（worker 配置，默认 72h，需已记录 started_at）→ `context_max_age`
  - workflow 粗粒度阶段变化（如 `design:review → design:approved`、PR `pr:review → pr:cleanup`）→ `workflow_stage_changed`；同一设计评审多轮不切换阶段，保留修订连续性
  - 既有的 `session_owner_changed` / `session_policy_changed` / `session_not_found` 继续触发重建并写入 `last_rotation_reason`
  - 重建时立即清空 session_id/policy/上下文计数，走 fresh prompt 注入 Gitea 当前描述、历史评论、diff 和权威快照；日志输出 `context rotation ... reason=...`。
- **配置**：worker 配置增加 `context_max_turns` 与 `context_max_age`（示例配置给出默认值）；不提供额外 LLM 调用、不引入外部存储；轮换失败/缺失不能阻塞投递。
- **范围边界**：本决策不实现结构化 checkpoint 持久化、控制台上下文状态展示或 LLM 摘要（后续 v2/v3）；Gitea 仍是权威事实源，session 仍是可丢弃的推理缓存。

## Consequences

- 长会话不会无限增长；复用会话时模型每轮都能看到最新 labels/workflow/回复摘要，降低对内部记忆的依赖。
- 轮换会增加一次 fresh prompt 的输入（完整描述/历史评论/diff），但频率受保守阈值控制；阈值过小可通过配置调大默认值或关闭（0 继承默认，小于 0 校验失败）。
- 旧数据、旧 worker 与现有 session 归属逻辑兼容；上下文轮换与项目租约/主备路由解耦，接管后的 session 重建同样受益于新的 fresh snapshot。
