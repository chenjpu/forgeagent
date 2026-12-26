---
id: 17
title: "项目预留上游 Git 平台类型 provider"
area: api
status: active
tags: [project, provider, gitea, forgejo, gitlab, github, migration]
related: [1, 2, 16]
changed_by: []
code: [proto/forgeagent/v1/project.proto, internal/settings/settings.go, internal/control/backend.go, internal/relay/config.go, internal/relay/server.go, internal/worker/config.go, internal/worker/supervisor.go, internal/eventstream/eventstream.go]
tests: [internal/settings/settings_test.go, internal/control/server_test.go, internal/eventstream/eventstream_test.go]
---

# 17. 项目预留上游 Git 平台类型 provider

**In short:** `Project` 新增 `provider` 字段标识上游 Git 平台，空值默认 `gitea`，`forgejo` 归一化为 `gitea`（共用 Gitea 兼容 API 适配器）；事件 consumer filter 从项目 provider 读取，当前只开放 Gitea/Forgejo 兼容实现，后续扩展 GitHub/GitLab 不需要迁移旧项目配置或已有 `gitea` 资源数据。

## Decision

背景：项目配置原本只有 `gitea_url`，事件、资源 key 已包含 provider 前缀，但 consumer filter 和事件校验写死 `gitea`。若未来接入 GitHub/GitLab，再补字段会带来配置语义、路由、consumer filter 与历史数据兼容判断。

- **字段与默认值**：`Project.provider`（proto field 22，JSON `provider`）为空或 `gitea`/`forgejo` 时归一化为 `gitea`；其他值在控制面/relay/worker 校验时拒绝（当前只启用 Gitea 兼容适配器）。旧平台 KV 文档缺字段读取时自动归一化为 `gitea`，无需迁移。
- **数据命名空间**：事件、资源 key、NATS subject 已包含 provider 片段（`gitea/<project>/...`、`evt.<prefix>.<provider>.<project>...`）；`eventstream.EventSubjectFilter` / `EnsureConsumer` 改为接收项目 provider（空值回退 `gitea`）。已有 `gitea` 资源/会话映射保持原样。
- **UI 与配置**：项目基础配置显示“上游 Git 平台”（当前仅 `Gitea / Forgejo（兼容）`），`gitea_url` 暂保留为仓库平台地址字段以兼容旧数据。
- **未做**：不实现 GitHub/GitLab 适配器，不暴露未支持选项，不改变 relay webhook 路径 `/hooks/{project}`。
- 拒绝的方案：现在就把所有平台抽象成多套适配器（超出需求且容易半成品）；继续写死 provider（后续引入多平台需改 consumer filter、事件校验和配置语义）。
