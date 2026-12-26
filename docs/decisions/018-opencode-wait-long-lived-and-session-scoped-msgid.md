---
id: 18
title: "OpenCode wait 长连接与按会话隔离的稳定消息 ID"
area: architecture
status: active
tags: [opencode, worker, timeout, idempotency, session]
related: [2, 12]
changed_by: []
code: [internal/opencode/client.go, internal/worker/supervisor.go]
tests: [internal/opencode/client_test.go, internal/worker/prompt_conflict_test.go, internal/worker/supervisor_test.go]
---

# 18. OpenCode wait 长连接与按会话隔离的稳定消息 ID

**In short:** OpenCode `/wait` 是长连接，等待模型完成前可能不返回响应头，因此使用独立的无 ResponseHeaderTimeout HTTP client（由 worker `wait_timeout` 控制总超时）；发送 prompt 使用按 sessionID 派生的稳定消息 ID，同一会话重试幂等，重建会话时自动换新 ID，且把 409 durable conflict 视为“该消息已发送”继续等待结果。

## Decision

背景：worker 在等待 OpenCode 模型轮次超过 30s 时，`http.Transport.ResponseHeaderTimeout = 30s` 会报 `timeout awaiting response headers`；重试时如果 session policy 变化触发重建会话，复用同一 prompt message ID 会被 OpenCode 以 HTTP 409 `Prompt message ID conflicts with an existing durable record` 拒绝，导致 delivery 永久失败。

- **长连接客户端**：`opencode.Client` 维护普通请求 client（ResponseHeaderTimeout 30s）和 `waitHTTP` client（ResponseHeaderTimeout=0，由 `waitCtx` 的 `wait_timeout` 控制截止时间）；`Wait` 只用 `waitHTTP`。
- **会话作用域消息 ID**：`MessageIDForSession(key, delivery, sessionID)` 生成 `msg_...`；同一个 session 下同一 delivery 的重试保持稳定 ID（幂等），session 重建后 ID 自动变化，不与旧会话的 durable prompt 记录冲突。
- **409 幂等处理**：`SendPrompt` 返回 HTTP 409 时视为该 prompt 已存在于当前会话的 durable record，记录日志后继续 `Wait` 并读取 assistant 文本，而不是重试/失败。
- 拒绝的方案：把 wait 的总超时调小（会切断正常的长时间模型调用）；全局放宽 ResponseHeaderTimeout（普通 API 故障会长时间挂起）；409 直接换随机 ID 重发（可能产生重复 prompt）。
