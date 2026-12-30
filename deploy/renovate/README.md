# Renovate（Gitea，Docker 一次性运行）

一个 Renovate 实例即可覆盖多个仓库：通过 `RENOVATE_AUTODISCOVER=true` 自动发现 token 有权限访问的仓库。`RENOVATE_AUTODISCOVER_FILTER` 是可选项，不设置时默认扫描 token 可访问的全部仓库；需要限制范围时再配置（例如 `AI/*`）。

## 文件

- `docker-compose.yml`：Docker Compose 单次运行定义（容器结束后退出，不常驻）。
- `renovate.env.example`：环境变量模板；复制为 `renovate.env`（已被 `.gitignore` 忽略）。
- `run-renovate.sh`：不使用 Compose 时的等价单次运行脚本（`flock` 防 cron 重叠执行）。

## Docker Compose 使用

在 `deploy/renovate/` 目录执行：

```bash
cp renovate.env.example renovate.env
chmod 0600 renovate.env
# 编辑 renovate.env，填写 RENOVATE_TOKEN
```

首次建议 dry-run：

```bash
docker compose run --rm -e RENOVATE_DRY_RUN=full renovate
```

确认日志中的仓库发现结果后，正式执行：

```bash
docker compose run --rm renovate
```

说明：

- Renovate 是“跑一轮就退出”的工具，Compose 服务 `restart: "no"`，由 cron/systemd timer 调度重复执行。
- `renovate.env` 中可配置 `RENOVATE_AUTODISCOVER`、`RENOVATE_AUTODISCOVER_FILTER`（可选）、`RENOVATE_ONBOARDING`、`RENOVATE_ENDPOINT`、`RENOVATE_LOG_LEVEL` 等。
- `RENOVATE_PLATFORM=gitea` 固定在 Compose 中。
- 缓存持久化在命名卷 `renovate-cache`。
- 内部 HTTPS Gitea 使用自签证书时：把证书放到 `deploy/renovate/gitea-ca.pem`，取消 `docker-compose.yml` 中 CA 挂载注释，并在 `renovate.env` 设置
  `NODE_EXTRA_CA_CERTS=/etc/ssl/certs/renovate-extra-ca.pem`。
- 生产环境建议把 `docker-compose.yml` 中的 `image` 固定到具体版本或 digest。

### 首次准备（Gitea）

1. 在 Gitea 创建独立的 Renovate Bot 账号与 PAT（不要使用管理员账号），授予仓库读写、PR、issue/comment/label 权限。
2. 如使用 cron/systemd 调用 Compose，建议把目录放到固定位置（例如 `/opt/forgeagent/deploy/renovate`）。

## 定时执行

### cron（每日 03:30）

```cron
30 3 * * * root cd /opt/forgeagent/deploy/renovate && /usr/bin/docker compose run --rm renovate >> /var/log/forgeagent-renovate.log 2>&1
```

### systemd timer

`/etc/systemd/system/forgeagent-renovate.service`：

```ini
[Unit]
Description=ForgeAgent Renovate pass
Requires=docker.service
After=docker.service

[Service]
Type=oneshot
WorkingDirectory=/opt/forgeagent/deploy/renovate
ExecStart=/usr/bin/docker compose run --rm renovate
```

`/etc/systemd/system/forgeagent-renovate.timer`：

```ini
[Unit]
Description=Run ForgeAgent Renovate daily

[Timer]
OnCalendar=*-*-* 03:30:00
Persistent=true

[Install]
WantedBy=timers.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now forgeagent-renovate.timer
```

## 脚本方式（可选）

不使用 Compose 时，可用 `run-renovate.sh`：

```bash
sudo install -d -m 0750 /etc/forgeagent
sudo cp renovate.env.example /etc/forgeagent/renovate.env
sudo chmod 0600 /etc/forgeagent/renovate.env
# 编辑 /etc/forgeagent/renovate.env，填写 RENOVATE_TOKEN
sudo env RENOVATE_DRY_RUN=full deploy/renovate/run-renovate.sh
sudo deploy/renovate/run-renovate.sh
```

脚本默认读取 `/etc/forgeagent/renovate.env`，可用 `RENOVATE_ENV_FILE` 覆盖。

## 仓库端配置

每个仓库可放自己的 `renovate.json`，例如：

```json
{
  "$schema": "https://docs.renovatebot.com/renovate-schema.json",
  "extends": ["config:recommended"],
  "labels": ["risk/M", "status/needs-human-review"],
  "reviewers": ["chenjpu"],
  "packageRules": [
    {
      "matchUpdateTypes": ["major"],
      "enabled": false
    },
    {
      "matchUpdateTypes": ["patch", "minor"],
      "groupName": "non-major dependencies"
    }
  ]
}
```

说明：

- 默认 `RENOVATE_ONBOARDING=false`：没有 `renovate.json` 的仓库会跳过；设为 `true` 后 Renovate 会创建 onboarding PR。
- `RENOVATE_AUTODISCOVER_FILTER` 可不指定；指定时按实际组织/仓库前缀配置，例如 `AI/*`。
