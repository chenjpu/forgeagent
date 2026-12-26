---
id: 16
title: "项目 Gitea 凭据只在线配置，移除项目级 *_env"
area: security
status: active
tags: [gitea, credentials, token, webhook, env, control]
related: [4, 15]
changed_by: []
code: [internal/settings/settings.go, internal/control/connect.go, internal/control/backend.go, internal/control/server.go, internal/relay/config.go, internal/relay/server.go, internal/worker/config.go, web/src/pages/ProjectsPage.tsx]
tests: [internal/control/server_test.go, internal/control/server_credentials_test.go, internal/worker/config_test.go]
---

# 16. 项目 Gitea 凭据只在线配置，移除项目级 *_env

**In short:** 项目级 Gitea 凭据（`token`、`bot_token`、`webhook_secret`）只在控制台「项目」页面在线填写并存入内部 KV 平台配置；移除 `token_env`、`bot_token_env`、`webhook_secret_env` 的配置与解析；relay 允许 `projects` 为空并从 KV 平台配置热加载项目。

## Decision

背景：项目配置同时维护字面量和 `*_env` 环境变量名，用户容易填了 env 名但忘记在 control/relay/worker 进程环境里提供变量（如 `env GITEA_TOKEN is empty`），且 env 引用优先于在线值导致行为不直观。当前为自托管单控制面部署，在线配置 token 并接受平台 KV 保存密钥更简单。

- **在线字段**：项目配置只保留 `token`（控制面 webhook 管理）、`bot_token`（worker 后端 Gitea 操作，缺省回退 `token`）、`webhook_secret`（Gitea webhook 签名校验，control 注册 hook 与 relay 校验必须一致）。
- **移除项目级 env 引用**：`settings.Project`、配置示例、控制面/relay 解析逻辑、worker 项目配置与 Web UI 均移除 `token_env`/`bot_token_env`/`webhook_secret_env`。proto 为保持 wire 兼容保留 field 7/9/11 并标记 `deprecated = true`，服务端不读取、响应始终留空。
- **密钥脱敏**：控制台/HTTP/Connect 响应仍清空上述 secret 字段，只返回 `token_set`/`bot_token_set`/`webhook_secret_set`；PUT 传空值/掩码值保留旧值。密钥明文仅保存在内部 KV 平台配置供 relay/worker 热加载，平台 KV 访问与备份需按敏感数据保护。
- **relay 启动**：`relay.json` 的 `projects` 允许为空；relay 启动后通过 `WatchPlatformConfig` 加载 KV 平台配置中的项目（含 `webhook_secret`）并热更新，避免在 relay 配置重复维护项目密钥。
- **进程级 env 保留**：`worker_token_env`、`nats_password_env`、`admin_password_env`、`opencode.password_env` 属于机器/进程级密钥，不在 `Project` 中，继续保留。
- **全局控制面 Gitea 凭据**：控制面读取进程环境变量 `GITEA_TOKEN`（部署 `.env` / systemd 注入）作为控制台调用 Gitea API 的唯一凭证（注册/查询 webhook、CheckBot 回退），配置一次即可；项目配置页面不再显示或填写 Operator Token。保存项目时控制面会把当前 `GITEA_TOKEN` 写入项目的内部 `token` 字段（平台文档投影，供 relay/worker 兼容回退）并覆盖旧值；若未设置 `GITEA_TOKEN` 则沿用兼容的旧项目 token 字段。worker 仍按 `bot_token` → `token` 回退。轮换全局 GITEA_TOKEN 后重启控制面并重新保存一次项目（或直接在项目页更新 Bot Token）即可刷新平台文档。
- **迁移**：旧 KV 平台配置中的纯 env 引用字段会被忽略，仅含 env 引用的项目需要管理员在控制台重新在线填写 token/bot token/webhook secret；已有字面量字段保留。

拒绝的方案：继续保留两套模式（增加理解与泄漏面，且 env 优先级易造成线上误配）；把项目级密钥全部塞进 proto 响应或前端读取（禁止，必须只写不读）。
