---
id: 37
title: "项目接入套件 Phase 1：workflow 模板导出与标签清单"
area: api
status: active
tags: [workflow, template, skill, labels, onboarding]
related: [32, 36]
changed_by: []
code: [proto/forgeagent/v1/project.proto, proto/forgeagent/v1/config.proto, internal/settings/settings.go, internal/control/workflow_kit.go, internal/control/workflow_kit_templates.go, internal/control/connect_workflow_templates.go, internal/control/connect.go, internal/control/onboarding.go, internal/control/templates/workflow-kit/, web/src/pages/ProjectsPage.tsx, web/src/pages/PlatformSettingsPage.tsx]
tests: [internal/control/workflow_kit_test.go, internal/control/workflow_kit_config_test.go, internal/control/onboarding_test.go]
---

# 37. 项目接入套件 Phase 1：workflow 模板导出与标签清单

**In short:** 新增 `ProjectService.GetWorkflowKit`（viewer+），按当前项目配置生成不包含密钥的三份接入产物：可合并到目标仓库的 `AGENTS.md` 规范片段、`.opencode/skills/forgeagent-workflow/SKILL.md` 模板、`labels.json` 标签清单；控制台项目页提供「接入模板」弹窗查看/复制/下载。此阶段只导出，不修改目标仓库；一键初始化缺失标签作为 Phase 2。

## Decision

新项目接入 ForgeAgent workflow 需要手工复制流程规范、手工创建标签，漏标签会导致 worker 运行时失败。Phase 1 提供只读导出能力：

- **API**：`ProjectService.GetWorkflowKit(GetWorkflowKitRequest{project_id})` -> `GetWorkflowKitResponse{project_id, template_version, generated_at, labels[], files[]}`；要求 viewer+，项目不存在返回 not_found；不新增 REST 业务接口。
- **模板内容**：全部从项目公开配置生成（Project ID/Name/Repo/BotUsername/Triggers/Workflow/Publish），不读取或输出 token/bot_token/webhook_secret；包含项目上下文、触发方式、设计标签与人类确认语义（含决策 36 确认评论同步）、设计启动/确认精确指令、认领锁定/单写者、PR 风险标签/评审/合并/冷静期/高风险路径、验证门禁与禁止事项；同步决策 64/65/66：设计修订摘要与 PR 修复处理摘要格式、Issue/PR 正文状态卡 marker 归属与预留占位、置顶锁定只读流程指南 Issue（`forgeagent:workflow-guide`）。
- **文件**：`AGENTS.md`、`.opencode/skills/forgeagent-workflow/SKILL.md`、`labels.json`；模板带 `<!-- forgeagent:workflow-template <version> project=<id> -->` marker（labels.json 用 `template_version/project_id` 字段）；有效版本为 schema 版本 `v2` + 三份模板内容 SHA-256 前 8 位（如 `v2-0254cf7b`），任何模板内容变化自动变化。v2 升级后 onboarding 任务复用按项目前缀 `<!-- forgeagent:onboarding project=<id> ` 匹配旧版本 Issue 并刷新正文，不重复创建；接入文件检查扩展 `.gitea`/`.github` 的 Issue/PR 模板。
- **默认可配置模板（v2）**：默认模板以 `go:embed` 文件存放在 `internal/control/templates/workflow-kit/`（`agents.md.tmpl`、`skill.md.tmpl`、`onboarding-issue.md.tmpl`、`workflow-guide.md.tmpl`）；平台配置 `settings.Document.workflow_kit_templates` 支持系统模板的平台级覆盖（空值=内置默认，按平台配置 revision/审计持久化，不进入项目配置）；研发流程指南由 `workflow_guide_md` 渲染，默认版式见决策 66。覆盖保存前用 `text/template`（`missingkey=error`、128KB 上限、禁止自定义模板包含保留 marker）与样例数据校验；渲染时自动注入权威 marker，模板不得删除/伪造。
- **配置管理 API/控制台**：`ConfigService.GetWorkflowKitTemplates/UpdateWorkflowKitTemplates/PreviewWorkflowKitTemplate/ResetWorkflowKitTemplate`（admin/owner；更新/重置支持 `expected_revision` 乐观锁）；控制台新增 admin/owner 导航「平台设置」（`/settings`）→「接入模板」，支持编辑三份模板、选择项目预览渲染（AGENTS.md/SKILL.md/labels.json/onboarding-issue.md）、查看生效版本与覆盖来源、单模板或全部恢复默认；不修改目标仓库。
- **标签清单**：默认包含风险 `risk/S|M|L`、`status/todo|in-progress|done`、`type/feature|bug|chore|docs`、`ai-assist`；按项目 workflow 配置纳入自定义设计标签（in-progress/review/approved）、PR 人工评审标签及 triggers.labels，去重并输出 `#rrggbb` 颜色与中文用途说明。
- **控制台**：项目列表操作区新增「接入模板」按钮，弹窗展示标签表格与各文件内容，支持复制、下载；不修改目标仓库。
- **后续 Phase 2**：控制台一键初始化 Gitea 缺失标签（幂等创建、diff 预览、审计、不删除/覆盖已有标签），不在本决策范围。

## Consequences

- 新项目可按当前 workflow 配置自助获取一致的接入规范与标签清单，减少复制粘贴与漏标签。
- 模板生成是纯函数、无副作用、不包含密钥；修改 workflow 自定义标签后重新打开弹窗即可获得更新版本。
- 平台管理员无需改代码/发版即可调整接入模板，并通过预览、乐观锁、配置修订与审计追踪变更；内置默认模板仍随代码评审与发布演进。
