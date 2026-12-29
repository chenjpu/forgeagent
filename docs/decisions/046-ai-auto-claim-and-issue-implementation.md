---
id: 46
title: "设计批准后由 AI 自动认领并实现：项目配置 workflow.implementation + 固定守卫"
area: architecture
status: active
tags: [workflow, implementation, claim, assignee, replay]
related: [36, 38, 42]
changed_by: []
code: [internal/settings/settings.go, internal/control/backend.go, internal/control/connect.go, internal/worker/workflow.go, internal/worker/supervisor.go, internal/worker/implementation.go, internal/worker/publish.go, internal/state/store.go, web/src/pages/ProjectsPage.tsx]
tests: [internal/worker/workflow_test.go, internal/settings/settings_test.go]
---

# 46. 设计批准后由 AI 自动认领并实现：项目配置 workflow.implementation + 固定守卫

**In short:** 人类只确认设计并指定负责人（assignee）；项目在控制面项目配置 `workflow.implementation` 启用后，只要同时满足 `status/design-approved` + 恰好一个 assignee + 无冲突认领/实现状态 + `publish.enabled`，ForgeAgent worker 确定性自动加 claim 标签（默认 `status/in-progress`）、发布 AI 认领评论、创建分支/worktree、进入实现并创建 PR（assignee=负责人）。关键守卫固定在 Go 代码中不可关闭；人类不再手工写认领评论或加 `status/in-progress`。同时修复设计确认重放在 `last_comment_id` 已推进时丢弃 `trigger_comment_id` 的问题，重放/预指定负责人可走确定性 `design_approve` 并衔接自动认领。

## Decision

- **配置在项目配置，不在 worker 本地**：`settings.WorkflowConfig.Implementation`（proto `ImplementationWorkflowConfig`）字段：`enabled`（默认 false opt-in）、`claim_label`（默认 `status/in-progress`，不得等于设计标签）、`prompt`（可选实现提示词）。`implementation.enabled=true` 要求 `publish.enabled=true`；控制台项目工作流页新增「AI 认领与实现」Tab。worker 从平台项目配置热加载，`worker.json` 不保存项目 workflow。
- **固定守卫（不可通过配置关闭）**：Issue open；`status/design-approved` 且无 `needs-design-review`/`design-in-progress`；恰好一个非空 assignee（多个/零个 fail closed 不调用模型）；没有 `claim_label` 冲突认领（若已有认领且无本地状态则跳过）；未处于 `pr_created/done/paused`；进行中的 claiming/implementing 只允许同一 delivery 重试；`rec.ImplementationOwner` 与当前 assignee 不一致时 fail closed；项目/资源单写者 lease。
- **AI 认领动作**：确定性状态迁移 `claiming → implementing → pr_created|done`；先持久化 claiming 再 `applyWorkflowLabels` 加 claim 标签；AI 以 bot 身份发认领评论（独立 marker `<!-- forgeagent:claim issue=<n> worker_id=<id> -->`，不复用 reply delivery marker，避免与回复去重冲突），包含负责人、执行员工、时间、分支 `publish.branch_prefix + <domain>-<number>`、预计交付、已批准设计轮次/评论；幂等：已有同 worker 认领评论复用，存在其他 worker 认领评论则报错不重复。
- **触发时机**：设计确认时若已有单一 assignee，`handleDesignApproval` 后立即在同一事件继续 `issue_implement`；若确认时无 assignee，停在 `design-approved`，后续人类设置 assignee 的 assign 事件触发自动认领；重放确认事件时，review + replay + `trigger_comment_id` 命中当前评论且 `isDesignConfirmation` 为真则走确定性 `design_approve`（不因 `last_comment_id` 已推进而落入 LLM `design_review`）。
- **实现与 PR**：实现阶段 prompt 注入负责人、批准轮次/评论与实现配置提示词；worker 写 worktree/分支、跑模型、`publishChanges` 提交推送并复用/创建 PR；实现 PR 的 assignee 覆盖为 Issue 负责人（优先于 `workflow.pr.default_assignees`），PR body 写入负责人、Approved design、`Closes #<issue>`；评审/合并仍按 `workflow.pr` 风险等级与门禁，不自动绕过人工评审。
- **状态边界**：`ResourceState` 新增 `ImplementationState/Owner/WorkerID/Delivery/Branch/ClaimID/PRNumber/PRURL/StartedAt`；AI 仍不得自行添加/移除 `status/design-approved`（仅人类确认评论确定性同步或人类操作）；人类移除 design-approved / 清空 assignee / 关闭 Issue 时停止自动推进/释放未开始认领。

## 拒绝的替代方案

- **要求人类写认领评论/加 status/in-progress**：前期流程由 AI 操作，人工重复劳动且与自动实现目标冲突；只保留人类设计确认与指定负责人职责。
- **仅凭 assignee 就自动实现**：缺少 design-approved 或存在多 assignee/冲突认领时会误启动；保留固定守卫 fail closed。
- **把实现开关/守卫放 worker 本地配置**：项目级行为应由控制面平台项目配置管理并热投影，worker 本地只保留进程级参数。
- **让 LLM 决定认领/标签/PR 创建**：所有权状态机必须在 Go 确定性代码中执行，模型只生成实现代码与回复。
