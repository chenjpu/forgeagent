import { ReloadOutlined, SaveOutlined, EyeOutlined } from "@ant-design/icons";
import { Alert, App, Button, Card, Descriptions, Input, Select, Space, Spin, Tabs, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import type { PreviewWorkflowKitTemplateResponse, WorkflowKitTemplateSet } from "../gen/forgeagent/v1/config_pb";
import { configClient, projectClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";

const TEMPLATES_QUERY_KEY = ["config", "workflow-kit-templates"];

type TemplateKey = "agentsMd" | "skillMd" | "onboardingIssueMd" | "workflowGuideMd";
type TemplateDraft = Record<TemplateKey, string>;

const TEMPLATE_KEYS: TemplateKey[] = ["agentsMd", "skillMd", "onboardingIssueMd", "workflowGuideMd"];
const RESET_KEYS: Record<TemplateKey, string> = {
  agentsMd: "agents_md",
  skillMd: "skill_md",
  onboardingIssueMd: "onboarding_issue_md",
  workflowGuideMd: "workflow_guide_md",
};

function serverValues(set?: WorkflowKitTemplateSet): TemplateDraft {
  return {
    agentsMd: set?.agentsMd ?? "",
    skillMd: set?.skillMd ?? "",
    onboardingIssueMd: set?.onboardingIssueMd ?? "",
    workflowGuideMd: set?.workflowGuideMd ?? "",
  };
}

export function PlatformSettingsPage() {
  const { t } = useTranslation();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const [draft, setDraft] = useState<TemplateDraft>({ agentsMd: "", skillMd: "", onboardingIssueMd: "", workflowGuideMd: "" });
  const [activeTemplate, setActiveTemplate] = useState<TemplateKey>("agentsMd");
  const [selectedProject, setSelectedProject] = useState("");
  const [previewProjectId, setPreviewProjectId] = useState("");
  const [preview, setPreview] = useState<PreviewWorkflowKitTemplateResponse | null>(null);
  const [activePreviewFile, setActivePreviewFile] = useState("AGENTS.md");

  const templates = useQuery({
    queryKey: TEMPLATES_QUERY_KEY,
    queryFn: () => configClient.getWorkflowKitTemplates({}),
  });
  const projects = useQuery({
    queryKey: ["projects", "list"],
    queryFn: () => projectClient.listProjects({}),
  });

  const defaults = useMemo(() => serverValues(templates.data?.defaults), [templates.data?.defaults]);
  const overrideFlags: Record<TemplateKey, boolean> = {
    agentsMd: templates.data?.agentsOverridden ?? false,
    skillMd: templates.data?.skillOverridden ?? false,
    onboardingIssueMd: templates.data?.onboardingOverridden ?? false,
    workflowGuideMd: templates.data?.workflowGuideOverridden ?? false,
  };

  useEffect(() => {
    if (!templates.data) return;
    const next = serverValues(templates.data.override);
    const fallback = serverValues(templates.data.defaults);
    const merged = {
      agentsMd: next.agentsMd || fallback.agentsMd,
      skillMd: next.skillMd || fallback.skillMd,
      onboardingIssueMd: next.onboardingIssueMd || fallback.onboardingIssueMd,
      workflowGuideMd: next.workflowGuideMd || fallback.workflowGuideMd,
    };
    setDraft(merged);
  }, [templates.data]);

  useEffect(() => {
    if (!selectedProject && projects.data?.projects?.length) {
      setSelectedProject(projects.data.projects[0].id);
    }
  }, [projects.data, selectedProject]);

  const applyMutationResult = (result: { override?: WorkflowKitTemplateSet }) => {
    const next = serverValues(result.override);
    setDraft({
      agentsMd: next.agentsMd || defaults.agentsMd,
      skillMd: next.skillMd || defaults.skillMd,
      onboardingIssueMd: next.onboardingIssueMd || defaults.onboardingIssueMd,
      workflowGuideMd: next.workflowGuideMd || defaults.workflowGuideMd,
    });
    void queryClient.invalidateQueries({ queryKey: TEMPLATES_QUERY_KEY });
    setPreview(null);
  };

  const updateTemplates = useMutation({
    mutationFn: () =>
      configClient.updateWorkflowKitTemplates({
        expectedRevision: templates.data?.revision ?? 0n,
        agentsMd: draft.agentsMd,
        skillMd: draft.skillMd,
        onboardingIssueMd: draft.onboardingIssueMd,
        workflowGuideMd: draft.workflowGuideMd,
      }),
    onSuccess: (result) => {
      message.success(t("platformSettings.saved"));
      applyMutationResult(result);
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const resetTemplate = useMutation({
    mutationFn: (template: string) =>
      configClient.resetWorkflowKitTemplate({
        expectedRevision: templates.data?.revision ?? 0n,
        template,
      }),
    onSuccess: (result) => {
      message.success(t("platformSettings.resetDone"));
      applyMutationResult(result);
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const previewTemplates = useMutation({
    mutationFn: () => {
      if (!selectedProject) throw new Error("preview project required");
      return configClient.previewWorkflowKitTemplate({
        projectId: selectedProject,
        agentsMd: draft.agentsMd,
        skillMd: draft.skillMd,
        onboardingIssueMd: draft.onboardingIssueMd,
        workflowGuideMd: draft.workflowGuideMd,
      });
    },
    onSuccess: (result) => {
      setPreview(result);
      setPreviewProjectId(selectedProject);
      setActivePreviewFile(result.files[0]?.path ?? "AGENTS.md");
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const templateMeta: Record<TemplateKey, { label: string; resetLabel: string }> = {
    agentsMd: { label: t("platformSettings.agentsMd"), resetLabel: t("platformSettings.agentsReset") },
    skillMd: { label: t("platformSettings.skillMd"), resetLabel: t("platformSettings.skillReset") },
    onboardingIssueMd: { label: t("platformSettings.onboardingIssueMd"), resetLabel: t("platformSettings.onboardingReset") },
    workflowGuideMd: { label: t("platformSettings.workflowGuideMd"), resetLabel: t("platformSettings.workflowGuideReset") },
  };

  const onPreview = () => {
    if (!selectedProject) {
      message.warning(t("platformSettings.previewMissing"));
      return;
    }
    previewTemplates.mutate();
  };

  return (
    <div className="page-wrap">
      <h2>{t("platformSettings.title")}</h2>
      <p className="page-subtitle">{t("platformSettings.subtitle")}</p>
      {templates.isLoading ? (
        <Spin />
      ) : templates.isError ? (
        <Alert type="error" message={t(errorMessageKey(templates.error))} />
      ) : templates.data ? (
        <Space direction="vertical" size={16} style={{ width: "100%" }}>
          <Card size="small" title={t("platformSettings.templatesTitle")}>
            <Alert type="info" showIcon message={t("platformSettings.templatesHint")} style={{ marginBottom: 12 }} />
            <Descriptions size="small" column={3} style={{ marginBottom: 12 }}>
              <Descriptions.Item label={t("platformSettings.revision")}>{templates.data.revision.toString()}</Descriptions.Item>
              <Descriptions.Item label={t("platformSettings.effectiveVersion")}>
                <span className="mono">{templates.data.effectiveVersion}</span>
              </Descriptions.Item>
              <Descriptions.Item label={t("platformSettings.source")}>
                <Space>
                  <Tag color={overrideFlags.agentsMd ? "orange" : "default"}>
                    AGENTS.md: {overrideFlags.agentsMd ? t("platformSettings.sourceOverride") : t("platformSettings.sourceDefault")}
                  </Tag>
                  <Tag color={overrideFlags.skillMd ? "orange" : "default"}>
                    SKILL.md: {overrideFlags.skillMd ? t("platformSettings.sourceOverride") : t("platformSettings.sourceDefault")}
                  </Tag>
                  <Tag color={overrideFlags.onboardingIssueMd ? "orange" : "default"}>
                    Issue: {overrideFlags.onboardingIssueMd ? t("platformSettings.sourceOverride") : t("platformSettings.sourceDefault")}
                  </Tag>
                </Space>
              </Descriptions.Item>
            </Descriptions>
            <Tabs
              activeKey={activeTemplate}
              onChange={(key) => setActiveTemplate(key as TemplateKey)}
              items={TEMPLATE_KEYS.map((key) => ({
                key,
                label: templateMeta[key].label,
                children: (
                  <Space direction="vertical" size={8} style={{ width: "100%" }}>
                    <Space>
                      <Tag color={overrideFlags[key] ? "orange" : "default"}>
                        {overrideFlags[key] ? t("platformSettings.sourceOverride") : t("platformSettings.sourceDefault")}
                      </Tag>
                      <Button
                        size="small"
                        icon={<ReloadOutlined />}
                        loading={resetTemplate.isPending}
                        onClick={() => resetTemplate.mutate(RESET_KEYS[key])}
                      >
                        {templateMeta[key].resetLabel}
                      </Button>
                    </Space>
                    <Typography.Text type="secondary">{t("platformSettings.placeholderHint")}</Typography.Text>
                    <Input.TextArea
                      aria-label={templateMeta[key].label}
                      value={draft[key]}
                      onChange={(e) => setDraft((prev) => ({ ...prev, [key]: e.target.value }))}
                      autoSize={{ minRows: 16, maxRows: 30 }}
                      spellCheck={false}
                    />
                  </Space>
                ),
              }))}
            />
            <Space wrap style={{ marginTop: 12 }}>
              <Button
                type="primary"
                icon={<SaveOutlined />}
                loading={updateTemplates.isPending}
                onClick={() => updateTemplates.mutate()}
              >
                {t("platformSettings.save")}
              </Button>
              <Button
                icon={<ReloadOutlined />}
                loading={resetTemplate.isPending}
                onClick={() => resetTemplate.mutate("")}
              >
                {t("platformSettings.resetAll")}
              </Button>
            </Space>
          </Card>

          <Card size="small" title={t("platformSettings.previewTitle")}>
            <Space wrap style={{ marginBottom: 12 }}>
              <Select
                style={{ minWidth: 240 }}
                placeholder={t("platformSettings.previewProjectPlaceholder")}
                value={selectedProject || undefined}
                loading={projects.isLoading}
                onChange={setSelectedProject}
                options={(projects.data?.projects ?? []).map((p) => ({ label: `${p.name || p.id} (${p.id})`, value: p.id }))}
                aria-label={t("platformSettings.previewProject")}
              />
              <Button icon={<EyeOutlined />} loading={previewTemplates.isPending} onClick={onPreview}>
                {t("platformSettings.preview")}
              </Button>
              {preview ? (
                <Typography.Text type="secondary">
                  {t("platformSettings.previewVersion")}: <span className="mono">{preview.effectiveVersion}</span>
                  {previewProjectId ? ` · ${previewProjectId}` : ""}
                </Typography.Text>
              ) : null}
            </Space>
            {preview ? (
              <Tabs
                activeKey={activePreviewFile}
                onChange={setActivePreviewFile}
                items={preview.files.map((file) => ({
                  key: file.path,
                  label: file.path,
                  children: (
                    <Space direction="vertical" size={4} style={{ width: "100%" }}>
                      {file.description ? <Typography.Text type="secondary">{file.description}</Typography.Text> : null}
                      <Input.TextArea readOnly value={file.content} autoSize={{ minRows: 16, maxRows: 30 }} />
                    </Space>
                  ),
                }))}
              />
            ) : (
              <Typography.Text type="secondary">{t("platformSettings.noPreview")}</Typography.Text>
            )}
          </Card>
        </Space>
      ) : null}
    </div>
  );
}
