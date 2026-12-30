---
id: 57
title: "用户明确 @机器人但事件被忽略时在 Gitea 回复原因与建议"
area: architecture
status: active
tags: [worker, relay, mention, skip, reply, gitea]
related: [32, 45, 52]
changed_by: []
code: [internal/worker/ignored.go, internal/worker/supervisor.go, internal/worker/workflow.go, internal/relay/server.go, internal/gitea/mention.go]
tests: [internal/worker/workflow_test.go, internal/relay/server_test.go]
---

# 57. 用户明确 @机器人但事件被忽略时在 Gitea 回复原因与建议

**In short:** 用户评论明确 `@机器人`（项目配置的 mention 名或 `bot_username`）但事件最终被忽略/跳过时，除平台投递历史/ignored receipt 记录原因外，还要在 Gitea 原 Issue/PR 回复一条确定性中文说明：给出忽略原因与可执行建议，不调用模型；同一 delivery 用标准隐藏 marker 幂等，重试/重放不重复刷评论。真正执行了动作的事件（合并成功、高风险升级）和由后续事件接管的 `coalesced` 不回复忽略原因；已有合并拦截通知评论时不重复回复。

## Decision

- **触发条件**：仅当事件绑定评论 `trigger_comment_id` 对应的是非机器人评论且明确 @ 了机器人时才回复；不 @ 或仅普通评论保持静默。机器人自己或带隐藏 marker 的评论不触发。
- **回复时机**：
  - worker workflow 判定 `handled && !triggered` 且未执行动作（非 `ActionTaken`、无既有 `wf.Reply` 通知）时，按跳过原因回复；若已发布合并拦截通知（决策 52）则不再重复回复；
  - workflow 未触发（`not_triggered`）时回复触发规则建议；
  - 项目暂停：relay 在入口忽略前尽力直接在 Gitea 回复「项目暂停」及解除建议（不发布事件），worker 若收到暂停前已发布的事件也会尝试补发回复；
  - `coalesced` 表示由后续事件接管，不回复；`ActionTaken`（合并成功/高风险升级）不视为忽略。
- **回复内容**：`buildIgnoredMentionReply` 将原因映射为中文说明 + 建议，覆盖非项目参与者、Issue 已关闭、PR 已合并/关闭、设计进行中、Issue 已锁定实现、设计已批准未自动实现、未命中触发、PR 不可合并、检查未通过、等待评审人确认、评审要求修改、自动合并未开启、高风险升级、项目暂停等；未知原因输出原始细节 + 通用建议。回复注明为自动原因回复，不会再次触发机器人。
- **幂等**：worker 使用 `buildReplyBodyWithReplay` 标准 marker（`delivery=<delivery>` + `ignored-...` msg），重试/重放通过 `commentWithDelivery` 或重放目标编辑避免重复；relay 暂停回复使用同样 marker 前缀并在回复前检查已有评论。
- **平台记录**：保留 processed marker 的跳过原因与投递历史忽略原因；回复同时写入 `ReplyRecord` 供历史展示。

## Consequences

- 用户明确 @机器人 后若未被处理，不仅在控制台能看到跳过原因，Gitea 评论线程也会直接得到原因与下一步建议，减少“无响应”困惑。
- 不调用模型、不为未 @ 评论或 bot 自身评论产生噪音；合并/升级动作和合并拦截通知不会出现重复回复。
- 无 proto/DB schema 变更。
