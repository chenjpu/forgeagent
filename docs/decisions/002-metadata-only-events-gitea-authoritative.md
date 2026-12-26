---
id: 2
title: "事件只带元数据，Gitea 是权威历史与上下文源"
area: architecture
status: amended
tags: [metadata, gitea, webhook, comment, replay, prompt]
related: [3]
changed_by: [15]
code: [internal/event/event.go, internal/gitea/normalize.go, internal/worker/prompt.go, internal/worker/supervisor.go]
tests: [internal/event/event_test.go, internal/gitea/gitea_test.go, internal/worker/prompt_test.go]
---

# 2. 事件只带元数据，Gitea 是权威历史与上下文源

**In short:** 事件只发布 project/repo/domain/number/kind/action/actor/delivery 等元数据；评论正文、标题、diff、分支与对话历史由 worker 回查 Gitea 获取，Gitea 是唯一权威记录。

## Decision

relay 验签后把 webhook 归一化为 `forgeagent.v1` 元数据事件；NATS 中不出现评论正文/标题/标签/diff/token。worker 被唤醒后从 Gitea 拉取最新 Issue/PR、评论与 diff 再判定与构造 prompt；回写评论附带隐藏标记 `<!-- forgeagent:v1 delivery=... msg=... -->` 用于去重和自循环防护。

拒绝的方案：在 NATS/KV 中保存完整评论/事件历史作为第二数据源（造成双写、容量增长、与 Gitea 不一致）；控制面依赖中间层历史审计才能重放（重放应基于资源元数据/Gitea 当前状态）。

## Amendment（决策 15）

回写评论的隐藏 marker 扩展为 `<!-- forgeagent:v1 delivery=... msg=... worker_id=... -->`，并在正文顶部增加虚拟员工可见标注；`delivery`/`msg` 仍在最前以兼容既有去重逻辑。见 [决策 15](015-project-scoped-gitea-account-and-worker-attribution.md)。
