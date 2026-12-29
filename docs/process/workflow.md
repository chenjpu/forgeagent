# 协作流程：默认 PR + 按需 Issue

> 状态：2026-12-25 从 RongLabel 的协作规范迁移并适配 ForgeAgent。默认 **PR 描述即规格**；Issue 按需（跨多天、多人协作、高风险、路线图跟踪）。GitHub 与 Gitea 等价映射：Issue/PR/标签/里程碑/分支保护均按平台实际功能使用。
> 相关：[技术栈](../architecture/tech-stack.md) · [设计决策](../decisions/README.md) · [AGENTS.md](../../AGENTS.md)

## 1. 结论

- **默认（M 级）**：不强制建 Issue；PR 描述就是规格，写清目标、变更、验收标准与验证方式，CI 通过后 squash 合并。
- **按需建 Issue**：跨多天/跨会话的路线图任务、多人协作或分工、高风险改动（鉴权/凭据/TTL 与存储策略/proto 破坏性变更/发布）、需要长期跟踪的 Bug。
- **S 级微改**：纯文档/格式/注释等可直接提交 `main`，不建 Issue、不建 PR。
- **L 高风险**：必须人工评审，人工明确确认前不得合并；合并冲突先同步最新 `main` 逐文件解决并重跑门禁，禁止对 `main` 强推或重置历史。

## 2. 流程

**默认路径（M 级，无需 Issue）**

```
从最新 main 建分支 feat/<slug>
  → 写设计说明（并入 PR 描述；约 250–500 字，按 §3 裁剪）
  → 开发（小步提交，Conventional Commits）
  → 开 PR（模板：目标/验收/设计说明/验证/风险）
  → CI 检查 + 自检/评审
  → Squash merge 到 main → 删除分支
```

**按需路径（跨多天 / 多人协作 / 高风险 / 路线图跟踪）**

```
Issue（任务模板，写清验收标准）
  → 检查是否有有效设计：M/L 级先补设计说明；需要人工确认
  → 人工确认设计（人类明确评论确认，或人工添加 `status/design-approved`；参与人确认评论由 worker 确定性同步批准标签，AI 不得自行推断批准）
  → 认领并锁定 Issue（assignee + status/in-progress 标签 + 认领评论；同一 Issue 同时只有一个认领人）
  → 建分支 feat/<issue号>-<slug>
  → 开发（提交引用 #<issue号>）
  → 开 PR（Closes #<issue号>，描述链接设计并写偏差）
  → CI 检查 + 评审
  → Squash merge → 删除分支 → Issue 关闭
```

## 3. Issue 规范

- 何时建：跨多天/跨会话的路线图任务、多人并行或需要分工、高风险改动、需要长期跟踪的 Bug、上游/依赖评估。
- 标题：`[<路线图ID>] <一句话目标>`，Bug 用 `[BUG] ...`。
- 模板：`.github/ISSUE_TEMPLATE/task.md` 与 `bug_report.md`。
- 标签：`type/feature` `type/bug` `type/docs` `type/chore` `type/security`；`area/backend` `area/frontend` `area/infra` `area/docs`；`priority/P0`–`priority/P4`。
- 粒度：1 个 Issue 对应 1 个可独立验收的交付（约 0.5–3 人日）。

### 3.1 工单认领与锁定

多人/多 Agent 共用 Issue 池时，**先认领并锁定，再开工**：

- 开工前只读检查：已有非本人 assignee、或已有 `status/in-progress` 且最近认领评论不是自己 → 视为已被他人锁定，不得开工。
- 认领动作：assignee 置为自己 + 加 `status/in-progress` + 留认领评论（认领人、时间、分支名、预计交付、阻塞）+ 关联已确认设计。
- 锁定期间：一个 Issue 同一时间只有一个认领人；关键进展/阻塞及时评论；主动放弃先评论再释放 assignee 与标签。
- 认领后 3 个自然日无分支 push/PR/进展评论视为超时锁定；逾期可由管理员释放。

### 3.2 设计说明（先设计后认领，按 S/M/L 定量）

| 级别 | 参考篇幅（不含图、代码） | 图 | 阅读目标 |
|---|---|---|---|
| **S** 纯文档/错别字 | 0–2 句：改什么、为什么 | 无 | <30 秒 |
| **M** 普通功能/Bug/页面/接口 | 约 250–500 字 | 0–1 张；流程 3 步以上、有分支或跨模块时画主流程图/时序图 | 2–3 分钟看懂方案与风险 |
| **L** 鉴权/凭据/存储 TTL/队列语义/发布等 | 约 600–1200 字 | 1–2 张；至少 1 张主流程/时序图 | 5–8 分钟不看代码能判断设计是否成立 |

**M/L 级必含：** 目标与验收、范围与非目标、方案与主流程、边界与异常、验证方式、风险与未决问题。L 级另补：数据/状态模型与 TTL/清理、接口/事件契约与兼容、权限与安全、失败/回滚/清理、配置与可观测性、测试映射。

**人工确认：** 有 Issue 的 M 级与 L 级设计须经人类明确评论确认后才能认领与合并；AI 不得自行添加 `status/design-approved` 或绕过确认。实现变化须同步更新设计，合并前与实现保持一致。

## 4. 分支与提交

- 分支：`feat/<slug>`、`fix/<slug>`、`docs/<slug>`、`chore/<slug>`；有 Issue 带 `<issue号>`（如 `feat/12-runtime-interface`）。
- 短生命周期：尽量 ≤ 3 天、≤ 400 行有效 diff；大功能拆为可合入的小步。
- 提交信息：Conventional Commits（`feat:` / `fix:` / `docs:` / `chore:` / `refactor:` / `test:` / `build:`），subject 英文或中文均可；正文可写 `Refs #12`。
- 合并前 rebase 到最新 `main`；冲突逐文件解决、重跑门禁；禁止 force push 到 `main`。
- 多 Agent/多窗口并行使用独立 worktree；主工作区保持干净 `main`，不在主工作区并发切分支写代码。

## 5. PR 规范

- 模板：`.github/PULL_REQUEST_TEMPLATE.md`。
- 必填：目标与验收标准（默认即规格）、设计说明（按 §3.2 定量）、变更摘要、验证方式、自检清单；有 Issue 关联 `Closes #N`。
- 评审关注：正确性、凭据/脱敏、事件语义与幂等、TTL/容量、proto 兼容性、前端类型/文案/错误映射、测试覆盖、文档同步。
- 合并方式：**Squash merge**，合并后删除分支。

## 6. 风险分级与 AI 协作

| 级别 | 典型改动 | Issue | PR | 评审与合并 |
|---|---|---|---|---|
| **S 微改** | 错别字/链接/格式、注释、锁文件小版本 | 不需要 | 可直接提交 `main` | 跑相关检查 |
| **M 默认** | 功能、Bug 修复、页面、普通接口、测试 | 单人/探索默认不建（PR 即规格）；跨多天/路线图/多人协作时建 | 分支 + PR；设计说明约 250–500 字、0–1 图 | 无 Issue 时 AI 跑通 `task check` + 验收清单后可 squash merge；有 Issue 时设计经人工确认后认领 |
| **L 高风险** | 鉴权/凭据、proto 破坏性变更、TTL/存储/队列语义、大版本依赖、发布 | 必须 | 必须 PR，描述含设计/回滚/验证证据，约 600–1200 字 + 1–2 图 | 必须人工评审；人工确认前不得合并；确认无误且门禁通过后由 AI 主动 squash merge |

**人与 AI 的分工：**

1. 人：给目标/确认验收标准；M（有 Issue）/L 级确认设计；高风险改动确认方案。
2. AI/认领人：按流程写设计、认领、建分支、编码、补测试、填模板、跑门禁、给验证结果与风险说明；发现新问题另开 PR，不在本 PR 顺手扩张。
3. 人：合并前抽查 diff（L 级必看），重点看凭据/脱敏、事件/TTL 语义、依赖、用户可见行为；L 级评审意见写在 PR 评论。
4. 合并：M 级由 AI 在 `task check` 通过且验收项勾选后直接 squash merge；L 级等待人工明确确认后由 AI 主动合并并同步收尾。若 CI 不可用，以本地门禁结果为准并在 PR 验证段注明。

## 7. CI 门禁（PR 必过）

- 后端：`buf lint`、`buf generate`、生成物漂移检查、`buf breaking`、`go vet ./...`、`go test ./... -count=1`、`go build ./...`。
- 前端：`cd web && npm test && npm run typecheck && npm run build`。
- 真实依赖测试（NATS `nats-server -js`）缺失时测试必须显式 `t.Skip`，PR 验证段写明哪些真正执行。
- 纯文档改动可按平台能力跳过重任务；跳过 CI 不降低本地验证要求。

## 8. 文档与决策

- 改架构/选型同步 `docs/architecture/tech-stack.md`；改流程同步本文件；改目录/门禁同步 `AGENTS.md` 与 `skills/forgeagent/SKILL.md`。
- 改变 API/TTL/存储/权限/流程约定时，在 `docs/decisions/` 新增下一个编号文件并更新 `README.md` 索引；不重写旧决策原文，用 `amended`/`superseded` 标记。
- 同一内容只维护一处：PR 放实现/验证/规格；Issue 放验收/设计确认；文档放长期约定。
