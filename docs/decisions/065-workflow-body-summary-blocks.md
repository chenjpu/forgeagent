---
id: 65
title: "Issue 设计与 PR 评审修复摘要正文顶部受控块"
area: architecture
status: active
tags: [worker, workflow, design, pr, gitea, body, summary]
related: [58, 59, 63, 64]
changed_by: []
code: [internal/gitea/client.go, internal/worker/body_summary.go, internal/worker/workflow.go, internal/worker/supervisor.go]
tests: [internal/worker/body_summary_test.go, internal/worker/workflow_test.go]

---

# 65. Issue 设计与 PR 评审修复摘要正文顶部受控块

**In short:** 在 Issue 正文和 PR 描述顶部维护由 ForgeAgent 自动更新的紧凑摘要块，解决设计/评审回复在评论时间线底部、长文本难以快速定位的问题。块由固定 HTML 注释 marker 限定，只替换 marker 内部，绝不改人类正文；设计评论与 PR 修复回复评论仍是 canonical 来源，正文块是确定性派生索引。无 marker 时首次插入顶部；已有 marker 原地更新；marker 缺失一半/重复/错序或内容含 marker 时 fail-safe 跳过并记录日志。

## Decision

- **Issue 设计状态卡（精简）**：markers 为 `<!-- forgeagent:design-summary:start -->` / `<!-- forgeagent:design-summary:end -->`。内容为紧凑 `## 最新设计状态`：首行 `当前版本：rN（待评审/已批准）[#最新设计评论](...)` 合并轮次、状态与最新设计评论快捷链接（不再附带“含本版修订摘要”说明文案，避免冗余与 r1 不准确）；批准后补充已批准设计评论 #ID/批准人/时间；以及一行有界 `历史设计：r1 [#id](...) · r2 [#id](...)`（由 `ResourceState.DesignHistory` 维护最近 8 轮，且只列此前轮次、排除当前最新轮次与已单列的已批准评论，避免同一链接重复）。**正文块不再复制修订摘要表/全文**，完整摘要只在 canonical 设计评论顶部。
- **PR 评审修复状态卡（精简）**：markers 为 `<!-- forgeagent:pr-review-summary:start -->` / `<!-- forgeagent:pr-review-summary:end -->`。内容为 `## 最新评审修复状态`：当前 head 短 SHA、最新修复回复快捷链接（不附带摘要说明文案）、分支（如有）、一行有界 `历史修复：` 回复/head 快捷链接（由 `ResourceState.PRRepairHistory` 维护最近 8 条，只列此前修复回复、排除当前最新回复）；正文不复制处理摘要表。
- **受控写入**：`upsertManagedBodyBlock` 严格校验 marker：无 marker 时插入正文顶部并保留原文；有唯一合法 marker 对时仅替换内部；重复/错序/缺失一半或内容包含 marker 时拒绝更新（不覆盖正文）。Gitea `EditIssueBody` 通过 `PATCH /repos/{owner}/{repo}/issues/{n}` 同时适用于 Issue 与 PR。更新前重新读取当前正文，保持幂等（内容相同不写入）。
- **确定性链接（第一阶段）**：链接 URL 全部由 worker 根据 `project.gitea_url/repo/number` 生成，模型只输出稳定 token：`评论 #id` → `<issue|pull URL>#issuecomment-id`；`行内 #id` → 同一评论锚点；`评审 #id` → PR 页面（Gitea 各版本 review anchor 不稳定，避免死链）；`§3、§5` 等章节引用整组链接到本轮设计评论（Issue）或本轮修复回复评论（PR）。链接化同时作用于 canonical 设计评论/PR 修复回复的摘要段（发送前确定性改写）和正文状态卡快捷链接；基础 URL 或 ID 缺失时保留纯文本；第一阶段不做逐章节 heading 深链。
- **更新时机**：设计评论 r1/r2+ 成功发布或原地更新后、设计批准（确认命令或人工标签）后同步 Issue 状态卡；PR `pr_repair` 回复成功发布并完成可选 publish 后同步 PR 状态卡（重新读取 PR 取当前 head/分支）。正文更新为 best-effort：失败只记录 warning，不阻断设计/评审/发布主流程，后续事件可重试；Issue/PR 评论与 ResourceState 仍是权威。
- **模板与历史数据**：RongLabel 仓库模板顶部已预留空 marker 占位（task/bug/PR 模板）；未进入设计/评审流程的普通 Issue/PR 不自动写入。历史数据采用一次性手动迁移：仅回填真正进入设计/PR 评审流程且状态权威的 open 资源，不猜测普通单、不伪造历史没有的修订摘要；迁移同样遵守 marker 替换/顶部插入与原文保留规则。
- **范围边界**：不改变设计评论/PR 修复回复评论自身格式与交付幂等；不写 PR 合并状态到摘要块（合并由既有 merge-pending/merge-block 评论与守卫维护）。

## Consequences

- 打开 Issue/PR 顶部即可通过精简状态卡直达最新设计评论/修复回复及历史轮次链接；原文不被长摘要表挤占，评论时间线/评论内保留完整逐轮记录与可点击引用。
- 正文块作为派生视图可能短暂滞后或更新失败，但不会破坏权威评论/状态，且失败可重试；评论摘要链接由 worker 确定性生成，避免错误 URL。
- 新仓库模板可预置空 marker 固定位置；无模板的旧/外部仓库仍由 worker 首次更新时顶部插入。
