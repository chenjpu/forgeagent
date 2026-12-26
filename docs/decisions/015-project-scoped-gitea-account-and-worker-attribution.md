---
id: 15
title: "项目级单一 Gitea 账号与虚拟员工操作标注"
area: security
status: active
tags: [gitea, account, attribution, audit, comment, pull-request]
related: [2, 4, 10, 13]
changed_by: []
code: [internal/worker/attribution.go, internal/worker/trigger.go, internal/worker/supervisor.go, internal/worker/publish.go]
tests: [internal/worker/attribution_test.go, internal/worker/supervisor_test.go, internal/worker/publish_test.go]
---

# 15. 项目级单一 Gitea 账号与虚拟员工操作标注

**In short:** 一个项目继续共用一个 Gitea bot 账号（`bot_username`/`bot_token`）；实际操作者通过回写评论顶部、PR 标题/正文和提交 trailer 中的虚拟员工（Agent ID / `worker_id`）可见标注区分，隐藏 marker 同步增加 `worker_id` 便于审计与幂等对账。暂不引入 Agent 级 Gitea 账号。

## Decision

背景：同一项目下可能有多个虚拟员工（不同 `worker_id`），但项目只配置一套 Gitea bot 账号。Agent 级独立账号会引入多套 token 管理、多账号权限校验、Relay/Worker 多 bot 防循环以及同项目独立事件路由（否则共享 durable consumer 会随机投递导致目标 Agent 漏触发），成本明显高于当前需求。

- **账号归属**：Gitea 账号/凭据仍归属项目（`Project.bot_username`、`bot_token`；在线配置，项目级 `*_env` 已移除，见决策 16），同项目所有 Agent/worker 共享；能力角色仍按同项目启用 worker 角色一致校验，权限取该账号与角色交集。暂不支持 Agent 级 Gitea 账号，也不做双模式。
- **评论标注**：worker 回写评论正文顶部增加可见引用，例如 `> 🤖 虚拟员工：\`0001\`（committer）`；角色来自该 worker 的平台投影 `workers[worker_id].role`，未配置时省略。评论作者仍是项目 bot 账号。
- **PR 标注**：PR 标题追加 `[<worker_id>]`，正文增加 `- Virtual employee: \`<worker_id>\` (role)`；提交信息增加 `Virtual-Employee: <worker_id>` trailer。
- **隐藏 marker**：保持 `delivery`/`msg` 在前，兼容旧评论去重与扫描，追加 `worker_id`：`<!-- forgeagent:v1 delivery=<id> msg=<messageID> worker_id=<worker_id> -->`；含特殊字符的 `worker_id` 做标记安全转义（`<`/`>` HTML 转义，`--` 拆开），防止提前闭合注释。
- 拒绝的方案：
  - **Agent 级 Gitea 账号双模式**：当前非必需，且需要联动改造多账号权限校验、多 bot 防循环与按 Agent 的独立 consumer/路由，收益不足；
  - **仅靠 Gitea 账号区分虚拟员工**：同项目共享账号时无法区分，必须额外依赖正文/PR/提交标注；
  - **只写隐藏 marker 不给人类看**：隐藏标记在 Gitea 正文渲染中不可见，审查者无法直接知道是哪个虚拟员工操作。

后续若出现独立 Gitea 用户审计、不同仓库权限或按账号/提及定向触发等硬需求，再新增决策引入 Agent 级账号与独立事件路由。
