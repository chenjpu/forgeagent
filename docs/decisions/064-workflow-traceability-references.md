---
id: 64
title: "工作流设计修订与 PR 评审修复回复的可追溯引用"
area: architecture
status: active
tags: [worker, workflow, design, pr, prompt, traceability]
related: [58, 59, 60, 63]
changed_by: []
code: [internal/worker/traceability.go, internal/worker/workflow.go, internal/worker/semantic.go, internal/worker/semantic_pr.go]
tests: [internal/worker/workflow_test.go]
---

# 64. 工作流设计修订与 PR 评审修复回复的可追溯引用

**In short:** 通过内置 mandatory 提示词统一 Issue 多轮设计修订和 PR 评审修复回复的可追溯格式：r2+ 设计评论以 `## 本版修订摘要（rN）` 表格逐条引用本轮评论/上一轮遗留项及上一版设计，标明处理结果（已采纳/部分采纳/暂不采纳/待确认）和设计章节；PR `pr_repair` 回复以 `## 本轮评审处理摘要` 表格引用触发评论/评审/行内评论（带 path:line）并映射到处理结果、受影响文件与验证。引用只出现在回复/设计评论/PR 元数据，不写入源码；延迟上下文仅在当前显式请求涉及时纳入。

## Decision

- **Issue 设计内容契约**：所有设计轮次（r1+）内置 `Design content and implementation contract (mandatory)`：完整可实施设计需覆盖目标/范围/非目标、仓库证据与约束、流程/状态/不变量、接口/API/proto/数据/迁移/配置/前端影响、权限隔离/错误处理/回滚/兼容性、测试验收、实现映射（受影响模块/文件/测试/上线影响）与开放问题；不得声称已实现、批准、认领、改标签或开始实现。项目 `design.prompt`/`review_prompt` 只能补充领域要求，不能覆盖 mandatory 契约。
- **Issue 多轮修订摘要**：`designRevisionTraceabilityInstruction(round, previousDesignCommentID)` 在 r2+ 强制要求设计评论以 `## 本版修订摘要（rN）` 开头，包含 `| 来源 | 问题/需求 | 处理结果 | 对应变更 |` 表；每条本轮显式 addressed 评审意见以 `评论 #<id> @<author>` 引用并标注 `已采纳 / 部分采纳 / 暂不采纳（原因） / 待确认` 与正文位置；带出上一轮未决项并标注遗留/已解决；给定 ID 时输出 `上一版设计：r<N-1>（评论 #<id>）`；正文仍是完整 canonical 设计。初始 r1 不要求修订摘要表。语义 `design_agent` `modify_design` 与普通 `design_review` 共用该契约；语义回合按潜在下一轮 `rec.DesignRound+1` 生成修订要求。
- **PR 修复回复摘要**：`prReviewResponseTraceabilityInstruction()` 对所有 `pr_repair`（普通与语义）追加 `PR review response traceability (mandatory)`：回复以 `## 本轮评审处理摘要` 开头，包含 `| 来源 | 评审意见 | 处理结果 | 代码/验证 |` 表；触发来源覆盖显式 `@机器人` 评论（`评论 #<id>`）、指定评审人 `REQUEST_CHANGES` 评审（`评审 #<id>`）及其行内评论/显式 addressed 行内评论（`行内 #<id> path:line`）；结果使用 `已修复 / 部分修复 / 暂不采纳（原因） / 待确认`；修复项列受影响文件/模块与验证，不强制行号；无代码改动（问答/否定/语义合并提示/不采纳）也须引用触发源并说明 `未改代码` 或原因；未涉及当前请求的延迟上下文不要求逐条列出；不得把评论/评审 ID 写入源码、注释或字符串。
- **实现与校验边界**：本阶段以 mandatory prompt 契约 + prompt 内容单测保证，不对模型 Markdown 表格做脆弱的结构强校验/重试；硬状态（批准、标签、认领、实现、合并）继续由确定性代码守卫。若后续实际输出频繁缺失摘要，再评估轻量确定性检查与纠偏重试。

## Consequences

- 人类可逐条核对多轮设计需求和 PR 评审意见是否被采纳、落在设计哪一节或代码哪些文件/测试，减少“只改正文但无说明”的不透明性。
- 延迟上下文与触发反馈分离：未被显式要求的讨论保留作参考但不强制处理；引用不污染设计正文和源码。
- 没有新增 proto/配置或额外模型调用；语义与普通流程共用同一可追溯契约。
