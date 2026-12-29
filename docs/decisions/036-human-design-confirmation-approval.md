---
id: 36
title: "人类设计确认评论同步批准状态（修订决策 32）"
area: security
status: amended
tags: [workflow, design, approval, labels, human-confirmation, gitea]
related: [32]
changed_by: [46]
code: [internal/state/store.go, internal/worker/workflow.go, internal/worker/supervisor.go, internal/control/connect.go, internal/control/server.go, proto/forgeagent/v1/runtime.proto]
tests: [internal/worker/workflow_test.go]
---

# 36. 人类设计确认评论同步批准状态（修订决策 32）

**In short:** 在 `status/needs-design-review` 阶段，项目参与人（非机器人）明确评论确认当前设计时，视为人类已完成设计确认；worker 确定性同步 `status/design-approved`、移除 review/in-progress 标签、记录确认人/时间/评论/设计轮次并发送简短确认回复，不调用模型、不自动认领、不设置 assignee 或 `status/in-progress`。`status/design-approved` 不再只能靠人工点标签，但仍只能由人类意图触发，AI 不得自行推断批准。

## Decision

原决策 32 规定 `status/design-approved` 仅人类添加，以避免 AI 自批准；但人类在评论中明确确认设计后仍强制手动点标签会增加摩擦，且 `needs-design-review` 阶段当前会把任意人类评论都当作设计修订轮次，导致确认评论触发无意义模型调用和标签抖动。本决策修订如下：

- **确认意图检测**：在 review 阶段检查本轮新增人类评论；采用**严格整句短确认匹配**：去除隐藏 marker/mention/标点后，整条消息必须完全由已知短确认/礼貌 token 组成且至少包含一个强确认 token（如 `确认/确定/同意/批准/进入研发/开始实现/LGTM/approved/proceed`），消息长度 ≤80 runes。引用行（`>`）、代码块/行内代码、引号、问号/疑问、否定（`不确认/未确认/还没/暂不/not approved`）、评审意见/建议/问题、转折（`但/不过/however/but`）、讨论/修改请求（`修改/调整/补充/重新设计/改一下/request changes/revise`）一律拒绝；`没问题/无需修改` 等安全短语先归一化。拿不准时回退 `design_review`/人工标签，绝不自动批准。
- **确定性批准处理**：不调用 OpenCode 模型，不进入 guardrail 模型回合；worker 执行：
  - 添加 `status/design-approved`，移除 `status/needs-design-review` 与 `status/design-in-progress`；
  - `ResourceState` 记录 `approved_by`、`approved_at`、`approved_round`、`approved_comment_id`、`approved_design_comment_id`（确认绑定当前最新设计轮次与评论）；
  - 发布一条带稳定 delivery marker 的确定性确认回复（重试时按 delivery marker 去重），写明确认人、确认评论、当前设计轮次及下一步认领流程；
  - 标记 delivery processed 并持久化状态；不自动设置 assignee、不添加 `status/in-progress`、不认领实现。
- **人工标签继续有效**：人类手动添加 `status/design-approved` 仍会停止设计跟进并记录 `approved_by/approved_at`（若尚未记录）；手动移除批准标签或进入新设计轮次时清除批准元数据。
- **否定/修改/问答评论不变**：不满足确认条件的评论仍走 `design_review` 或工作流忽略路径；非参与人/机器人评论仍不能触发批准。
- **可观测性**：State API/REST 返回批准元数据字段；日志记录 `design approved key=... by=... comment=... round=...`。

## Consequences

- 人类在 Issue 评论明确确认设计后即可完成设计确认，不必额外手动改标签；标签由 worker 机械同步且保留确认评论审计链。
- AI 仍不能在没有人类明确确认的情况下自行添加批准标签；确认检测必须有明确肯定语义并排除否定/疑问/修改请求。
- 与决策 32 的其余 workflow 行为（标签驱动设计轮次、PR 修复/守卫合并/清理、禁止 LLM 决定合并）保持不变。

## Amendment（决策 46）

设计确认本身仍不自动认领、不自动改 assignee；但当项目启用 `workflow.implementation` 且 Issue 已有且仅有一个 assignee 时，ForgeAgent worker 会在 `status/design-approved` 之后按固定守卫自动完成 AI 认领（claim 标签 + AI 认领评论 + 分支/worktree）并进入实现/PR。人类不再手动添加 `status/in-progress` 或写认领评论；无 assignee 时仍停在 design-approved 等待负责人。
