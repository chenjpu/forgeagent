---
id: 53
title: "Gitea status webhook 触发 PR 确定性重评与 CI 完成后自动合并"
area: architecture
status: active
tags: [webhook, status, ci, workflow, merge, relay]
related: [32, 45, 52]
changed_by: []
code: [internal/gitea/normalize.go, internal/gitea/client.go, internal/relay/server.go, internal/worker/workflow.go, internal/control/server.go]
tests: [internal/gitea/gitea_test.go, internal/relay/server_test.go, internal/worker/workflow_test.go]
---

# 53. Gitea status webhook 触发 PR 确定性重评与 CI 完成后自动合并

**In short:** 项目 Webhook 订阅新增 Gitea `status` 事件；relay 只接收 `success/failure/error` 终态，忽略 `pending`，将 commit SHA 反查为 open PR number（带缓存）后发布元数据事件 `domain=pr/kind=status/action=<state>`；worker 将 status 事件当作系统事件绕过参与人校验，只重新执行确定性 `evaluatePRWorkflow` 守卫，满足评审人确认 + checks success + mergeable 后立即自动合并，不调用模型、不消费评论/评审游标、不在 status 事件上写 PR 评论；reconcile 保留为 webhook 丢失兜底。

## Decision

- **Webhook 订阅**：`defaultHookEvents` 增加 `status`；已有项目需要在控制台重新注册/更新 Webhook 以订阅「状态」事件。`status` payload 通过 `ParseCommitStatus` 解析 `sha/state/context/repository/sender`；`pending` 和非 `success/failure/error` 状态直接忽略；status 事件不受「sender 是项目 bot 账号则忽略」规则影响（CI 可能通过 bot token 上报状态）。
- **SHA→PR 解析**：status payload 不含 PR number，relay 使用项目 Gitea token 调用 `FindOpenPullRequestBySHA`（分页查询 open PR，按 `head.sha` 匹配）。解析失败返回 502 供 Gitea 重试；无 open PR 返回 200 ignored；解析结果按 `project+sha` 缓存（正向 5 分钟、负向 30 秒，表大小有界清理）。
- **去重/限流**：保留既有按 delivery ID 去重；另对同一 `project+sha+context+state` 在 15 秒窗口内重复的 status 事件忽略为 `duplicate commit status`，不同 context 仍放行以确保最后一个使 combined status 变为 success 的 context 不被丢弃。仅成功发布后才记录去重窗口，Gitea API 失败不会误吞重试。
- **事件**：`NormalizeCommitStatus` 生成 `domain=pr`、`kind=status`、`action=success|failure|error`、`number=<PR>` 的元数据事件；不携带 commit SHA、context、payload 原文或日志。
- **Worker**：`evaluateWorkflow` 允许 `kind=status` 的 PR 系统事件绕过 `isWorkflowParticipant`；在 `evaluatePRWorkflow` 中 status 事件：
  - 不触发 `pr_repair` 模型轮次、不写合并拦截原因通知评论；
  - 若存在未处理的参与人反馈（新评论/评审/行内评论），跳过合并并返回 `new participant feedback pending`，不推进评论/评审游标，等待正常事件处理；
  - 仅执行 `humanMergeReady` / `autoMergeReady` 确定性守卫，通过后执行 guarded merge + 既有清理逻辑；
  - 未满足时记录 `workflow_handled: <detail>` 跳过原因（决策 52），不推进游标。
- **兜底**：保留 worker reconcile 定期巡检（默认 5 分钟），覆盖 webhook 丢失、项目未订阅 status 或历史遗留 PR。

## Consequences

- CI 从 failure 变为 success 后，评审人确认已满足的 PR 可在 webhook 到达后立即自动合并，无需人工再次评论，也不再只依赖 5 分钟 reconcile 延迟。
- 多 context CI 更新不会产生重复合并尝试或 PR 评论噪音；未处理的评审反馈仍由正常评论/评审事件处理，status 事件不会抢先合并。
- 新项目注册 Webhook 默认包含 `status`；已有项目需重新保存 Webhook 才能获得秒级触发，未更新时仍由 reconcile 兜底。
- 后续 `workflow_run` / `workflow_job` 作为 Gitea Actions 增强项另行评估，不纳入本决策。
