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

## 提示词设计合理性与 token 备注

- **意图**：精确纯合并命令由确定性合并守卫处理，0 模型 token；只有开启 `semantic_intent_enabled` 且评论明确 `@机器人` 但未精确匹配合并命令时，才在 `pr_repair` 追加 `PR review intent handling (mandatory)` 判断块。该块只保留场景必需信息：精确合并命令列表、MCP/inline 统一上下文读取规则、三分类优先级与回复要求、Agent 硬约束。通用规则（语言、不可信输入、禁止工具调用文本等）由 `buildPrompt` 统一提供，不在判断块重复。
- **优化前/后**：原始判断块约 3.9k 字符（约 1.0k token）；压缩掉与基础提示重复的约束、合并 MCP/inline 两段上下文说明、每个分支保留一个示例后约 3.0k 字符（约 0.8k token），节省约 20%。未删减精确合并命令、三分类优先级、冲突/CI 修复说明与合并守卫约束，避免行为边界变得不明确。
- **上下文预算（而非判断块本身）才是 token 大头**：内联模式首次/新会话上限约为描述 10k + 评论线程 40k + 新评论 20k + diff 30k 字符（最坏约 100k 字符 / 25k token）；MCP 模式只注入有界权威快照 + 最多触发/最近 3 条人工评论（合计 20k 字符上限 / 约 5k token），完整 PR 描述/评论/diff 由只读 MCP 工具按需读取；后续复用会话为增量上下文。暂不继续下调全局线程/diff 上限，避免 PR 修复缺少必要上下文；若后续成本需要，可单独评估缩小 MCP 最近评论预算或增加廉价前置分类器。
- **不做过度优化**：PR 语义合并提示仍明确“不改代码、不合并”，修改类请求仍走正常工作区修改与质量门禁；否定/条件不静默忽略；不为了省 token 去掉合并守卫的确定性约束。

## Consequences

- “可以合了/合吧”等语义近似不再直接被当成代码修复请求，也不会误合并；用户得到精确命令提示。
- 否定/条件/附加修改的评论不会通过子串匹配误计为合并确认。
- 冲突解决/CI 修复等真实 PR 修改继续正常走 pr_repair，不增加分类器模型或模型配置。
- 与 Issue 设计场景共用同一开关，后续如需成本优化再评估前置廉价分类器。
