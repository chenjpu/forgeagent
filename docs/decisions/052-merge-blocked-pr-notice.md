---
id: 52
title: "合并命令被守卫拦截时在 PR 写回原因并保持单条通知（扩展决策 45）"
area: architecture
status: active
tags: [workflow, pr, merge, skip, reason, comment]
related: [32, 45]
changed_by: []
code: [internal/worker/workflow.go, internal/worker/supervisor.go, internal/gitea/client.go, web/src/pages/DeliveryHistoryTab.tsx, web/src/lib/deliveryReason.ts]
tests: [internal/worker/workflow_test.go, web/src/lib/deliveryReason.test.ts]
---

# 52. 合并命令被守卫拦截时在 PR 写回原因并保持单条通知

**In short:** 当项目参与人在带 `workflow.pr.review_label` 的 PR 上发出合并命令、但确定性合并守卫不满足时，worker 不调用模型，而是在 PR 上维护**一条**「暂未合并 PR：<原因>」通知评论：首次创建，后续合并命令原地更新同一条评论，合并成功后删除；同时把确定性细节写入 processed marker 的 `workflow_handled: <detail>` 供投递历史展示。仅明确的合并命令评论触发通知，推送/检查状态等其他事件不会反复写评论。

## Decision

- **触发条件**：仅在人工评审路径（PR 带 `review_label`）出现新的、仅包含合并命令的参与人评论（`mergeCommandOnly`）且 `humanMergeReady` 返回阻塞原因时，设置 `workflowDecision.Reply`。其他 PR 事件（push/check/同步/普通跳过）不写 PR 评论；普通反馈评论仍走 `pr_repair` 模型轮次。
- **原因文案**：`mergeBlockedReply` 把确定性原因映射为中文说明并附带当前 head 短 SHA，例如：
  - `no designated reviewers` → 未指定评审人（PR 未请求 reviewer 且项目未配置 `workflow.pr.default_reviewers`）
  - `checks not successful: <state>` → 当前提交检查未通过（状态）
  - `waiting confirmation from <user>` → 等待指定评审人确认当前提交
  - `changes requested by <user>` → 评审人要求修改当前提交
  - `pr not ready/mergeable`、`combined status unavailable`、`changes requested` 等同样有明确文案
- **单条持久评论**：通知评论含稳定隐藏标记 `<!-- forgeagent:merge-block pr=<number> -->`（仅识别机器人自己的评论）。后续合并命令通过 `EditComment` 原地更新该评论，不新增评论；重复相同 delivery 不重复写；同一 PR 最多保留一条。合并成功后调用 `Gitea.DeleteComment` 删除该过期通知（失败仅记日志，不阻塞合并）。
- **投递历史**：无回复的 workflow 跳过在 processed marker 写入 `workflow_handled: <detail>`（如 `workflow_handled: auto-merge disabled`、`workflow_handled: no designated reviewers`），控制面继续投影到 `delivery_attempts.reason` / `delivery_records.latest_reason`；控制台按 `workflow_handled:` 前缀展示「workflow 已处理，无需模型：<本地化细节>」，未知细节原样回退。已发布原因通知评论的投递按决策 45 视为有回复，不填跳过原因。
- **不修改 proto/DB**：沿用既有 `reason` 字符串和评论 API，新增 `gitea.Client.DeleteComment`；不新增迁移，不改事件元数据格式。

## Consequences

- 合并命令被跳过时，Gitea PR 上直接能看到原因（评审人缺失、CI 失败等），不再只在 worker 日志或通用「跳过」状态里排查。
- 不会因 push/check 变化或重复合并命令刷出多条评论；合并后不会遗留过期的「暂未合并」提示。
- 投递历史对无回复跳过仍保留可读的细粒度原因；旧记录/旧 worker 原因码保持兼容。
- `DeleteComment` 依赖 Gitea API `DELETE /repos/{owner}/{repo}/issues/comments/{id}`；删除失败只记日志。
