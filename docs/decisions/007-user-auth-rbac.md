---
id: 7
title: "控制台多用户会话认证与四级角色（owner/admin/operator/viewer）"
area: security
status: active
tags: [auth, users, sessions, rbac, owner, admin, operator, viewer, bcrypt, bootstrap]
related: [4, 5]
changed_by: []
code: [internal/auth/auth.go, internal/state/users.go, internal/control/auth.go, internal/control/connect_auth.go, proto/forgeagent/v1/auth.proto, proto/forgeagent/v1/user.proto, web/src/pages/UsersPage.tsx]
tests: [internal/auth/auth_test.go, internal/state/users_test.go, internal/control/auth_rbac_test.go]
---

# 7. 控制台多用户会话认证与四级角色（owner/admin/operator/viewer）

**In short:** 控制台支持多用户独立登录；首次启动从配置 `admin_user` + `admin_password(_env)` 创建默认 owner；用户/会话存 JetStream KV，密码用 bcrypt 哈希，登录返回 bearer 会话 token；角色按 owner > admin > operator > viewer 分级并在服务端强制校验。

## Decision

- 用户存储在 KV `<prefix>_users`（无 TTL），会话存储在 `<prefix>_sessions`（默认 TTL 7 天，只存 token 的 SHA-256）；密码使用 bcrypt 哈希，任何 API 不返回哈希。
- 启动 bootstrap：`NewServer` 在用户桶为空时创建默认 owner 账号（用户名 `admin_user`，密码 `admin_password`/`admin_password_env`）；已有用户时不覆盖/不重复创建。默认密码应在首次登录后修改。
- 认证：`AuthService.Login` 校验用户名/密码（错误/禁用统一返回 `unauthenticated`）后签发随机 bearer token；`Me` 返回当前用户；`Logout` 删除当前会话；`ChangePassword` 校验旧密码并吊销该用户全部会话。HTTP Basic Auth 仍兼容脚本/旧客户端，但每次请求校验密码哈希。
- 角色矩阵：
  - **owner**：全部权限，含 `UserService` 用户管理与 `DeleteProject`；至少保留一个启用 owner（不能删除/禁用/降级最后一个 owner）。
  - **admin**：项目/规则/凭据 CRUD、Webhook 注册、全部 operator 操作；不能管理用户、不能删除项目。
  - **operator**：查看全部、CheckBot、重放事件/DLQ、删除 DLQ、重置会话、忘记 Worker；不能改项目/规则/凭据/Webhook 或管理用户。
  - **viewer**：只读全部视图；所有变更 RPC/旧 REST 返回 `permission_denied`/403。
- 修改/禁用用户或重置密码时吊销该用户所有会话；旧 REST `/api/*` 通过中心化 role 检查保持同样的权限边界。
- 前端使用 bearer token（sessionStorage，仅当前标签页）；导航按角色隐藏用户管理，页面按钮按角色禁用；服务端始终是权限最终裁决者。

拒绝的方案：单配置管理员无限共享密码（无法审计个人操作、无法停用单个用户）；把用户/会话放外部数据库（破坏默认无外部 DB 定位）；仅前端隐藏按钮而不做服务端 RBAC。
