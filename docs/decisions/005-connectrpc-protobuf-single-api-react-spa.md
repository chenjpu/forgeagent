---
id: 5
title: "控制面以 protobuf + ConnectRPC v2 为唯一契约，React 纯静态 SPA"
area: api
status: active
tags: [protobuf, connectrpc, connect-go, connect-web, buf, react, vite, antd, SPA]
related: [1]
changed_by: []
code: [proto/forgeagent/v1, buf.yaml, buf.gen.yaml, internal/control/connect.go, web/package.json, web/src]
tests: [internal/control/connect_test.go, web/src/lib/errors.test.ts, web/src/lib/viewState.test.ts, web/src/lib/i18n.test.ts]
---

# 5. 控制面以 protobuf + ConnectRPC v2 为唯一契约，React 纯静态 SPA

**In short:** 控制面 API 契约定义在 `proto/forgeagent/v1/`，用 buf 生成 Go 与 TypeScript 代码；HTTP 由 connect-go v2 提供，React 控制台通过 Connect-Web 调用，旧 REST 仅兼容保留。

## Decision

- proto 按领域拆分：`system.proto`、`project.proto`、`delivery.proto`、`runtime.proto`；服务覆盖健康/总览、项目/规则/CheckBot、Webhook、事件重放、DLQ、Worker、State、Replies。
- `buf lint`（STANDARD）与 `buf breaking`（FILE）守护契约；生成物 `gen/`、`web/src/gen/` 提交仓库。
- 前端采用 Vite 8 + React 19 + TypeScript strict + Ant Design 6 + React Router 8 + TanStack Query 5 + Connect-Web 2 + i18next；`web/dist` 为纯静态产物，可由 Nginx/CDN 或控制面 `web_dir` 托管。
- 文案集中在 `web/src/lib/i18n.ts`，Connect 错误码集中映射 `web/src/lib/errors.ts`，不回显服务端原文。
- 认证继续使用 HTTP Basic Auth：浏览器 sessionStorage 保存凭据，Connect transport 统一注入 Authorization；未认证 Connect 返回 `unauthenticated`。

拒绝的方案：继续维护手写单文件 `ui.html` 与手写 fetch/JSON；新增业务 REST；引入 SSR/Node 运行时或 Tailwind 第二套样式体系。
