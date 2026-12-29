---
id: 35
title: "会话上下文 v2：结构化 checkpoint 持久化与上下文可观测 API"
area: architecture
status: active
tags: [worker, context, checkpoint, session, rotation, api]
related: [18, 33, 34]
changed_by: []
code: [internal/state/store.go, internal/worker/checkpoint.go, internal/worker/prompt.go, internal/worker/supervisor.go, internal/control/connect.go, internal/control/server.go, proto/forgeagent/v1/runtime.proto]
tests: [internal/worker/checkpoint_test.go, internal/worker/context_v1_test.go, internal/control/project_leases_test.go]
---

# 35. 会话上下文 v2：结构化 checkpoint 持久化与上下文可观测 API

**In short:** 在 `ResourceState` 中持久化有界、结构化的 `ResourceCheckpoint`，由确定性 turn/workflow 事实更新（目标、workflow 阶段、最近回复、branch/PR，预留确认项/未决问题/关键文件/验证/下一步列表），并在 fresh/复用 prompt 中作为工作记忆注入；敏感字段脱敏、长度受限、不调用额外模型。控制面 State API/REST 暴露上下文生命周期字段与 checkpoint；控制台上下文详情/手动重建 UI 作为后续增强。

## Decision

上下文 v1 已保证每轮权威状态快照与确定性轮换，但轮换/接管后只能依赖 Gitea 评论与描述重建；内部探索结论、最近回复摘要和阶段状态需要一份有界的外部工作记忆，同时不能把 checkpoint 变成第二事实源或引入额外 LLM 摘要成本。

- **数据结构**：`State.ResourceState` 增加 `Checkpoint *ResourceCheckpoint`（JSON omitempty，旧记录缺省 nil，向后兼容）；`ResourceCheckpoint` 含 `version/goal/stage/confirmed/open_questions/key_files/verification/next_steps/branch/pull_request_url/last_reply_id/last_reply_excerpt/updated_at/updated_by_delivery/source`。未使用的结构化列表保持为空，预留后续人工/策略更新，禁止伪造未验证结论。
- **确定性更新**：
  - 每次成功模型轮次后由 worker 更新：`goal` 取当前 issue/PR 标题，`stage` 取当前 workflow stage，记录本轮回复 comment ID 与截断摘要（隐藏 marker 被去除），同步 branch/PR 发布状态、`source=turn`、`updated_by_delivery` 与时间戳；
  - workflow handled-without-model-turn（如审批/阶段变化）只更新 goal/stage/branch/PR 与 `source=workflow`，保留上一次回复；
  - 不新增 LLM 调用、不引入向量库；checkpoint 更新与 ResourceState 最终持久化同事务/同次 PutResource，计算为纯函数不可失败，写入失败不会产生重复回复（已有 delivery marker 防重）。
- **边界与脱敏**：Goal ≤ 240 runes、回复摘要 ≤ 800 runes、branch/PR 截断；列表项数与单项长度有上限；去除隐藏 delivery marker，并保守脱敏 `token/secret/password/authorization/api_key` 形式的凭证值；不写入配置密钥或 token 字段。
- **Prompt 注入**：`writeAuthoritativeSnapshot` 在权威状态快照后追加有界的 `Persisted working checkpoint` 区块（goal/stage/最近保存回复/发布状态/列表/更新时间/source），fresh 与复用会话都注入，并声明当前 Gitea 状态冲突时优先；会话轮换/接管清空 session 上下文时不删除 checkpoint，以便 fresh 重建保留工作记忆。
- **可观测 API 与控制台**：proto `Resource` 增加 `context_started_at/context_turns/context_stage/context_rotated_at/last_rotation_reason/checkpoint`；`StateService.GetState` 与 legacy `GET /api/state` 返回这些字段；SessionsPage 展示上下文轮次、阶段、最近轮换原因与 checkpoint 摘要/tooltip；既有 `StateService.ResetSession`（operator+，已审计）清空 session/context 元数据并记录 `manual_reset`，保留 checkpoint。checkpoint 手工编辑/LLM 生成 UI 作为后续可选增强。

## Consequences

- 会话轮换、worker 重启或跨机接管后的 fresh prompt 能带上最近工作 checkpoint，减少丢失未决问题、阶段状态和重复探索；Gitea 仍是权威事实源。
- 结构化列表字段当前主要由确定性事实填充，不会凭空生成“已确认结论”；后续需要模型摘要/人工维护时应另做评估与校验，不改变本决策的确定性默认路径。
- 旧 ResourceState/KV 与旧 worker 兼容；API 字段均为 additive wire 兼容；控制面/前端无需同步改动即可构建。
