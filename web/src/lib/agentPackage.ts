import { buildWorkerRegistrationConfig, workerConfigFileName } from "./agentConfig";
import { createStoredZip } from "./zip";

export interface AgentRuntimePackageInput {
  workerId: string;
  tokenEnv: string;
  controlUrl: string;
  /** One-time worker token. When present it is written to the local .env file. */
  token?: string;
  workspaceRoot?: string;
  opencodeUrl?: string;
}

export interface AgentRuntimePackageFile {
  name: string;
  content: string;
}

function safeWorkerId(workerId: string): string {
  return (
    workerId
      .trim()
      .replace(/[^A-Za-z0-9._-]+/g, "_")
      .replace(/^_+|_+$/g, "") || "worker"
  );
}

function workerStatusURL(controlUrl: string): string {
  try {
    const u = new URL(controlUrl);
    return `${u.protocol}//${u.hostname}:18787/api/workers`;
  } catch {
    return "http://127.0.0.1:18787/api/workers";
  }
}

function buildTaskfile(input: AgentRuntimePackageInput): string {
  const configName = workerConfigFileName(input.workerId);
  const statusUrl = workerStatusURL(input.controlUrl);
  return `version: '3'

silent: true

dotenv: ['.env']

vars:
  CFG: '${configName}'
  PID: 'run/worker.pid'
  LOG: 'run/worker.out.log'
  ERR: 'run/worker.err.log'
  STATUS_URL: '${statusUrl}'

tasks:
  default:
    desc: 后台启动虚拟员工 ${input.workerId}
    cmds:
      - task: start

  start:
    desc: 后台启动虚拟员工 ${input.workerId}
    cmds:
      - >-
        {{if eq .OS "Windows_NT"}}pwsh -NoProfile -Command "New-Item -ItemType Directory -Force run | Out-Null; (Start-Process forgeagent-worker -ArgumentList '-config','{{.CFG}}' -WorkingDirectory (Get-Location).Path -RedirectStandardOutput '{{.LOG}}' -RedirectStandardError '{{.ERR}}' -WindowStyle Hidden -PassThru).Id | Set-Content '{{.PID}}'"{{else}}mkdir -p run; nohup forgeagent-worker -config {{.CFG}} > {{.LOG}} 2> {{.ERR}} < /dev/null & echo $! > {{.PID}}{{end}}

  run:
    desc: 前台启动虚拟员工 ${input.workerId}（Ctrl+C 停止）
    cmds:
      - forgeagent-worker -config {{.CFG}}

  stop:
    desc: 停止虚拟员工 ${input.workerId}
    cmds:
      - >-
        {{if eq .OS "Windows_NT"}}pwsh -NoProfile -Command "if (Test-Path '{{.PID}}') { Stop-Process -Id (Get-Content '{{.PID}}') -Force -ErrorAction SilentlyContinue; Remove-Item '{{.PID}}' -Force }; & forgeagent-worker -config '{{.CFG}}' -offline | Out-Null; exit 0"{{else}}if [ -f {{.PID}} ]; then kill "$(cat {{.PID}})" 2>/dev/null || true; rm -f {{.PID}}; fi; forgeagent-worker -config {{.CFG}} -offline >/dev/null 2>&1 || true{{end}}

  restart:
    desc: 重启虚拟员工 ${input.workerId}
    cmds:
      - task: stop
      - task: start

  status:
    desc: 查看 relay 上的 worker 状态（JSON）
    cmds:
      - >-
        {{if eq .OS "Windows_NT"}}curl.exe{{else}}curl{{end}} -s {{.STATUS_URL}}

  logs:
    desc: 跟踪虚拟员工 ${input.workerId} 日志
    cmds:
      - >-
        {{if eq .OS "Windows_NT"}}pwsh -NoProfile -Command "if (Test-Path '{{.LOG}}') { Get-Content '{{.LOG}}' -Wait -Tail 50 } else { 'no log yet' }"{{else}}tail -n 50 -f {{.LOG}}{{end}}

  install-worker:
    desc: 在线 go install 安装/更新 forgeagent-worker 到系统 PATH（可用 WORKER_GO_VERSION 指定版本）
    cmds:
      - >-
        {{if eq .OS "Windows_NT"}}pwsh -NoProfile -Command 'if (-not (Get-Command go -ErrorAction SilentlyContinue)) { Write-Error "go toolchain not found in PATH"; exit 1 }; $existing = Get-Command forgeagent-worker.exe -ErrorAction SilentlyContinue; if ($existing) { $dir = Split-Path -Parent $existing.Source } else { $dir = Join-Path $env:LOCALAPPDATA "forgeagent\\bin"; $userPath = [Environment]::GetEnvironmentVariable("Path", "User"); if ($userPath) { if (-not $userPath.Split(";").Contains($dir)) { [Environment]::SetEnvironmentVariable("Path", (($userPath.TrimEnd(";") + ";" + $dir).TrimStart(";")), "User") } } else { [Environment]::SetEnvironmentVariable("Path", $dir, "User") } }; New-Item -ItemType Directory -Force $dir | Out-Null; $dest = Join-Path $dir "forgeagent-worker.exe"; $tmp = Join-Path $env:TEMP ("forgeagent-go-" + [guid]::NewGuid().ToString("N")); New-Item -ItemType Directory -Force $tmp | Out-Null; $env:GOBIN = $tmp; $ver = if ($env:WORKER_GO_VERSION) { $env:WORKER_GO_VERSION } else { "latest" }; go install ("github.com/chenjpu/forgeagent/cmd/forgeagent-worker@" + $ver); if ($LASTEXITCODE -ne 0) { Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue; exit $LASTEXITCODE }; Copy-Item -Force (Join-Path $tmp "forgeagent-worker.exe") $dest; Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue; Write-Output ("installed " + $dest)'{{else}}set -e; command -v go >/dev/null 2>&1 || { echo "go toolchain not found in PATH"; exit 1; }; tmpbin="$(mktemp -d)"; GOBIN="$tmpbin" go install "github.com/chenjpu/forgeagent/cmd/forgeagent-worker@\${WORKER_GO_VERSION:-latest}"; dest="\${WORKER_INSTALL_PATH:-/usr/local/bin/forgeagent-worker}"; if [ -w "$(dirname "$dest")" ]; then install -m 0755 "$tmpbin/forgeagent-worker" "$dest"; else sudo install -m 0755 "$tmpbin/forgeagent-worker" "$dest"; fi; rm -rf "$tmpbin"; echo "installed $dest"{{end}}
`;
}

function buildReadme(input: AgentRuntimePackageInput, hasToken: boolean): string {
  const configName = workerConfigFileName(input.workerId);
  const lines = [
    `# 虚拟员工 ${input.workerId} 运行包`,
    "",
    "## 启动",
    "",
    "1. 确认 `forgeagent-worker` 已安装并在 PATH 中，control / relay / NATS 可访问。",
    "2. 支持 Windows、Linux 与 macOS（Taskfile 会按系统自动选择启动方式）；需要 go-task（`task`）、`curl`，日志使用 `tail`（Windows 使用 PowerShell）。",
    "3. 在本目录执行：",
    "",
    "```powershell",
    "task start      # 后台启动（默认也是 task）",
    "task status     # 查看在线状态",
    "task logs       # 跟踪日志",
    "task stop       # 停止",
    "task restart    # 重启",
    "task run        # 前台启动，Ctrl+C 停止",
    "task install-worker  # 用 go install 在线安装/更新最新 forgeagent-worker 到系统 PATH",
    "```",
    "",
    "## 文件",
    "",
    `- \`Taskfile.yml\`：go-task 启动任务`,
    `- \`${configName}\`：worker 注册配置（worker_token_env=${input.tokenEnv}）`,
    "- `.gitignore`：忽略 `.env`、`run/`、`var/`，避免把凭证和工作区提交到仓库",
    hasToken
      ? "- `.env`：包含本次一次性 Agent Token、可选 `FORGEAGENT_NATS_PASSWORD` 和 `WORKER_GO_VERSION`（NATS 开启认证时填写密码；worker 版本默认 `latest`，升级时可改为 `v0.5.0` 或 commit），请妥善保管，不要提交或分享"
      : `- \`.env.example\`：运行前请把 token 写入 \`.env\`（环境变量 ${input.tokenEnv}）；NATS 开启认证时同时填写 FORGEAGENT_NATS_PASSWORD；\`WORKER_GO_VERSION\` 默认 \`latest\`，升级时可改为指定版本`,
    "",
    "## 说明",
    "",
    `- 控制面地址：${input.controlUrl}`,
    "- 项目范围、默认模型与能力角色（viewer / committer）统一在控制台「虚拟员工」页面维护，运行节点本地不再需要配置这些字段。",
    "- 该 Agent Token 只应写入本机 `.env` 或环境变量；如泄露请在控制台虚拟员工页面轮换。",
    "- 如果控制面 NATS 开启认证，请把 NATS 密码写入 `.env` 的 `FORGEAGENT_NATS_PASSWORD`（NATS 用户名由控制面 Bootstrap 自动下发）；未开启认证可留空。",
    "- worker **仅支持在线安装**：`task install-worker` 执行 `go install github.com/chenjpu/forgeagent/cmd/forgeagent-worker@$WORKER_GO_VERSION`（需要本机 Go 工具链与网络）；运行包不包含 worker 二进制，不提供预编译/离线安装包，也不支持在运行包内本地编译源码。",
    "- 版本由 `.env` 的 `WORKER_GO_VERSION` 控制，默认 `latest`；升级时修改为 `v0.5.0` 或 commit 后重新执行 `task install-worker` 即可；Linux/macOS 默认安装到 `/usr/local/bin/forgeagent-worker`（可用 `WORKER_INSTALL_PATH` 覆盖），Windows 优先覆盖现有 PATH 中的 `forgeagent-worker.exe`，否则安装到 `%LOCALAPPDATA%\\forgeagent\\bin` 并加入用户 PATH。",
    "- 平台未给该虚拟员工配置负责项目时，默认参与所有项目；可在「虚拟员工」页面编辑负责项目。",
    "",
  ];
  return `${lines.join("\n")}`;
}

/** Files included in a downloadable digital-employee runtime package. */
export function buildAgentPackageFiles(input: AgentRuntimePackageInput): AgentRuntimePackageFile[] {
  const configName = workerConfigFileName(input.workerId);
  const tokenEnv = input.tokenEnv.trim() || "FORGEAGENT_WORKER_TOKEN";
  const files: AgentRuntimePackageFile[] = [
    { name: "Taskfile.yml", content: buildTaskfile({ ...input, tokenEnv }) },
    {
      name: configName,
      content: buildWorkerRegistrationConfig({
        workerId: input.workerId,
        tokenEnv,
        controlUrl: input.controlUrl,
        workspaceRoot: input.workspaceRoot,
        opencodeUrl: input.opencodeUrl,
      }),
    },
    { name: ".gitignore", content: ".env\nrun/\nvar/\n" },
    { name: "README.md", content: buildReadme({ ...input, tokenEnv }, Boolean(input.token)) },
  ];
  const versionLine = "\n# 运行包 worker 版本：latest 或 v0.5.0 / commit；执行 task install-worker 时读取\nWORKER_GO_VERSION=latest\n";
  if (input.token) {
    files.push({ name: ".env", content: `${tokenEnv}=${input.token}\nFORGEAGENT_NATS_PASSWORD=\n${versionLine}` });
  } else {
    files.push({ name: ".env.example", content: `${tokenEnv}=\nFORGEAGENT_NATS_PASSWORD=\n${versionLine}` });
  }
  return files;
}

/** ZIP filename for a worker runtime package. */
export function agentPackageFileName(workerId: string): string {
  return `forgeagent-worker-${safeWorkerId(workerId)}.zip`;
}

/** Builds a downloadable ZIP archive for one digital employee. */
export function buildAgentPackageZip(input: AgentRuntimePackageInput): Uint8Array {
  const encoder = new TextEncoder();
  return createStoredZip(
    buildAgentPackageFiles(input).map((file) => ({
      name: file.name,
      data: encoder.encode(file.content),
    })),
  );
}
