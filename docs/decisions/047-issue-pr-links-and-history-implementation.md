---
id: 47
title: "投递历史记录实现/PR 关联元数据，并建立 Issue↔PR 关系索引"
area: storage
status: active
tags: [delivery-history, implementation, pr, issue, links]
related: [40, 46]
changed_by: []
code: [internal/state/store.go, internal/worker/supervisor.go, internal/control/delivery_history.go, internal/control/issue_pr_links.go, internal/control/connect_deliveries.go, internal/database/models.go, internal/database/delivery_history.go, internal/database/issue_pr_links.go, proto/forgeagent/v1/delivery.proto, web/src/pages/DeliveryHistoryTab.tsx, web/src/pages/IssuePRLinksTab.tsx]
tests: [internal/database/delivery_history_test.go, internal/control/delivery_history_test.go]
---

# 47. 投递历史记录实现/PR 关联元数据，并建立 Issue↔PR 关系索引

**In short:** worker 在 processed marker 中附带实现与 PR 关联快照（认领评论、分支、负责人、PR 编号/URL、设计轮次/评论、关联 Issue）；控制面投影到 `delivery_attempts`（只追加）与 `delivery_records`（摘要），并维护独立的 `issue_pr_links` 关系索引表。控制台投递历史展示实现关联，新增「Issue ↔ PR 关联」页签查询关系。Gitea 仍是 Issue/PR 关系与状态的权威来源，ForgeAgent 只保存元数据与链接。

## Decision

- **worker processed marker 扩展**：`state.ProcessedDelivery`（KV marker）新增 `implementation_status`、`claim_comment_id`、`implementation_branch`、`implementation_owner`、`pr_number`、`pr_url`、`design_round`、`design_comment_id`、`linked_issues`；`MarkProcessedResult` 保存完整快照，marker 仍不可变幂等。`finishWithState` 从 `ResourceState` 提取实现快照，PR 事件从 PR body 解析 `Closes/Refs`，Issue 实现事件在已创建 PR 时关联当前 Issue。
- **投递历史结构字段**：`delivery_attempts` 新增同名字段；`delivery_records` 新增 `latest_*` 摘要（按 attempt 顺序取最新非空值）。历史详情 API 返回实现字段和关联 Issue；重放/投影不改写已有终态 attempt。
- **Issue↔PR 关系索引**：新增 `issue_pr_links` 表，唯一键 `(project_id, issue_number, pr_number)`，保存 `pr_url`、`relation`（closes/refs）、`pr_state`（open/merged/closed）、`source`（implementation/pr_body）、`delivery`。实现事件创建 `closes` 关系；PR 事件按 PR body 解析 `refs` 关系并在 closed/reopened 时更新该 PR 所有关系状态。重复投影幂等 upsert。
- **控制面投影**：`SyncDeliveryHistory` 在每次 upsert attempt 后同步关系索引；`ListIssuePRLinks` RPC 返回可按 project/issue/pr 过滤的关系列表（无 DB 时 `available=false`）。
- **控制台展示**：投递历史列表资源旁显示 PR 徽标；详情显示实现状态、认领评论、负责人、分支、关联 PR、关联 Issue；attempt 表显示 PR/认领/设计依据快照；投递页新增「Issue ↔ PR 关联」Tab。
- **边界**：只保存编号、URL、关系类型、状态、负责人、分支等元数据；不复制 PR 正文、diff 或评论内容；PR 不新增投递历史根记录；Gitea 仍是权威源。

## 结果与影响

- **收益**：设计确认 → 认领 → 实现 → PR 链路可追溯；Issue/PR 关系在平台内可查询，不依赖人工修改 PR 正文；PR 状态变化可更新索引状态。
- **代价**：migration 0011 为 `delivery_attempts`/`delivery_records` 增加列并新增表；worker 与 control 需同步升级以读取新 marker 字段（旧 marker 字段为空，回退到旧展示）。
- **不做**：不在 ForgeAgent 复制 Gitea issue/PR 正文或 diff；不把 PR 自动生成新投递历史；不替代 Gitea 权威关系校验。
