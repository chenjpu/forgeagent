---
id: 51
title: "设计确认改为项目自定义 confirm_commands 精确匹配（忽略大小写）"
area: architecture
status: active
tags: [workflow, design, confirmation, commands]
related: [36, 46, 50]
changed_by: []
code: [internal/settings/settings.go, internal/designrules/designrules.go, internal/worker/workflow.go, proto/forgeagent/v1/project.proto, web/src/pages/ProjectsPage.tsx]
tests: [internal/worker/workflow_test.go]
---

# 51. 设计确认改为项目自定义 confirm_commands 精确匹配（忽略大小写）

**In short:** 移除复杂 token/归一化/拒绝词确认解析；`workflow.design.confirm_commands` 保存项目自定义确认命令（默认填入常用短语，可在控制台增删）。review 阶段评论仍需明确 @机器人 或命中配置的 slash command；去掉 @mention 后的正文与任一确认命令做忽略大小写精确匹配，命中才确定性 `design_approve`；人类直接添加 `status/design-approved` 标签仍生效。

## Decision

- `DesignWorkflowConfig.confirm_commands` 为项目配置；为空时填充内置默认常用短语（如 `design-approved`、`approved`、`lgtm`、`确定，进入开发`、`确认，进入研发` 等）。
- worker 移除 `isDesignConfirmation` 的 token 贪心/拒绝子串/归一化复杂规则；仅做去 @mention、trim、忽略大小写整句精确匹配。
- 评论必须显式 addressed to bot（@mention 或配置 slash command）；裸确认评论忽略，不审批、不改标签、不调模型。assignee 不作为触发依据。
- 控制台 Issue 设计 Tab 提供可编辑 tags 输入（默认填充常用命令），移除只读复杂规则面板。
