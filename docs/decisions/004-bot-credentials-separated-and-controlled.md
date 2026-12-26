---
id: 4
title: "机器人账号凭据与操作凭据分离，由控制面配置并校验"
area: security
status: amended
tags: [bot, token, env, credentials, webhook, control, check-bot]
related: [2]
changed_by: [16]
code: [internal/settings/settings.go, internal/control/server.go, internal/control/connect.go, internal/worker/config.go, internal/worker/supervisor.go, internal/worker/trigger.go]
tests: [internal/control/server_test.go, internal/worker/config_test.go, internal/worker/supervisor_test.go, internal/worker/trigger_test.go]
---

# 4. 机器人账号凭据与操作凭据分离，由控制面配置并校验

**In short:** 控制面用 `token`/`token_env` 管理 webhook；worker 用 `bot_token`/`bot_token_env` 执行 Gitea 后端操作，缺省回退 operator token；`bot_username` 支持 Gitea `@name` 并自动作为提及触发词。

## Decision

- `Project` 配置包含 `bot_username`、`bot_token`/`bot_token_env` 与 operator `token`/`token_env`。
- 控制面响应清空所有 secret，只返回 `*_set` 与 env 名；PUT 空值保留旧密钥，显式 env 切换清空字面量。
- worker 解析凭据时优先 bot token；bot token 已配置时不要求 operator token env 存在。`bot_username` 归一化去掉前导 `@`。
- 触发判定除 `mention_names` 外，自动把 `@<bot_username>` 作为有效提及（按 token 边界匹配）。
- 控制面 `GET /api/projects/{id}/bot` 与 Connect `CheckBot` 调 Gitea `/api/v1/user` 校验账号匹配，不返回 token。

拒绝的方案：worker/控制面共用唯一 token 且无法分辨机器人身份；把 token 写入日志或返回前端；要求用户手动把 `@bot_username` 重复写入 `mention_names`。

## Amendment（决策 16）

项目级 `*_env` 引用（`token_env`、`bot_token_env`、`webhook_secret_env`）已移除：Gitea 凭据改为控制台在线配置并存入内部 KV，响应仍只返回 `*_set`。详见 [决策 16](016-online-only-project-gitea-credentials.md)。
