---
id: 32
title: "确定性评审闭环：标签驱动 Issue 设计多轮、PR 修复、守卫合并与收尾（workflow 配置）"
area: security
status: amended
tags: [workflow, review, merge, labels, design, participants, cleanup, gitea, guardrails]
related: [9, 10, 19, 20, 31]
changed_by: [36]
code: [internal/settings/settings.go, internal/worker/workflow.go, internal/worker/supervisor.go, internal/worker/publish.go, internal/gitea/client.go, internal/control/connect.go, internal/control/backend.go, internal/state/store.go, proto/forgeagent/v1/project.proto]
tests: [internal/worker/workflow_test.go, internal/gitea/client_review_test.go, internal/settings/settings_test.go, internal/control/project_workspace_test.go]
---

> 变更说明（由决策 36 修订）：`status/design-approved` 除人类手动添加外，也可由 worker 根据项目参与人人类的明确设计确认评论确定性同步；AI 仍不得自行推断或自动批准，其余流程不变。

# 32. 确定性评审闭环：标签驱动 Issue 设计多轮、PR 修复、守卫合并与收尾（workflow 配置）

**In short:** 项目新增可选 `workflow` 配置：在保持默认旧触发行为不变的前提下，worker 按项目参与人权限与标签确定性执行 Issue 设计多轮（占位评论原地编辑、跨轮新增 rN）、PR 评审修复（复用原 PR 分支 push）、全部指定评审人确认当前 head 后合并（或无需人评审的 M/S 自动合并）、合并后清理与收尾；合并/标签/收尾守卫全部由 Go 代码执行，不交给 LLM。

## Decision

ForgeAgent 原先只提供 mention/label/review-request 触发、回写评论与可选的 publish 开 PR；决策 010 明确禁止自动合并，PR 评审跟进依赖外部轮询器（如 RongLabel 的 issuewatch/prwatch）。为支持“webhook + worker 替代轮询 watcher”，新增项目级可选 `workflow` 配置（proto `Project.workflow = 25`，additive），默认关闭以保持现有项目行为不变。

### 配置与边界

- **启用条件**：`workflow.enabled=true`；`participants_only` 开启时触发 actor 必须是项目参与人（Issue/PR 作者、assignee、requested reviewer，或仓库协作者 write/admin/owner 权限），机器人账号与自身 marker 评论忽略；非参与人事件不调用模型、不回复。
- **设计工作流** `workflow.design`：标签默认 `status/design-in-progress`、`status/needs-design-review`、`status/design-approved`（必须互不相同）；`prompt`/`review_prompt`/`placeholder_text` 可配置。worker 只确定性管理前两个标签；`status/design-approved` 仅人类可加/可移除，worker 永不添加或移除，也不自动认领/设置 assignee/`status/in-progress`。
- **PR 工作流** `workflow.pr`：`review_label` 默认 `status/needs-human-review`；`auto_merge` 开启时无该标签的 PR 可自动合并；`merge_method` 默认 `squash`；`skip_checks` 默认 false（要求 Gitea combined status 为 success）；`cleanup` 控制合并后收尾；`label_new_pr`/`default_assignees`/`default_reviewers` 控制 worker 创建 PR 时的元数据；`high_risk_paths` 默认覆盖 `internal/auth/`、`internal/scope/`、`migrations/`、`internal/storage/`、`internal/export/`、`proto/`；`merge_commands` 默认 `lgtm`/`可合并`/`可以合并`/`/merge`/`approve`；`post_merge_prompt` 非空时合并后运行一次文档收尾 turn（更新 roadmap/决策等），把修改提交到 `<branch_prefix>closeout-<number>` 收尾分支并开短 PR 按自动合并规则合并，收尾 PR 不递归触发收尾；控制台项目表单提供 workflow 配置页（未启用时保持关闭）。
- **状态字段**：`ResourceState` 新增设计轮次/当前设计评论/占位评论/阶段、评审游标/head/评审人快照等字段（JSON omitempty，兼容旧 KV）。

### 行为规则

- **Issue 设计多轮**：参与人 mention/标签触发且无锁/无 assignee/无 approved/needs-review 时，加 `design-in-progress`、发占位评论，OpenCode 完成后原地编辑同一条评论为定稿（先编辑后切标签），移除 `design-in-progress`、加 `needs-design-review`；`needs-design-review` 期间参与人评审评论触发新一轮：切回 `design-in-progress`、发新的 rN 评论保留旧轮，定稿后回 `needs-design-review`；失败时编辑占位为失败说明并恢复标签（首轮移除 in-progress，修订轮恢复 needs-review）；批准后停止设计跟进。
- **PR 评审**：带 `review_label` 的 PR 拉取会话评论、Review、行内评论并跟踪游标；新参与人反馈触发 `pr_repair`（publish 开启时在 PR 原 head 分支的独立 worktree 修改并 push，不再创建子 PR；回复并推进游标）。push/head 变化后旧确认失效（Approve 要求 `commit_id == 当前 head`，评论指令要求在当前 head 观察时间之后）。全部指定评审人（`requested_reviewers` 快照，空时用 `default_reviewers`）满足确认、无 `REQUEST_CHANGES`、CI/combined status success、PR 非 draft/可合并且 head 未变时，worker 以确定性代码执行 squash merge（带 `head_commit_id`）；执行前重新拉取 PR 校验 head。
- **自动合并**：无 `review_label` 且 `auto_merge=true` 的 PR，若未命中高风险路径、非 draft/可合并、checks success、无 Request changes，则直接合并；命中高风险路径时自动加 `review_label` 升级为人工评审。
- **合并后收尾**（`cleanup=true`）：删除 PR head 分支（幂等）、移除 review label、解析 PR 正文 `Closes/Fixes/Resolves/Refs #N` 关联 Issue，清理 assignee 与 `status/in-progress`/review/design-in-progress 等锁标签并关闭 open Issue；配置 `post_merge_prompt` 时额外运行文档收尾 turn，生成独立 closeout 分支/短 PR（`ResourceState.Closeout` 标记避免递归收尾），由 reconcile/自动合并路径按同一守卫合并。
- **Reconcile**：worker reconcile 对启用 workflow 的 PR 资源提交检查事件，覆盖 CI 完成/漏投 webhook 的待合并 PR；publish 新开 PR 会登记 PR 资源键，使 bot 自身推送被 relay 忽略的事件仍可被 reconcile 处理。
- **事件归一化**：新增 `pull_request_review_comment` 事件映射，默认 webhook 事件列表同步加入。
- **安全边界**：合并/标签/收尾/参与者校验都在 Go 代码中完成；不 force push、不改写历史、不直接推默认分支；合并前重新获取 PR 并核对 head SHA；所有标签操作幂等；Gitea token 仍只走环境变量与客户端内部。

### 被拒绝的方案

- **让 LLM 判断合并/标签**：确认与合并不可逆，必须由确定性代码校验指定评审人、head SHA 与 checks；模型只负责内容与代码修改。
- **保留 workflow 关闭时也改变旧触发**：默认关闭保持向后兼容，由项目显式开启。
- **自动合并时仅凭 CI 成功就忽略评审人**：带 `review_label` 的 PR 必须全部指定评审人对当前 head 确认；有 Request changes 或任一未确认即拒绝。
- **为评审修复另开子 PR**：工作流评审修复直接更新原 PR head 分支，避免多 PR 状态分裂。

关联：RongLabel 决策 41；迁移/试点清单见 RongLabel `docs/process/forgeagent-migration.md`。
