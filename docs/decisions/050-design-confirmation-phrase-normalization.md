---
id: 50
title: "设计确认识别兼容 design-approved 与 已确定/已确认 等明确批准措辞（已被 051 取代）"
area: architecture
status: superseded
tags: [workflow, design, confirmation, labels]
related: [36, 46]
changed_by: []
code: [internal/worker/workflow.go]
tests: [internal/worker/workflow_test.go]
---

# 50. 设计确认识别兼容 design-approved 与 已确定/已确认 等明确批准措辞

> 已被决策 51 取代：设计确认改为项目自定义 confirm_commands 精确匹配（忽略大小写），不再维护复杂 token/拒绝词解析。

**In short:** 确定性设计确认识别在拒绝歧义/修改意见的前提下，先归一化 `design-approved`/`design approved` 以及中文 `已确定/已确认/已同意/已批准`，避免像 `design-approved @opencode`、`已确定，进入开发` 这类明确批准落入 LLM design_review，从而不更新设计标签。

## Decision

- `isDesignConfirmation` 在移除 mention、拒绝引用/问题/修改意见之前，将常见明确批准措辞归一到既有强确认 token（`approved/确定/确认/同意/批准`）。
- 仍保留长度、引用、否定词、修改/评审意见等严格拒绝规则，不扩大歧义批准范围。
- 确定性命中后走 `design_approve`：加 `status/design-approved` 并移除 review/in-progress 标签，后续按项目 `workflow.implementation` 配置决定是否自动认领实现。
- **显式指定机器人**：review 阶段的评论必须 @机器人（项目 `mention_names` 或 `bot_username`）或命中配置的 slash command，才会进入设计确认/修订；未 @ 机器人的裸“确认/已确定”评论被忽略（不审批、不改标签、不调用模型）。人类直接添加 `status/design-approved` 标签仍然生效；assignee 不作为调用机器人的依据。

## 结果与影响

- 修复 `#4191 design-approved @opencode`、`#4199 已确定，进入开发` 被 LLM 当普通评审回复、标签长期停留 `status/needs-design-review` 的问题。
- 已部署到 150；远端 worker 需要更新/重启到包含该修复的构建后重放确认评论才能生效。
