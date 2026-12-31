---
id: 66
title: "项目研发流程指南 Issue：按生效配置生成并自动置顶、锁定维护"
area: architecture
status: active
tags: [project, workflow, guide, issue, pinned, locked, gitea, onboarding, control, worker]
related: [37, 41, 60, 63, 65]
changed_by: []
code: [proto/forgeagent/v1/project.proto, internal/control/workflow_guide.go, internal/control/workflow_guide_test.go, internal/gitea/client.go, internal/gitea/pin_test.go, internal/gitea/lock_test.go, internal/worker/supervisor.go, internal/worker/workflow_guide_test.go, internal/settings/settings.go, web/src/pages/ProjectsPage.tsx, web/src/lib/i18n.ts]
tests: [internal/control/workflow_guide_test.go, internal/gitea/pin_test.go, internal/gitea/lock_test.go, internal/worker/workflow_guide_test.go]
---

# 66. 项目研发流程指南 Issue：按生效配置生成并自动置顶、锁定维护

**In short:** 控制面新增 `ProjectService.SyncWorkflowGuideIssue`：从项目当前生效配置确定性渲染研发流程、精确指令与标签清单，创建或原地更新唯一一条带 `forgeagent:workflow-guide` marker 的仓库 Issue，并通过 Gitea pin 与 lock API 自动置顶、锁定；worker 将该 Issue 视为只读文档忽略，不进入设计/实现/评审状态机。

## Decision

项目需要一条置顶入口让参与者快速了解研发流程和精确命令，但现有 onboarding Issue 是固定模板生成流程，正文不反映 `triggers` / `workflow` 的生效命令，也没有置顶、锁定维护能力。新增由项目配置驱动的 workflow guide Issue，避免文档与 worker 实际行为漂移，并保证它是只读参考而不是讨论/回复入口。

- **生成来源**：仅从控制面当前项目配置的规范化生效值渲染：bot 提及（含 `bot_username`）、`triggers.slash_commands` / `labels` / 布尔触发项、`workflow.design` 标签与 `start_commands`/`confirm_commands`（空值使用 worker 同源默认值）、`workflow.implementation` 与认领标签、`workflow.pr` 评审标签/自动合并策略/合并命令/默认评审人/高风险路径/收尾开关，以及 workflow kit 标签清单；不渲染 token、密码、env、原始 prompt 正文。
- **唯一与幂等**：Issue 正文首行写入 `<!-- forgeagent:workflow-guide project=<id> template=v1 -->`；控制面扫描 open issues 复用同项目 marker 的 Issue，正文未变化不更新，变化则 `EditIssueBody` 原地更新，不重复创建。标题固定为 `[ForgeAgent] 研发流程与指令指南（<project_id>）`。
- **自动置顶**：通过 Gitea API 封装 `ListPinnedIssues`、`NewIssuePinsAllowed`、`PinIssue`、`MoveIssuePin`、`UnpinIssue`；同步后若未置顶先检查 `new_pin_allowed`，允许则调用 pin。置顶失败不阻断 Issue 创建/更新，返回 `pinned=false` 与 warning。
- **自动锁定（不可编辑/回复）**：通过 Gitea API 封装 `LockIssue`（`PUT /issues/{index}/lock`，`lock_reason=resolved`）与 `UnlockIssue`，Issue 模型携带 `is_locked`；同步后若未锁定则调用 lock，使普通用户不能编辑或回复；已锁定的指南 Issue 仍可在配置变化时由控制面原地更新正文。锁定失败不阻断创建/更新与置顶，返回 `locked=false` 与 warning。
- **API 与权限**：新增 Connect 接口 `ProjectService.SyncWorkflowGuideIssue`，仅 owner/admin 可调用；要求 `workflow.enabled=true` 且 Bot/Operator Gitea 凭据可用；失败使用泛化 Connect 错误，详细错误仅写控制面日志并记录 `project.workflow_guide.sync` 审计。
- **控制台**：项目页“接入检查”标签页新增“同步研发流程指南 Issue（置顶并锁定）”按钮与结果提示/Issue 链接；非 admin、Gitea 不可用或 workflow 未启用时禁用。
- **Worker 只读边界**：worker 在拉取资源后识别 `settings.WorkflowGuideMarkerPrefix`，直接以 `workflow_guide_issue` 原因标记 processed 并跳过 workflow/trigger/模型调用，防止在指南 Issue 中触发设计或实现；即使有权限用户评论也不进入流程。
- **默认值同源**：`settings` 导出 `DefaultPRMergeCommands` / `DefaultHighRiskPRPaths`，与 `NormalizeWorkflowConfig` 共用同一份默认值，指南展示与实际 guard 一致。

## Consequences

- 每个项目可在控制台一键生成、置顶并锁定研发流程指南，配置修改后重新同步即可保持精确指令与标签一致；普通用户不能编辑或回复该 Issue。
- 需要项目 Bot/Operator token 具备创建/编辑 Issue、置顶与锁定权限；Gitea 实例不支持置顶/锁定或仓库禁止新置顶时自动降级为 warning。
- 指南为锁定文档 Issue，不参与设计/实现/评审状态机，也不替代 `docs/process/workflow.md` 等仓库文档。
