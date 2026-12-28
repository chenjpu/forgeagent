---
id: 10
title: "工作区修改发布闭环：按资源 worktree 分支、提交、推送与创建 PR"
area: security
status: amended
tags: [publish, pull-request, worktree, branch, git, gitea, audit, idempotency]
related: [8, 9, 6, 32]
changed_by: [32]
code: [internal/worker/publish.go, internal/worker/workspace.go, internal/worker/policy.go, internal/worker/config.go, internal/worker/supervisor.go, internal/gitea/client.go, internal/settings/settings.go, internal/control/backend.go, internal/control/connect.go, proto/forgeagent/v1/project.proto, proto/forgeagent/v1/runtime.proto]
tests: [internal/worker/publish_test.go, internal/worker/workspace_test.go, internal/worker/config_test.go, internal/worker/prompt_test.go, internal/gitea/gitea_test.go, internal/settings/settings_test.go, internal/control/project_workspace_test.go]
---

# 10. 工作区修改发布闭环：按资源 worktree 分支、提交、推送与创建 PR

**In short:** 项目显式开启 `publish.enabled` 且工具权限允许 edit 时，每个 Issue/PR 使用独立 git worktree 和确定性分支，worker 在 Agent 回复后自动提交、推送并以机器人身份创建/复用 PR 并把 PR 链接回写评论；默认关闭，永不自动合并或强推。

> **Amended.** 决策 32 新增可选 `workflow` 配置：在确定性守卫（项目参与人、指定评审人确认当前 head、checks success、无 Request changes、高风险路径升级）满足时允许 worker 执行 guarded squash merge 与合并后清理/收尾；`workflow.pr` 开启时 PR 评审修复直接在原 PR head 分支工作并更新原 PR，不再另开子 PR；`publish` 的默认关闭、不 force push、不直接推默认分支等边界不变。

## Decision

背景（issue #13）：此前 worker 只回写评论，Agent 即使修改了工作区代码也不会提交/开 PR；且项目工作区是所有资源共享的一个检出，直接让 Agent 在共享检出上改代码会互相污染。目标是可选的、安全且幂等的提交/PR 闭环，默认不触碰远端仓库。

- **配置（默认关闭）**：项目新增 `publish { enabled, base_branch, branch_prefix }`（proto `PublishConfig`，`Project.publish = 20`；JSON/平台文档/控制台项目表单同步；控制台 admin 角色校验沿用 `PutProject`）。`branch_prefix` 默认 `forgeagent/`；`base_branch` 留空时：Issue 取仓库默认分支（`GET /repos/{owner}/{repo}` 的 `default_branch`），PR 跟进取该 PR 的 `head.ref`。开启要求有可用工作区（`workspace_root` 或绝对 `workdir`）且有效工具权限允许 `edit`（`read_write` 或 `custom`/显式 `edit * allow`）；控制面直接拒绝 `read_only`/`deny_all` 的显式配置，worker 用同一 `buildSessionPermissions` + `permissionsAllow` 复核有效策略。
- **按资源隔离 worktree**：开启 publish 的会话目录不再是共享工作区，而是 `<workspace_root>/.worktrees/<project>/<branch 目录名>` 下的独立 git worktree，分支名确定性为 `<branch_prefix><domain>-<number>`（如 `forgeagent/issue-21`、`forgeagent/pr-8`）。复用规则：worktree 已存在直接复用（保留未提交修改与重试现场）；本地分支存在则 `git worktree add <dir> <branch>`；`origin/<branch>` 存在则跟踪检出（在已有 PR 分支上追加提交）；否则从 `origin/<base_branch>` 新建分支。worktree 创建/获取用独立互斥锁串行，避免并发 git worktree 元数据竞争。fork PR 的 head 分支不在 origin 时会在准备阶段失败并进入重试/DLQ（首版只支持同仓分支）。
- **发布流程**（`internal/worker/publish.go`，在 Agent 回复校验/截断后、写 Gitea 评论前执行）：
  1. `git status --porcelain`：有修改则 `git add -A` + `git commit`；提交身份通过子进程环境 `GIT_AUTHOR_*/GIT_COMMITTER_*` 设为 `bot_username`（缺省 `forgeagent`）与 `<name>@users.noreply.<gitea-host>`；提交信息 `forgeagent: update <domain> #<number> - <resource title>`，正文含 Source URL 与 Delivery 便于审计。
  2. 计算待推送提交：若 `origin/<branch>` 存在比较 `origin/<branch>..HEAD`，否则比较 `origin/<base>..HEAD`；`ahead > 0` 时执行非强制 `git push -u origin <branch>`。没有任何修改且没有已发布分支时直接跳过（不发 PR、不改评论）。
  3. 幂等 PR：先 `FindOpenPullRequest(head=<branch>, base=<base>)`，存在则复用；不存在才 `CreatePullRequest`（打开失败后再查一次，收敛并发/重试产生的 409/重复创建）。PR 标题 `forgeagent: <resource title>`（截断 110 字符）；正文包含 branch → base、Source URL、Event delivery、Agent 摘要（最多 2000 字符）与 `Refs #<number>`（不自动关闭 issue）。
  4. 回写评论追加 `[ForgeAgent] 已推送分支 \`<branch>\`，PR：<url>`；资源状态记录 `branch`/`pull_request_url`（proto `Resource.branch=11`、`pull_request_url=12`，控制台会话页展示）；日志记录 `worker: published key=... branch=... pr=... committed=... pushed=... created=...`。
- **幂等与失败语义**：推送成功后 PR 创建失败、或 PR 创建后评论失败时，handle 返回错误、保留 pending 并由 JetStream 重投/重试；重试复用已有提交/分支/PR，不产生重复提交或重复 PR；成功后写入隐藏 marker 避免重复评论。push 被分支保护拒绝或冲突时返回错误进入 DLQ，不发布错误评论；worktree 与本地提交保留供人工检查/清理（不自动 reset/删除用户数据）。
- **凭据与人工确认门禁**：push/fetch/worktree 全部走 `workspaceManager.git`，bot token 仅经子进程 `GIT_CONFIG_*` 的 `http.extraHeader` 注入并脱敏错误输出，不进入 remote URL、`.git/config`、argv、日志、会话 prompt/metadata、PR 正文或评论（测试断言）。**ForgeAgent 不提供任何自动合并/强推/改历史能力**；PR 即人工评审门禁，生产仓库应开启分支保护与 required review，L 级/生产仓库可保持 `publish.enabled=false` 或仅使用 `read_only`。
- **适配器解耦**：发布流程封装在 worker 的 `publish.go`，Gitea 侧仅依赖 `Repository/FindOpenPullRequest/CreatePullRequest` 三个方法；后续决策 6 的 Forge 适配器实现同语义即可替换。

拒绝的方案：直接推送到默认/基础分支（绕过评审与保护）；多个 Issue/PR 共用共享检出直接改代码（并发污染与丢改动）；`push --force`/amend 处理重试（改写历史）；自动合并 PR（高风险不可逆）；把 token 放进 remote URL 或 `.git/config`（落盘泄露）；重试时重新提交空 commit 或重复开 PR。
