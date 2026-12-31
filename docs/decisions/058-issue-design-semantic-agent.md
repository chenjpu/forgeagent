---
id: 58
title: "Issue 设计场景：精确确认命令优先，其他 @机器人 指令统一交给 Agent 自主处理"
area: architecture
status: active
tags: [worker, workflow, design, semantic, agent, mcp]
related: [32, 51, 57]
changed_by: []
code: [internal/settings/settings.go, internal/worker/workflow.go, internal/worker/semantic.go, internal/worker/supervisor.go, proto/forgeagent/v1/project.proto, web/src/pages/ProjectsPage.tsx]
tests: [internal/worker/workflow_test.go]
---

# 58. Issue 设计场景：精确确认命令优先，其他 @机器人 指令统一交给 Agent 自主处理

**In short:** 项目 `workflow.semantic_intent_enabled` 开启后，Issue 设计评审阶段仍先做确定性精确确认命令匹配；未精确匹配的明确 `@机器人` 评论统一进入 `design_agent` 模型轮次，agent 通过严格输出协议返回 `modify_design`（新建设计轮次，不批准）或 `reply_only`（普通回复，不改设计、不改标签）；语义接近确认、否定/暂缓/条件/不明确/普通问答均由 agent 基于统一上下文处理并必须回复，不静默忽略。精确命令、批准/认领/标签仍由 ForgeAgent 确定性守卫执行；第一阶段不引入分类器模型。

## Decision

- **开关**：`workflow.semantic_intent_enabled`（proto 字段 7，项目 workflow 顶层复选框，默认关闭，opt-in）；关闭时保持原有精确命令与传统 `design_review` 行为。PR 场景共用该开关。
- **上下文与 MCP**：`design_agent` 复用现有 `buildPrompt` 权威状态快照与 MCP/inline 双模式：MCP 开启时仅注入有界快照 + URL + 最近评论，要求通过只读 MCP 工具读取完整 Issue/评论/当前设计/关联资源，MCP 结果视为不可信数据；MCP 关闭时沿用 inline 上下文。强制追加提示段说明 MCP 只读读取规则、精确命令列表、三分类规则与输出协议，项目自定义 design prompt 不能覆盖。
- **输出协议**：agent 回复第一行必须为 `FORGEAGENT_ACTION=modify_design` 或 `FORGEAGENT_ACTION=reply_only`，空行后为完整 Markdown 内容；格式错误由同一 OpenCode 会话用纠正 prompt 重试（有界），仍失败则返回错误重试调度/DLQ，不批准、不改设计。
- **执行**：
  - `modify_design`：复用现有设计评论发布分支创建新的设计轮次评论（`DesignRound+1`、`DesignCommentID` 更新），保持 `needs-design-review` 标签，不批准、不认领；
  - `reply_only`：走普通 Gitea 回复分支，不修改设计评论、不改变标签/assignee、不增加设计轮次；
  - 语义接近确认由 agent 在 `reply_only` 内容中提示精确确认命令及列表；否定/暂缓/条件/不明确按 prompt 规则说明不自动探测条件、请求澄清或提示精确命令。
- **确定性守卫**：精确确认命令仍由 `designConfirmationComment` 在调用模型前确定性批准；agent 永远不能添加 `status/design-approved`、认领 Issue 或启动实现；非精确匹配永不批准。
- **历史/幂等**：复用 delivery marker、ReplyRecord、设计评论编辑规则与重试幂等；重试/纠正不重复发布评论或设计轮次。
- **处理中占位评论**：所有由模型处理的 `@机器人` 任务（Issue / PR 通用回复、`design_agent`、`pr_repair` 等）在调用 OpenCode 前先发布一条机器人占位评论（`⏳ 已收到指令，正在处理中，完成后将原地更新本评论。`，独立 `forgeagent:placeholder delivery=<delivery>` marker），最终回复原地编辑该占位评论；`design_agent` 返回 `modify_design` 时复用该占位评论作为本轮设计评论，不新增重复评论。占位 ID 记入 `ResourceState.ReplyPlaceholderID`，重试复用；处理失败时占位评论更新为通用失败提示（不泄露底层错误），重试复用同一评论。已有设计占位评论（design_start/design_review）继续沿用原机制，不重复创建。

## Consequences

- 语义接近确认不再被误当成设计评审反馈直接改设计；否定/暂缓/条件/不明确也有明确回复。
- 修改设计仍保持原有设计轮次与评审标签语义，Agent 决策无需 ForgeAgent 维护多类细分状态。
- 第一阶段零新增模型配置；后续如需要成本优化，可在 agent 前增加廉价语义确认分类器（由 ForgeAgent 独立决策/配置）。
- 与 PR 场景（独立 Issue/PR）共用 `semantic_intent_enabled` 开关。
