---
id: 60
title: "Issue 需求设计显式启动命令：普通 @机器人 不再自动进入设计"
area: architecture
status: active
tags: [worker, workflow, design, commands, triggers]
related: [36, 51, 58]
changed_by: []
code: [internal/designrules/designrules.go, internal/settings/settings.go, internal/worker/workflow.go, internal/control/connect.go, proto/forgeagent/v1/project.proto, web/src/pages/ProjectsPage.tsx]
tests: [internal/designrules/designrules_test.go, internal/worker/workflow_test.go]
---

# 60. Issue 需求设计显式启动命令：普通 @机器人 不再自动进入设计

**In short:** 项目 `workflow.design.start_commands` 配置一组精确“启动设计”命令；开放 Issue 未进入设计评审且未批准时，只有明确 `@机器人` 并整句精确命中启动命令（或显式触发标签/手动重放）才进入 `design_start`。普通 `@机器人` 评论不再自动进入设计，改为通用回复/澄清路径，不添加设计标签、不增加设计轮次、不写入设计占位。设计评审阶段仍使用已有 `workflow.design.confirm_commands` 确认设计并进入开发流程，不新增第三套实现启动命令。

## Decision

- **新增配置**：`workflow.design.start_commands`（proto `DesignWorkflowConfig.start_commands = 8`，settings `DesignWorkflowConfig.StartCommands`，项目编辑工作流设计页新增“设计启动命令”多选输入，默认值 `start-design`、`design-start`、`/design`、`进入设计`、`开始设计`、`启动设计`，可配置覆盖）。
- **匹配规则**：复用 `designrules.Normalize`（去除 @mention、零宽字符，归一化空白/全角空格/换行并忽略大小写）整句精确匹配；评论必须显式 `@机器人` 或命中配置的机器人寻址方式，普通 `@机器人` 文本、否定（如“不要进入设计”）或夹带额外内容均不视为启动命令，不做模糊/意图猜测。
- **首次进入设计行为**：
  - 命中 `start_commands`、触发标签事件或手动重放已有设计状态 → 与原流程一致执行 `design_start`，添加 `status/design-in-progress`、发设计占位评论、写设计轮次；
  - 普通 `@机器人`/通用 slash 唤醒但未命中启动命令 → 返回未接手的工作流决策，由通用触发器走普通回复/澄清（含处理中占位），不添加设计标签、不写设计轮次/设计评论 ID；
  - 无机器人寻址的新人工评论 → 推进评论游标并跳过，保持原有不打扰行为。
- **与设计确认/进入开发的分工**：`workflow.design.confirm_commands` 仍仅在设计评审阶段生效，精确匹配后确定性同步 `status/design-approved` 并移除评审/进行中标签；是否自动进入实现仍由 `workflow.implementation.enabled`、单一 assignee 与 `publish.enabled` 决定。当前不增加独立“开始开发”命令，避免引入“已批准但等待开发命令”的额外状态机；如后续需要单独控制实现启动，再独立扩展 `workflow.implementation` 命令配置。
- **机器人看板场景**：Dependency Dashboard 等机器人创建的 Issue 收到 `@机器人 没效果` 时只走普通回复/澄清，不再误触发设计；如人类显式发送启动命令或添加触发标签，仍视为明确人工意图。
- **评审阶段不变**：确认命令、`semantic_intent_enabled` 的 `design_agent`（`modify_design|reply_only`）、占位评论与纠正重试逻辑保持决策 58 定义。

## Consequences

- 普通 `@机器人` 反馈/提问不再制造错误设计轮次与 `status/design-*` 标签，也不消耗设计生成 token。
- 需要进入需求设计时必须使用明确启动命令（或显式触发标签/手动重放），行为可预测、0 分类器成本。
- 已有项目配置归一化时自动补全默认启动命令；如需自定义命令可在项目工作流配置中修改。
- 与确认命令保持同一匹配实现风格，但两者阶段、标签与副作用严格分离：启动只建草案，确认才批准并可能进入开发。
