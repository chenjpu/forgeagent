---
id: 44
title: "移除 Gitea 投递原文调试入口，只保留原始消息链接"
area: frontend
status: active
tags: [webhook, delivery, debug, ui]
related: [42, 43]
changed_by: []
code: [web/src/pages/DeliveriesPage.tsx, web/src/pages/DeliveryHistoryTab.tsx]
tests: []
---

# 44. 移除 Gitea 投递原文调试入口，只保留原始消息链接

**In short:** 实际 Gitea 实例不支持 `/hooks/{id}/deliveries/{uuid}` 查询（点击后只能返回不可用），投递详情里的「Gitea Webhook 投递 / 查看 Gitea 投递内容」入口既多余又造成困惑；移除 Gitea 客户端 delivery 方法、前端弹窗按钮与相关文案（`GetGiteaWebhookDelivery` RPC 保留 deprecated 空桩以兼容 proto），详情页只保留「打开 Gitea 消息」原始 Issue/PR/评论直达链接和可复制的 delivery ID。

## Decision

- 移除 `internal/gitea` 的 `GetHookDelivery` 客户端代码及测试；`DeliveryService.GetGiteaWebhookDelivery` RPC/消息保留在 proto 中并标记 `deprecated`，handler 仅做角色校验并返回 `connect.CodeUnimplemented`，避免破坏既有 proto 契约。
- 移除在途/历史详情抽屉中的「Gitea Webhook 投递」静态列表链接和「查看 Gitea 投递内容」弹窗按钮；不再展示无法打开的投递原文。
- 保留「打开 Gitea 消息」入口（跳转触发该投递的 Issue/PR/评论锚点）与 delivery ID 复制；调测时 Webhook 原始请求由 Gitea 管理员在 Gitea 侧查看（若版本支持），ForgeAgent 继续不存储 webhook body。
- 若未来确认 Gitea/Forgejo 实例稳定支持投递查询 API，可另立决策重新引入，但必须默认隐藏且不可用时不展示失败入口。

## Consequences

- 详情页更干净，不再出现无意义的失败提示。
- 投递原始 body 调测只能依赖 Gitea 侧能力或外部日志；ForgeAgent 仍保持元数据边界（决策 2/42）。
