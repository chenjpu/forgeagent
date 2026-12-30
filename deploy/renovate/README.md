# Renovate（Gitea，Docker 一次性运行）

一个 Renovate 实例即可覆盖多个仓库：通过 `RENOVATE_AUTODISCOVER=true` 自动发现 token 有权限访问的仓库，并按 `RENOVATE_AUTODISCOVER_FILTER` 限定范围（默认 `AI/*`）。

## 文件

- `run-renovate.sh`：单次运行脚本，Docker 容器结束后自动删除；使用 `flock` 防止 cron 重叠执行。
- `renovate.env.example`：环境变量模板。

## 首次准备

1. 在 Gitea 创建独立的 Renovate Bot 账号与 PAT（不要使用管理员账号），授予仓库读写、PR、issue/comment/label 权限。
2. 复制环境变量文件并填写 token：

```bash
sudo install -d -m 0750 /etc/forgeagent
sudo cp renovate.env.example /etc/forgeagent/renovate.env
sudo chmod 0600 /etc/forgeagent/renovate.env
# 编辑 /etc/forgeagent/renovate.env，填写 RENOVATE_TOKEN
```

3. 脚本权限：

```bash
chmod +x deploy/renovate/run-renovate.sh
```

4. 首次建议 dry-run：

```bash
sudo env RENOVATE_DRY_RUN=full deploy/renovate/run-renovate.sh
```

确认日志中的仓库发现结果后，去掉 `RENOVATE_DRY_RUN` 正式执行一次：

```bash
sudo deploy/renovate/run-renovate.sh
```

## 定时执行

Renovate 是“跑一轮就退出”的工具，推荐 cron 或 systemd timer 调度。

### cron（每日 03:30）

```cron
30 3 * * * root /opt/forgeagent/deploy/renovate/run-renovate.sh >> /var/log/forgeagent-renovate.log 2>&1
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
Environment=RENOVATE_ENV_FILE=/etc/forgeagent/renovate.env
ExecStart=/opt/forgeagent/deploy/renovate/run-renovate.sh

[Install]
WantedBy=multi-user.target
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
- `RENOVATE_AUTODISCOVER_FILTER` 默认 `AI/*`，按实际组织/仓库前缀调整。
- 内部 HTTPS Gitea 如使用自签证书，把证书放到宿主机并设置 `RENOVATE_CA_CERT=/path/to/ca.pem`。
- 生产环境建议把 `RENOVATE_IMAGE` 固定到具体版本或 digest，而不是长期使用 `latest`。
