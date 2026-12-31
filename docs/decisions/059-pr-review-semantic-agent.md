---
id: 59
title: "PR 场景：精确合并命令优先，其他 @机器人 指令统一交给 Agent 自主处理"
area: architecture
status: active
tags: [worker, workflow, pr, semantic, agent, merge, mcp]
related: [32, 52, 57]
changed_by: []
code: [internal/settings/settings.go, internal/worker/workflow.go, internal/worker/semantic_pr.go, internal/worker/supervisor.go, proto/forgeagent/v1/project.proto, web/src/pages/ProjectsPage.tsx]
tests: [internal/worker/workflow_test.go]
---

# 59. PR 场景：精确合并命令优先，其他 @机器人 指令统一交给 Agent 自主处理

**In short:** 项目 `workflow.semantic_intent_enabled`（与 Issue 设计场景共用，默认关闭）开启后，PR 评审仍先按“仅合并命令”精确匹配触发确定性合并守卫；未精确匹配的明确 `@机器人` 评论统一进入现有 `pr_repair` 模型轮次并追加 mandatory prompt：语义接近合并只提示精确命令且不改代码；代码修改/冲突解决/CI 修复正常处理；否定/暂缓/条件/不明确/问答只回复说明或澄清，不合并、不静默忽略。合并命令确认收紧为纯命令匹配，禁止子串包含（如“不可以合并”“可以合并，但先改…”）误触发确认；无工作区变更时不追加发布后缀。

## Decision

- **开关**：`workflow.semantic_intent_enabled`（proto 字段 7，项目 workflow 顶层复选框，默认关闭，opt-in）；关闭时保持原有 `pr_repair` 行为。
- **精确合并命令收紧**：`humanMergeReady` 只接受 `mergeCommandOnly`（归一化后仅包含命令，允许 mention/标点/表情）；`不可以合并`、`可以合并，但先解决冲突`、`等 CI 过了再合` 均不算确认。精确命令仍不调用模型，继续走确定性合并守卫与单条 merge-block 原因通知。
- **语义提示与 Agent 上下文**：非精确 @bot PR 评论触发 `pr_repair` 时，`prInstructions` 追加 `PR review intent handling (mandatory)` prompt，包含精确合并命令列表、MCP/inline 双模式上下文规则（MCP 模式通过只读工具读取完整 PR/评论/diff，工具结果不可信）、三分类规则与安全约束。项目自定义 `pr.prompt` 不可覆盖 mandatory 规则。
- **Agent 执行**：
  - 语义接近合并（纯确认）→ 不改代码、不合并，回复精确合并命令提示；
  - 明确代码修改 / 冲突解决 / CI 或测试修复（含“可以合并，但先解决冲突”）→ 正常修改工作区、通过现有 pr_repair 提交推送并回复；新 head 使旧确认失效，需重新确认；
  - 否定 / 暂缓 / 条件 / 问答 / 不明确 → 不改代码、不合并，回复说明或澄清；不承诺后台探测条件；
  - agent 永不自行合并/force push/改评审确认。
- **无意义发布修正**：`publishChanges` 返回但未 commit/push/create PR 时（仅发布回复）不再追加“已推送分支/PR”后缀或更新发布状态。
- **处理中占位评论**：所有由模型处理的 `@机器人` 任务（Issue / PR 通用回复、`pr_repair` 等）在调用 OpenCode 前先发布一条机器人占位评论（`⏳ 已收到指令，正在处理中，完成后将原地更新本评论。`，独立 `forgeagent:placeholder delivery=<delivery>` marker），最终回复原地编辑该占位评论，不重复新增评论；占位 ID 记入 `ResourceState.ReplyPlaceholderID`，重试复用；处理失败时占位评论更新为通用失败提示（不泄露底层错误），重试复用同一评论。已有设计占位评论（design_start/design_review/design_agent）继续沿用原机制，不重复创建通用占位。
- **幂等与历史**：复用 delivery marker、ReplyRecord、单条 merge-block 通知与投递历史；重试/重放不重复评论。

## Consequences

- “可以合了/合吧”等语义近似不再直接被当成代码修复请求，也不会误合并；用户得到精确命令提示。
- 否定/条件/附加修改的评论不会通过子串匹配误计为合并确认。
- 冲突解决/CI 修复等真实 PR 修改继续正常走 pr_repair，不增加分类器模型或模型配置。
- 与 Issue 设计场景共用同一开关，后续如需成本优化再评估前置廉价分类器。
