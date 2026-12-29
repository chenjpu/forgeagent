---
id: 43
title: "调测入口：operator 通过 control 按需读取 Gitea Webhook 投递原文，不落 ForgeAgent 存储"
area: api
status: superseded
tags: [webhook, delivery, debug, gitea, operator]
related: [2, 42, 44]
changed_by: [44]
code: [internal/gitea/hook_delivery.go, internal/control/connect_deliveries.go, web/src/pages/GiteaDeliveryModalButton.tsx, web/src/pages/DeliveriesPage.tsx, web/src/pages/DeliveryHistoryTab.tsx]
tests: [internal/gitea/hook_delivery_test.go, internal/control/delivery_history_test.go]
---

# 43. 调测入口：operator 通过 control 按需读取 Gitea Webhook 投递原文，不落 ForgeAgent 存储

**In short:** 投递详情不再只跳 Gitea Webhook 列表；新增 `DeliveryService.GetGiteaWebhookDelivery`（operator+），由 control 用项目 Gitea 凭据解析该项目 Webhook 的 hook ID，再按 delivery UUID 调用 Gitea/Forgejo `GET /repos/{owner}/{repo}/hooks/{id}/deliveries/{uuid}` 返回该次投递的 request/response 原文用于弹窗调测。ForgeAgent 不落库/不缓存 webhook body；敏感 header 脱敏，正文截断限长；Gitea 版本不支持、hook 未注册或记录已清理时返回 `available=false` 与原因，并给出直达该 hook 页面（或 hooks 列表）的链接。

## Decision

- **按需读取而非存储**：新增 `GetGiteaWebhookDelivery(project, delivery)` RPC，需要 operator 及以上角色；control 使用 `projectGiteaClient` 读取 Gitea hooks 列表，匹配项目默认 webhook URL 得到 hook ID，再调用 Gitea API 获取 delivery；响应仅用于当前弹窗展示，不写 `delivery_records`/`ignored_receipts` 或其他持久化存储。
- **兼容降级**：Gitea/Forgejo 旧版本没有 deliveries API（404/405/501）、hook 未找到或投递已清理时返回 `available=false` + `reason`（`hook_not_found` / `delivery_not_found_or_unsupported` / `unsupported` / `gitea_error` / `gitea_unavailable`）+ `hook_id`/`hook_url`；`hook_url` 优先直达 `/{repo}/settings/hooks/{id}`（Gitea hook 编辑页内嵌投递历史），否则回退 `/{repo}/settings/hooks`。
- **脱敏与限长**：请求/响应 headers 中 `authorization`/`cookie`/`token`/`secret` 值替换为 `***`；request/response body 最多保留 200000 个字符并标注截断；不记录日志正文/凭据。
- **控制台**：在途与历史详情抽屉新增「查看 Gitea 投递内容」按钮（operator+），弹窗展示投递状态、Request/Response headers 与格式化 body；失败时显示原因与 Gitea Webhook 页面入口；保留「打开 Gitea 消息」跳转原始 Issue/PR/评论位置。

## 拒绝的替代方案

- **只跳 Gitea Webhook 列表**：无法定位对应 hook/投递记录，调测意义不足；改为解析 hook ID 并优先直达 hook 页面 + 按 UUID 读取投递原文。
- **把 Gitea 投递原文持久化进 ForgeAgent 历史/忽略表**：形成第二份 Gitea 历史与敏感内容副本；继续遵守决策 2/42 的元数据边界。
- **把原始读取接口开放给 viewer**：webhook body 可能包含私有内容与请求头；要求 operator+ 并由控制面代理项目凭据，前端不接触 token。

## Superseded（决策 44）

实际 Gitea 实例未启用/不支持 deliveries 查询 API，详情页入口点击后只能提示打不开内容，属于多余入口。决策 44 移除按钮、Gitea 客户端方法与实现，只保留「打开 Gitea 消息」入口与可复制的 delivery ID；RPC 保留 deprecated 空桩以保持 wire 兼容。
