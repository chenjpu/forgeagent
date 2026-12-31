import { CheckCircleOutlined, CopyOutlined, DeleteOutlined, DownloadOutlined, EditOutlined, FileTextOutlined, LinkOutlined, PlusOutlined, SearchOutlined } from "@ant-design/icons";
import { Alert, App, AutoComplete, Button, Card, Checkbox, Collapse, Form, Grid, Input, InputNumber, Modal, Select, Space, Table, Tabs, Tag, Tooltip, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { projectClient, webhookClient, workerClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery } from "../lib/filter";
import { POLL_MEDIUM_MS, POLL_SLOW_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import {
  DesignWorkflowConfigSchema,
  ImplementationWorkflowConfigSchema,
  PermissionRuleSchema,
  PRWorkflowConfigSchema,
  ProjectSchema,
  PublishConfigSchema,
  TriggersSchema,
  WorkflowConfigSchema,
  type PermissionRule,
  type Project,
} from "../gen/forgeagent/v1/project_pb";
import type { Worker } from "../gen/forgeagent/v1/runtime_pb";

interface ProjectFormValues {
  id: string;
  name?: string;
  provider?: string;
  gitea_url: string;
  repo: string;
  bot_username?: string;
  agent?: string;
  model?: string;
  workdir?: string;
  primary_worker?: string;
  standby_workers?: string[];
  tool_profile?: string;
  permissions?: string;
  publish_enabled?: boolean;
  publish_base_branch?: string;
  publish_branch_prefix?: string;
  bot_token?: string;
  webhook_secret?: string;
  paused?: boolean;
  project_guardrails_enabled?: boolean;
  project_guardrails_max_concurrent?: number;
  project_guardrails_min_interval?: string;
  project_guardrails_max_per_minute?: number;
  project_guardrails_max_per_day?: number;
  project_guardrails_max_failures?: number;
  project_guardrails_cooldown?: string;
  mention_names?: string;
  slash_commands?: string;
  labels?: string;
  label_prompts?: string;
  on_assign?: boolean;
  on_review_request?: boolean;
  on_pr_open?: boolean;
  on_pr_sync?: boolean;
  reply_without_mention?: boolean;
  workflow_enabled?: boolean;
  workflow_participants_only?: boolean;
  workflow_semantic_intent_enabled?: boolean;
  workflow_design_in_progress_label?: string;
  workflow_design_review_label?: string;
  workflow_design_approved_label?: string;
  workflow_design_placeholder?: string;
  workflow_design_prompt?: string;
  workflow_design_review_prompt?: string;
  workflow_design_start_commands?: string[];
  workflow_design_confirm_commands?: string[];
  workflow_implementation_enabled?: boolean;
  workflow_implementation_claim_label?: string;
  workflow_implementation_prompt?: string;
  workflow_pr_review_label?: string;
  workflow_pr_auto_merge?: boolean;
  workflow_pr_auto_merge_delay?: string;
  workflow_pr_merge_method?: string;
  workflow_pr_skip_checks?: boolean;
  workflow_pr_cleanup?: boolean;
  workflow_pr_label_new_pr?: boolean;
  workflow_pr_default_assignees?: string[];
  workflow_pr_default_reviewers?: string[];
  workflow_pr_high_risk_paths?: string[];
  workflow_pr_merge_commands?: string[];
  workflow_pr_prompt?: string;
  workflow_pr_post_merge_prompt?: string;
}

function splitList(value?: string): string[] {
  return (value ?? "")
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);
}

function cleanList(values?: string[]): string[] {
  return (values ?? []).map((v) => v.trim()).filter(Boolean);
}

function parsePrompts(value?: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const line of (value ?? "").split("\n")) {
    const i = line.indexOf("=");
    if (i <= 0) continue;
    const k = line.slice(0, i).trim();
    const v = line.slice(i + 1).trim();
    if (k && v) out[k] = v;
  }
  return out;
}

function formatPrompts(map?: Record<string, string>): string {
  return Object.entries(map ?? {})
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}

function parsePermissions(value?: string): PermissionRule[] {
  const out: PermissionRule[] = [];
  for (const raw of (value ?? "").split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const parts = line.split(/\s+/);
    if (parts.length < 3) throw new Error("invalid permission rule");
    const action = parts[0];
    const effect = parts[parts.length - 1].toLowerCase();
    const resource = parts.slice(1, -1).join(" ");
    if ((effect !== "allow" && effect !== "deny") || !action || !resource) {
      throw new Error("invalid permission rule");
    }
    out.push(create(PermissionRuleSchema, { action, resource, effect }));
  }
  return out;
}

function formatPermissions(rules?: PermissionRule[]): string {
  return (rules ?? []).map((r) => `${r.action} ${r.resource} ${r.effect}`).join("\n");
}

const defaultProjectGuardrails = {
  maxConcurrentTurns: 2,
  minTriggerInterval: "30s",
  maxTriggersPerMinute: 30,
  maxTriggersPerDay: 500,
  maxConsecutiveFailures: 5,
  cooldown: "10m",
};

// Recommended workflow defaults mirrored from settings.NormalizeWorkflowConfig.
const defaultWorkflow = {
  designInProgressLabel: "status/design-in-progress",
  designReviewLabel: "status/needs-design-review",
  designApprovedLabel: "status/design-approved",
  designStartCommands: ["start-design", "design-start", "/design", "进入设计", "开始设计", "启动设计"],
  designConfirmCommands: [
    "design-approved",
    "lgtm",
    "确定，进入开发",
    "确定，进入研发",
    "已确定，进入开发",
  ],
  implementationClaimLabel: "status/in-progress",
  prReviewLabel: "status/needs-human-review",
  prAutoMergeDelay: "5m",
  prMergeMethod: "squash",
  prHighRiskPaths: ["internal/auth/", "internal/scope/", "migrations/", "internal/storage/", "internal/export/", "proto/"],
  prMergeCommands: ["lgtm", "可合并", "可以合并", "/merge", "approve"],
};

function projectGuardrailsFromValues(values: ProjectFormValues) {
  if (!values.project_guardrails_enabled) return undefined;
  return {
    disable: false,
    maxConcurrentTurns: values.project_guardrails_max_concurrent ?? defaultProjectGuardrails.maxConcurrentTurns,
    minTriggerInterval: (values.project_guardrails_min_interval ?? defaultProjectGuardrails.minTriggerInterval).trim(),
    maxTriggersPerMinute: values.project_guardrails_max_per_minute ?? defaultProjectGuardrails.maxTriggersPerMinute,
    maxTriggersPerDay: values.project_guardrails_max_per_day ?? defaultProjectGuardrails.maxTriggersPerDay,
    maxConsecutiveFailures: values.project_guardrails_max_failures ?? defaultProjectGuardrails.maxConsecutiveFailures,
    cooldown: (values.project_guardrails_cooldown ?? defaultProjectGuardrails.cooldown).trim(),
  };
}

export function ProjectsPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<ProjectFormValues>();
  const [formOpen, setFormOpen] = useState(false);
  const [editId, setEditId] = useState<string | null>(null);
  const [formTab, setFormTab] = useState("basic");
  const [query, setQuery] = useState("");
  const [kitProjectId, setKitProjectId] = useState<string | null>(null);
  const [kitTab, setKitTab] = useState("onboarding");
  const formSteps = ["basic", "credentials", "tools", "guardrails", "triggers", "workflow"];
  const formStepIndex = Math.max(0, formSteps.indexOf(formTab));
  const workflowEnabled = Form.useWatch("workflow_enabled", form);
  const workflowPRAutoMerge = Form.useWatch("workflow_pr_auto_merge", form);
  const workflowPRSkipChecks = Form.useWatch("workflow_pr_skip_checks", form);
  const primaryWorkerValue = Form.useWatch("primary_worker", form);
  const screens = Grid.useBreakpoint();
  const modalTabPosition = screens.md ? "left" : "top";
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canAdmin = role === "owner" || role === "admin";
  const canOperator = canAdmin || role === "operator";
  const canOwner = role === "owner";

  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => projectClient.listProjects({}),
    ...pollQuery(POLL_SLOW_MS),
  });
  const workersQuery = useQuery({
    queryKey: ["workers"],
    queryFn: () => workerClient.listWorkers({}),
    ...pollQuery(POLL_MEDIUM_MS),
  });
  const workflowKit = useQuery({
    queryKey: ["workflow-kit", kitProjectId],
    queryFn: () => projectClient.getWorkflowKit({ projectId: kitProjectId ?? "" }),
    enabled: Boolean(kitProjectId),
    staleTime: 0,
    retry: false,
  });
  const onboarding = useQuery({
    queryKey: ["project-onboarding", kitProjectId],
    queryFn: () => projectClient.getProjectOnboarding({ projectId: kitProjectId ?? "" }),
    enabled: Boolean(kitProjectId),
    staleTime: 0,
    retry: false,
  });
  const createMissingLabels = useMutation({
    mutationFn: (projectId: string) => projectClient.createMissingProjectLabels({ projectId }),
    onSuccess: async (res) => {
      message.success(
        t("projects.onboardingLabelsCreated", {
          created: res.created?.length ?? 0,
          existing: res.existing?.length ?? 0,
          failed: res.failed?.length ?? 0,
        }),
      );
      await queryClient.invalidateQueries({ queryKey: ["project-onboarding", kitProjectId] });
      await queryClient.invalidateQueries({ queryKey: ["workflow-kit", kitProjectId] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });
  const startOnboarding = useMutation({
    mutationFn: (projectId: string) => projectClient.startProjectOnboarding({ projectId }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["project-onboarding", kitProjectId] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });
  const syncWorkflowGuide = useMutation({
    mutationFn: (projectId: string) => projectClient.syncWorkflowGuideIssue({ projectId }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["project-onboarding", kitProjectId] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });
  const onboardingLabels = onboarding.data?.labels ?? [];
  const onboardingMissing = onboardingLabels.filter((label) => !label.present);
  const workerData = workersQuery.data;
  const workerRows = useMemo(() => workerData?.workers ?? [], [workerData]);
  const workerOptions = useMemo(
    () =>
      [...workerRows]
        .sort((a, b) => a.workerId.localeCompare(b.workerId))
        .map((w) => {
          const incompatible = w.versionStatus === "unsupported" || !w.compatible;
          const status = w.disabled
            ? t("overview.manuallyOffline")
            : w.online
              ? t("overview.online")
              : t("overview.offline");
          const versionSuffix = incompatible
            ? ` · ${t("overview.versionUnsupportedTag")}`
            : w.versionStatus === "outdated"
              ? ` · ${t("overview.versionOutdatedTag")}`
              : "";
          return {
            value: w.workerId,
            label: `${w.workerId}${w.name ? ` · ${w.name}` : ""}${w.hostname ? ` · ${w.hostname}` : ""} · ${status}${versionSuffix}`,
          };
        }),
    [t, workerRows],
  );
  const standbyWorkerOptions = useMemo(
    () => workerOptions.filter((o) => o.value !== (primaryWorkerValue ?? "").trim()),
    [primaryWorkerValue, workerOptions],
  );
  const projectRows = useMemo(() => projects.data?.projects ?? [], [projects.data?.projects]);
  const projectLeases = useMemo(() => {
    const map = new Map<string, { workerId: string; active: boolean; expiresAt: string }>();
    for (const lease of workerData?.projectLeases ?? []) {
      map.set(lease.projectId, { workerId: lease.workerId, active: lease.active, expiresAt: lease.expiresAt });
    }
    return map;
  }, [workerData]);
  const releaseLease = useMutation({
    mutationFn: (id: string) => workerClient.releaseProjectLease({ projectId: id }),
    onSuccess: async (_res, id) => {
      message.success(t("projects.releaseLeaseDone", { id }));
      await queryClient.invalidateQueries({ queryKey: ["workers"] });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });
  const projectWorkers = useMemo(() => {
    const map = new Map<string, Worker[]>();
    const settings = workerData?.settings ?? {};
    for (const project of projectRows) {
      map.set(
        project.id,
        workerRows.filter((worker) => {
          const ws = settings[worker.workerId];
          if (ws) {
            const projects = ws.projects ?? [];
            return projects.length === 0 || projects.includes(project.id);
          }
          return (worker.projects ?? []).includes(project.id);
        }),
      );
    }
    return map;
  }, [projectRows, workerData, workerRows]);
  const filteredProjects = useMemo(
    () =>
      projectRows.filter((p) =>
        matchesQuery(
          query,
          p.id,
          p.name,
          p.repo,
          p.giteaUrl,
          p.botUsername,
          p.agent,
          p.model,
          ...(p.triggers?.mentionNames ?? []),
          ...(p.triggers?.slashCommands ?? []),
          ...(p.triggers?.labels ?? []),
        ),
      ),
    [projectRows, query],
  );
  const hasFilters = Boolean(query.trim());

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ["projects"] });
    await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
  };

  const putProject = useMutation({
    mutationFn: (project: Project) => projectClient.putProject({ project }),
    onSuccess: async (res) => {
      message.success(t("projects.saved", { id: res.project?.id ?? "", revision: res.revision }));
      setFormOpen(false);
      setEditId(null);
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const deleteProject = useMutation({
    mutationFn: (id: string) => projectClient.deleteProject({ id, purge: true }),
    onSuccess: async (res) => {
      const extra = res.purgeError
        ? res.purgeError
        : res.purgedKeys > 0
          ? t("projects.purged", { count: res.purgedKeys })
          : "";
      message.success(`${t("projects.deleted", { id: res.deleted })}${extra ? ` · ${extra}` : ""}`);
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const checkBot = useMutation({
    mutationFn: (id: string) => projectClient.checkBot({ id }),
    onSuccess: (res) => {
      const text = t("projects.botResult", {
        login: res.login || "-",
        source: res.source,
        matches: res.matches ? "true" : "false",
        mention: res.mention || "-",
      });
      if (res.matches) message.success(text);
      else message.warning(text);
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const getWebhook = useMutation({
    mutationFn: (id: string) => webhookClient.getWebhook({ id }),
    onSuccess: (res) => {
      if (res.configured) message.success(t("projects.webhookConfigured", { count: res.hooks.length }));
      else message.warning(t("projects.webhookMissing", { url: res.webhookUrl }));
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const registerWebhook = useMutation({
    mutationFn: (id: string) => webhookClient.registerWebhook({ id }),
    onSuccess: (res) => {
      message.success(
        t("projects.webhookRegistered", {
          action: res.action,
          id: res.hook?.id ?? 0,
          url: res.webhookUrl,
        }),
      );
      void invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  useEffect(() => {
    if (!formOpen) return;
    const p = editId ? projects.data?.projects.find((item) => item.id === editId) : undefined;
    form.setFieldsValue({
      id: p?.id ?? "",
      name: p?.name ?? "",
      provider: p?.provider || "gitea",
      gitea_url: p?.giteaUrl ?? "",
      repo: p?.repo ?? "",
      bot_username: p?.botUsername ?? "",
      agent: p?.agent ?? "",
      model: p?.model ?? "",
      workdir: p?.workdir ?? "",
      primary_worker: p?.primaryWorker ?? "",
      standby_workers: [...(p?.standbyWorkers ?? [])],
      tool_profile: p?.toolProfile ?? "",
      permissions: formatPermissions(p?.permissions),
      publish_enabled: p?.publish?.enabled ?? false,
      publish_base_branch: p?.publish?.baseBranch ?? "",
      publish_branch_prefix: p?.publish?.branchPrefix ?? "",
      bot_token: "",
      webhook_secret: "",
      paused: p?.paused ?? false,
      project_guardrails_enabled: Boolean(p?.guardrails && !p.guardrails.disable),
      project_guardrails_max_concurrent:
        p?.guardrails?.maxConcurrentTurns || defaultProjectGuardrails.maxConcurrentTurns,
      project_guardrails_min_interval:
        p?.guardrails?.minTriggerInterval || defaultProjectGuardrails.minTriggerInterval,
      project_guardrails_max_per_minute:
        p?.guardrails?.maxTriggersPerMinute || defaultProjectGuardrails.maxTriggersPerMinute,
      project_guardrails_max_per_day:
        p?.guardrails?.maxTriggersPerDay || defaultProjectGuardrails.maxTriggersPerDay,
      project_guardrails_max_failures:
        p?.guardrails?.maxConsecutiveFailures || defaultProjectGuardrails.maxConsecutiveFailures,
      project_guardrails_cooldown: p?.guardrails?.cooldown || defaultProjectGuardrails.cooldown,
      mention_names: (p?.triggers?.mentionNames ?? []).join(", "),
      slash_commands: (p?.triggers?.slashCommands ?? []).join(", "),
      labels: (p?.triggers?.labels ?? []).join(", "),
      label_prompts: formatPrompts(p?.triggers?.labelPrompts),
      on_assign: p?.triggers?.onAssign ?? false,
      on_review_request: p?.triggers?.onReviewRequest ?? false,
      on_pr_open: p?.triggers?.onPrOpen ?? false,
      on_pr_sync: p?.triggers?.onPrSync ?? false,
      reply_without_mention: p?.triggers?.replyWithoutMention ?? false,
      workflow_enabled: p?.workflow?.enabled ?? false,
      workflow_participants_only: p?.workflow?.participantsOnly ?? false,
      workflow_semantic_intent_enabled: p?.workflow?.semanticIntentEnabled ?? false,
      workflow_design_in_progress_label:
        p?.workflow?.design?.inProgressLabel || defaultWorkflow.designInProgressLabel,
      workflow_design_review_label: p?.workflow?.design?.reviewLabel || defaultWorkflow.designReviewLabel,
      workflow_design_approved_label: p?.workflow?.design?.approvedLabel || defaultWorkflow.designApprovedLabel,
      workflow_design_start_commands:
        p?.workflow?.design?.startCommands?.length
          ? [...p.workflow.design.startCommands]
          : [...defaultWorkflow.designStartCommands],
      workflow_design_confirm_commands:
        p?.workflow?.design?.confirmCommands?.length
          ? [...p.workflow.design.confirmCommands]
          : [...defaultWorkflow.designConfirmCommands],
      workflow_design_placeholder: p?.workflow?.design?.placeholderText ?? "",
      workflow_design_prompt: p?.workflow?.design?.prompt ?? "",
      workflow_design_review_prompt: p?.workflow?.design?.reviewPrompt ?? "",
      workflow_implementation_enabled: p?.workflow?.implementation?.enabled ?? false,
      workflow_implementation_claim_label:
        p?.workflow?.implementation?.claimLabel || defaultWorkflow.implementationClaimLabel,
      workflow_implementation_prompt: p?.workflow?.implementation?.prompt ?? "",
      workflow_pr_review_label: p?.workflow?.pr?.reviewLabel || defaultWorkflow.prReviewLabel,
      workflow_pr_auto_merge: p?.workflow?.pr?.autoMerge ?? false,
      workflow_pr_auto_merge_delay: p?.workflow?.pr?.autoMergeDelay || defaultWorkflow.prAutoMergeDelay,
      workflow_pr_merge_method: p?.workflow?.pr?.mergeMethod || defaultWorkflow.prMergeMethod,
      workflow_pr_skip_checks: p?.workflow?.pr?.skipChecks ?? false,
      workflow_pr_cleanup: p?.workflow?.pr?.cleanup ?? false,
      workflow_pr_label_new_pr: p?.workflow?.pr?.labelNewPr ?? false,
      workflow_pr_default_assignees: p?.workflow?.pr?.defaultAssignees ?? [],
      workflow_pr_default_reviewers: p?.workflow?.pr?.defaultReviewers ?? [],
      workflow_pr_high_risk_paths:
        p?.workflow?.pr?.highRiskPaths?.length ? [...p.workflow.pr.highRiskPaths] : [...defaultWorkflow.prHighRiskPaths],
      workflow_pr_merge_commands:
        p?.workflow?.pr?.mergeCommands?.length ? [...p.workflow.pr.mergeCommands] : [...defaultWorkflow.prMergeCommands],
      workflow_pr_prompt: p?.workflow?.pr?.prompt ?? "",
      workflow_pr_post_merge_prompt: p?.workflow?.pr?.postMergePrompt ?? "",
    });
  }, [formOpen, editId, projects.data, form]);

  const openCreate = () => {
    setEditId(null);
    setFormTab("basic");
    setFormOpen(true);
  };

  const openEdit = (id: string) => {
    setEditId(id);
    setFormTab("basic");
    setFormOpen(true);
  };

  const closeForm = () => {
    setFormOpen(false);
    setEditId(null);
  };

  const handleNext = async () => {
    const stepFields: Record<string, (keyof ProjectFormValues)[]> = {
      basic: ["id", "gitea_url", "repo"],
      credentials: ["webhook_secret"],
      tools: [],
      guardrails: [],
      triggers: [],
      workflow: [],
    };
    try {
      await form.validateFields(stepFields[formTab] ?? []);
    } catch {
      return;
    }
    if (formStepIndex < formSteps.length - 1) setFormTab(formSteps[formStepIndex + 1]);
  };

  const handleSave = async () => {
    let values: ProjectFormValues;
    try {
      values = await form.validateFields();
    } catch (err) {
      const first = (err as { errorFields?: { name: (string | number)[] }[] })?.errorFields?.[0]?.name?.[0];
      if (typeof first === "string") {
        if (["id", "name", "gitea_url", "repo", "bot_username", "agent", "model", "workdir", "primary_worker", "standby_workers"].includes(first)) {
          setFormTab("basic");
        } else if (["bot_token", "webhook_secret"].includes(first)) {
          setFormTab("credentials");
        } else if (["tool_profile", "permissions", "publish_enabled", "publish_base_branch", "publish_branch_prefix"].includes(first)) {
          setFormTab("tools");
        } else if (first === "paused" || first.startsWith("project_guardrails")) {
          setFormTab("guardrails");
        } else if (String(first).startsWith("workflow_")) {
          setFormTab("workflow");
        } else {
          setFormTab("triggers");
        }
      }
      return;
    }
    let permissions: PermissionRule[];
    try {
      permissions = parsePermissions(values.permissions);
    } catch {
      setFormTab("tools");
      message.error(t("projects.permissionsInvalid"));
      return;
    }
    const triggers = create(TriggersSchema, {
      mentionNames: splitList(values.mention_names),
      slashCommands: splitList(values.slash_commands),
      labels: splitList(values.labels),
      labelPrompts: parsePrompts(values.label_prompts),
      onAssign: Boolean(values.on_assign),
      onReviewRequest: Boolean(values.on_review_request),
      onPrOpen: Boolean(values.on_pr_open),
      onPrSync: Boolean(values.on_pr_sync),
      replyWithoutMention: Boolean(values.reply_without_mention),
    });
    const project = create(ProjectSchema, {
      id: values.id.trim(),
      name: (values.name ?? "").trim(),
      provider: (values.provider ?? "gitea").trim() || "gitea",
      giteaUrl: values.gitea_url.trim(),
      repo: values.repo.trim(),
      botUsername: (values.bot_username ?? "").trim(),
      agent: (values.agent ?? "").trim(),
      model: (values.model ?? "").trim(),
      workdir: (values.workdir ?? "").trim(),
      primaryWorker: (values.primary_worker ?? "").trim(),
      standbyWorkers: cleanList(values.standby_workers),
      toolProfile: (values.tool_profile ?? "").trim(),
      permissions,
      publish: create(PublishConfigSchema, {
        enabled: Boolean(values.publish_enabled),
        baseBranch: (values.publish_base_branch ?? "").trim(),
        branchPrefix: (values.publish_branch_prefix ?? "").trim(),
      }),
      workflow: values.workflow_enabled
        ? create(WorkflowConfigSchema, {
            enabled: true,
            participantsOnly: Boolean(values.workflow_participants_only),
            semanticIntentEnabled: Boolean(values.workflow_semantic_intent_enabled),
            design: create(DesignWorkflowConfigSchema, {
              inProgressLabel: (values.workflow_design_in_progress_label ?? "").trim(),
              reviewLabel: (values.workflow_design_review_label ?? "").trim(),
              approvedLabel: (values.workflow_design_approved_label ?? "").trim(),
              placeholderText: (values.workflow_design_placeholder ?? "").trim(),
              startCommands: cleanList(values.workflow_design_start_commands),
              confirmCommands: cleanList(values.workflow_design_confirm_commands),
              prompt: (values.workflow_design_prompt ?? "").trim(),
              reviewPrompt: (values.workflow_design_review_prompt ?? "").trim(),
            }),
            implementation: create(ImplementationWorkflowConfigSchema, {
              enabled: Boolean(values.workflow_implementation_enabled),
              claimLabel: (values.workflow_implementation_claim_label ?? "").trim(),
              prompt: (values.workflow_implementation_prompt ?? "").trim(),
            }),
            pr: create(PRWorkflowConfigSchema, {
              reviewLabel: (values.workflow_pr_review_label ?? "").trim(),
              autoMerge: Boolean(values.workflow_pr_auto_merge),
              autoMergeDelay: (values.workflow_pr_auto_merge_delay ?? "").trim(),
              mergeMethod: (values.workflow_pr_merge_method ?? "squash").trim() || "squash",
              skipChecks: Boolean(values.workflow_pr_skip_checks),
              cleanup: Boolean(values.workflow_pr_cleanup),
              labelNewPr: Boolean(values.workflow_pr_label_new_pr),
              defaultAssignees: cleanList(values.workflow_pr_default_assignees),
              defaultReviewers: cleanList(values.workflow_pr_default_reviewers),
              highRiskPaths: cleanList(values.workflow_pr_high_risk_paths),
              mergeCommands: cleanList(values.workflow_pr_merge_commands),
              prompt: (values.workflow_pr_prompt ?? "").trim(),
              postMergePrompt: (values.workflow_pr_post_merge_prompt ?? "").trim(),
            }),
          })
        : undefined,
      botToken: (values.bot_token ?? "").trim(),
      webhookSecret: (values.webhook_secret ?? "").trim(),
      paused: Boolean(values.paused),
      guardrails: projectGuardrailsFromValues(values),
      triggers,
    });
    await putProject.mutateAsync(project);
  };

  const confirmDelete = (id: string) => {
    modal.confirm({
      title: t("projects.deleteConfirm", { id }),
      content: t("projects.purgeState"),
      okButtonProps: { danger: true },
      onOk: () => deleteProject.mutateAsync(id),
    });
  };

  const openWorkflowKit = (id: string) => {
    setKitProjectId(id);
    setKitTab("onboarding");
    startOnboarding.reset();
    setKitTab("labels");
  };
  const copyKitContent = async (content: string) => {
    try {
      await navigator.clipboard.writeText(content);
      message.success(t("projects.workflowKitCopied"));
    } catch {
      message.error(t("projects.workflowKitCopyFailed"));
    }
  };
  const downloadKitFile = (path: string, content: string) => {
    const blob = new Blob([content], { type: "text/plain;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = path.split("/").pop() || "forgeagent-workflow.txt";
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
    URL.revokeObjectURL(url);
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("projects.title")}</h2>
          <p className="page-subtitle">{t("projects.subtitle")}</p>
        </div>
        <Space align="center" size={12} className="page-header-actions">
          <AutoRefresh
            intervalMs={POLL_SLOW_MS}
            updatedAt={Math.max(projects.dataUpdatedAt, workersQuery.dataUpdatedAt)}
            loading={projects.isFetching || workersQuery.isFetching}
            onRefresh={() => Promise.all([projects.refetch(), workersQuery.refetch()])}
          />
          <Button type="primary" icon={<PlusOutlined />} disabled={!canAdmin} onClick={openCreate}>
            {t("projects.newProject")}
          </Button>
        </Space>
      </div>

      <Card>
        <AsyncView
          query={projects}
          isEmpty={(d) => d.projects.length === 0}
          emptyTitle={t("projects.emptyTitle")}
          emptyDescription={t("projects.emptyHint")}
          emptyAction={
            <Button type="primary" icon={<PlusOutlined />} disabled={!canAdmin} onClick={openCreate}>
              {t("projects.newProject")}
            </Button>
          }
          onRetry={() => void projects.refetch()}
          retrying={projects.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("projects.searchPlaceholder")}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                <Button onClick={() => setQuery("")} disabled={!hasFilters}>
                  {t("common.clearFilters")}
                </Button>
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filteredProjects.length })}
                </Typography.Text>
              </Space>
              <Table<Project>
                rowKey="id"
                size="middle"
                pagination={false}
                locale={{ emptyText: hasFilters ? t("projects.emptyFiltered") : t("common.empty") }}
                dataSource={filteredProjects}
                scroll={{ x: 1490 }}
              columns={[
                {
                  title: t("projects.project"),
                  dataIndex: "id",
                  render: (_: string, p) => (
                    <div>
                      <Space size={6}>
                        <Typography.Text strong>{p.id}</Typography.Text>
                        {p.paused ? <Tag color="warning">{t("projects.pausedTag")}</Tag> : null}
                      </Space>
                      <div style={{ color: "rgba(0,0,0,.45)" }}>{p.name || "-"}</div>
                    </div>
                  ),
                },
                {
                  title: t("projects.repo"),
                  dataIndex: "repo",
                  render: (_: string, p) => (
                    <div>
                      <Space size={6} wrap align="center">
                        <Typography.Text code>{p.repo}</Typography.Text>
                        <Tag
                          color={p.webhookSecretSet ? "success" : "error"}
                          style={{ marginInlineEnd: 0 }}
                        >
                          {p.webhookSecretSet ? t("projects.secretSet") : t("projects.noSecret")}
                        </Tag>
                      </Space>
                      <div style={{ color: "rgba(0,0,0,.45)", fontSize: 12 }}>{p.giteaUrl}</div>
                    </div>
                  ),
                },
                {
                  title: t("projects.bot"),
                  render: (_: unknown, p) => (
                    <div>
                      {p.botUsername ? <Typography.Text code>@{p.botUsername}</Typography.Text> : "-"}
                      <div style={{ marginTop: 4 }}>
                        <Tag
                          color={p.botTokenSet ? "success" : "default"}
                          title={p.botTokenSet ? undefined : t("projects.botUsesOperator")}
                        >
                          {p.botTokenSet ? t("projects.botTokenSet") : t("projects.noBotToken")}
                        </Tag>
                      </div>
                    </div>
                  ),
                },
                {
                  title: t("projects.workers"),
                  key: "workers",
                  width: 240,
                  render: (_: unknown, p) => {
                    const assigned = projectWorkers.get(p.id) ?? [];
                    const lease = projectLeases.get(p.id);
                    const activeLease = lease?.active ? lease : undefined;
                    const canClaimPrimary = Boolean(
                      activeLease && p.primaryWorker && activeLease.workerId !== p.primaryWorker && canOperator,
                    );
                    return (
                      <Space size={[4, 4]} wrap>
                        {assigned.length === 0 ? (
                          <Tag color="error">{t("projects.noWorker")}</Tag>
                        ) : (
                          assigned.map((w) => {
                            const incompatible = w.versionStatus === "unsupported" || !w.compatible;
                            const status = w.disabled
                              ? t("overview.manuallyOffline")
                              : w.online
                                ? t("overview.online")
                                : t("overview.offline");
                            const versionSuffix = incompatible
                              ? ` · ${t("overview.versionUnsupportedTag")}`
                              : w.versionStatus === "outdated"
                                ? ` · ${t("overview.versionOutdatedTag")}`
                                : "";
                            const isPrimary = Boolean(p.primaryWorker && p.primaryWorker === w.workerId);
                            return (
                              <Tooltip
                                key={w.workerId}
                                title={`${w.name || w.workerId} · ${status}${versionSuffix}${isPrimary ? ` · ${t("projects.primaryRole")}` : ""}${w.hostname ? ` · ${w.hostname}` : ""}${w.versionWarning ? ` · ${w.versionWarning}` : ""}`}
                              >
                                <Tag color={incompatible ? "error" : w.disabled ? "default" : w.online ? "success" : "warning"}>
                                  {isPrimary ? `${w.workerId} ★` : w.workerId}
                                </Tag>
                              </Tooltip>
                            );
                          })
                        )}
                        {activeLease ? (
                          <Tooltip title={activeLease.expiresAt}>
                            <Tag color="processing">
                              {t("projects.activeLeaseOwner", { worker: activeLease.workerId })}
                            </Tag>
                          </Tooltip>
                        ) : null}
                        {canClaimPrimary ? (
                          <Button
                            size="small"
                            loading={releaseLease.isPending}
                            onClick={() => {
                              modal.confirm({
                                title: t("projects.releaseLease"),
                                content: t("projects.releaseLeaseConfirm", { id: p.id }),
                                onOk: () => releaseLease.mutateAsync(p.id),
                              });
                            }}
                          >
                            {t("projects.releaseLease")}
                          </Button>
                        ) : null}
                      </Space>
                    );
                  },
                },
                {
                  title: t("projects.rules"),
                  render: (_: unknown, p) => {
                    const tr = p.triggers;
                    const names = [
                      ...(tr?.mentionNames ?? []).map((v) => v),
                      ...(tr?.slashCommands ?? []).map((v) => v),
                      ...(tr?.labels ?? []).map((v) => `label:${v}`),
                    ];
                    return (
                      <Space size={[4, 4]} wrap>
                        {names.length ? names.map((n) => <Tag key={n}>{n}</Tag>) : "-"}
                      </Space>
                    );
                  },
                },
                {
                  title: t("common.actions"),
                  fixed: "right",
                  width: 430,
                  render: (_: unknown, p) => (
                    <Space size={[4, 4]} wrap>
                      <Button size="small" icon={<EditOutlined />} disabled={!canAdmin} onClick={() => openEdit(p.id)}>
                        {t("common.edit")}
                      </Button>
                      <Button size="small" icon={<FileTextOutlined />} onClick={() => openWorkflowKit(p.id)}>
                        {t("projects.workflowKit")}
                      </Button>
                      <Button
                        size="small"
                        icon={<CheckCircleOutlined />}
                        disabled={!canOperator}
                        loading={checkBot.isPending}
                        onClick={() => checkBot.mutate(p.id)}
                      >
                        {t("projects.checkBot")}
                      </Button>
                      <Button
                        size="small"
                        loading={getWebhook.isPending}
                        onClick={() => getWebhook.mutate(p.id)}
                      >
                        {t("projects.checkHook")}
                      </Button>
                      <Button
                        size="small"
                        icon={<LinkOutlined />}
                        disabled={!canAdmin}
                        loading={registerWebhook.isPending}
                        onClick={() => registerWebhook.mutate(p.id)}
                      >
                        {t("projects.registerHook")}
                      </Button>
                      <Button
                        size="small"
                        danger
                        icon={<DeleteOutlined />}
                        disabled={!canOwner}
                        loading={deleteProject.isPending}
                        onClick={() => confirmDelete(p.id)}
                      >
                        {t("common.delete")}
                      </Button>
                    </Space>
                  ),
                },
                ]}
              />
            </>
          )}
        </AsyncView>
      </Card>

      <Modal
        open={formOpen}
        title={editId ? t("projects.editProject") : t("projects.newProject")}
        width={980}
        onCancel={closeForm}
        destroyOnHidden
        footer={[
          <Button key="cancel" onClick={closeForm}>
            {t("common.cancel")}
          </Button>,
          formStepIndex > 0 ? (
            <Button key="prev" onClick={() => setFormTab(formSteps[formStepIndex - 1])}>
              {t("projects.prevStep")}
            </Button>
          ) : null,
          formStepIndex < formSteps.length - 1 ? (
            <Button key="next" type="primary" onClick={() => void handleNext()}>
              {t("projects.nextStep")}
            </Button>
          ) : (
            <Button key="save" type="primary" loading={putProject.isPending} onClick={() => void handleSave()}>
              {t("common.save")}
            </Button>
          ),
        ]}
      >
        <Form form={form} layout="vertical" requiredMark={false}>
          <Tabs
            tabPosition={modalTabPosition}
            activeKey={formTab}
            onChange={setFormTab}
            items={[
              {
                key: "basic",
                label: t("projects.formTabs.basic"),
                forceRender: true,
                children: (
                  <>
                    <Form.Item label={t("projects.id")} name="id" rules={[{ required: true, message: t("projects.requiredId") }]}>
                      <Input disabled={Boolean(editId)} placeholder={t("projects.idPlaceholder")} />
                    </Form.Item>
                    <Form.Item label={t("projects.name")} name="name">
                      <Input />
                    </Form.Item>
                    <Form.Item label={t("projects.provider")} name="provider" extra={t("projects.providerHint")}>
                      <Select options={[{ value: "gitea", label: t("projects.providerGitea") }]} />
                    </Form.Item>
                    <Form.Item
                      label={t("projects.giteaUrl")}
                      name="gitea_url"
                      rules={[{ required: true, message: t("projects.requiredGiteaUrl") }]}
                    >
                      <Input placeholder="https://git.example.com" />
                    </Form.Item>
                    <Form.Item label={t("projects.repo")} name="repo" rules={[{ required: true, message: t("projects.requiredRepo") }]}>
                      <Input placeholder={t("projects.repoPlaceholder")} />
                    </Form.Item>
                    <Space style={{ width: "100%" }} size={16} align="start" wrap>
                      <Form.Item label={t("projects.botUsername")} name="bot_username" style={{ width: 360 }}>
                        <Input placeholder={t("projects.botUsernamePlaceholder")} />
                      </Form.Item>
                      <Form.Item label={t("projects.agent")} name="agent" style={{ width: 360 }}>
                        <Input placeholder={t("projects.agentPlaceholder")} />
                      </Form.Item>
                    </Space>
                    <Form.Item label={t("projects.model")} name="model" extra={t("projects.modelHint")}>
                      <Input placeholder={t("projects.modelPlaceholder")} />
                    </Form.Item>
                    <Form.Item label={t("projects.workdir")} name="workdir">
                      <Input placeholder={t("projects.workdirPlaceholder")} />
                    </Form.Item>
                    <Space style={{ width: "100%" }} size={16} align="start" wrap>
                      <Form.Item
                        label={t("projects.primaryWorker")}
                        name="primary_worker"
                        extra={t("projects.primaryWorkerHint")}
                        style={{ width: 360 }}
                      >
                        <AutoComplete
                          options={workerOptions}
                          placeholder={t("projects.primaryWorkerPlaceholder")}
                          filterOption={(input, option) =>
                            String(option?.value ?? "").toLowerCase().includes(input.toLowerCase()) ||
                            String(option?.label ?? "").toLowerCase().includes(input.toLowerCase())
                          }
                          allowClear
                        />
                      </Form.Item>
                      <Form.Item
                        label={t("projects.standbyWorkers")}
                        name="standby_workers"
                        extra={t("projects.standbyWorkersHint")}
                        style={{ width: 360 }}
                      >
                        <Select
                          mode="tags"
                          options={standbyWorkerOptions}
                          showSearch
                          optionFilterProp="label"
                          tokenSeparators={[",", " "]}
                          placeholder={t("projects.standbyWorkersPlaceholder")}
                          allowClear
                        />
                      </Form.Item>
                    </Space>
                  </>
                ),
              },
              {
                key: "credentials",
                label: t("projects.formTabs.credentials"),
                forceRender: true,
                children: (
                  <>
                    <Typography.Paragraph type="secondary" style={{ fontSize: 12 }}>
                      {t("projects.secretsHint")}
                    </Typography.Paragraph>
                    <Form.Item label={t("projects.botToken")} name="bot_token">
                      <Input.Password autoComplete="new-password" placeholder={t("projects.botTokenPlaceholder")} />
                    </Form.Item>
                    <Form.Item
                      label={t("projects.webhookSecret")}
                      name="webhook_secret"
                      rules={editId ? [] : [{ required: true, message: t("projects.requiredWebhookSecret") }]}
                    >
                      <Input.Password autoComplete="new-password" placeholder={t("projects.webhookSecretPlaceholder")} />
                    </Form.Item>
                  </>
                ),
              },
              {
                key: "tools",
                label: t("projects.formTabs.tools"),
                forceRender: true,
                children: (
                  <>
                    <Form.Item label={t("projects.toolProfile")} name="tool_profile" extra={t("projects.toolProfileHint")}>
                      <Select
                        options={[
                          { value: "", label: t("projects.toolProfileInherit") },
                          { value: "deny_all", label: t("projects.toolProfileDenyAll") },
                          { value: "read_only", label: t("projects.toolProfileReadOnly") },
                          { value: "read_write", label: t("projects.toolProfileReadWrite") },
                          { value: "custom", label: t("projects.toolProfileCustom") },
                        ]}
                      />
                    </Form.Item>
                    <Form.Item
                      label={t("projects.permissions")}
                      name="permissions"
                      extra={t("projects.permissionsHint")}
                    >
                      <Input.TextArea rows={4} placeholder={t("projects.permissionsPlaceholder")} />
                    </Form.Item>
                    <Form.Item name="publish_enabled" valuePropName="checked" extra={t("projects.publishHint")}>
                      <Checkbox>{t("projects.publishEnabled")}</Checkbox>
                    </Form.Item>
                    <Space style={{ width: "100%" }} size={16} align="start" wrap>
                      <Form.Item label={t("projects.publishBaseBranch")} name="publish_base_branch" style={{ width: 360 }}>
                        <Input placeholder={t("projects.publishBaseBranchPlaceholder")} />
                      </Form.Item>
                      <Form.Item label={t("projects.publishBranchPrefix")} name="publish_branch_prefix" style={{ width: 360 }}>
                        <Input placeholder="forgeagent/" />
                      </Form.Item>
                    </Space>
                  </>
                ),
              },
              {
                key: "guardrails",
                label: t("projects.formTabs.guardrails"),
                forceRender: true,
                children: (
                  <>
                    <Form.Item name="paused" valuePropName="checked">
                      <Checkbox>{t("projects.paused")}</Checkbox>
                    </Form.Item>
                    <Typography.Paragraph type="secondary" style={{ fontSize: 12 }}>
                      {t("projects.pausedHint")}
                    </Typography.Paragraph>
                    <Form.Item name="project_guardrails_enabled" valuePropName="checked">
                      <Checkbox>{t("projects.projectGuardrailsEnabled")}</Checkbox>
                    </Form.Item>
                    <Typography.Paragraph type="secondary" style={{ fontSize: 12, margin: "4px 0 12px" }}>
                      {t("projects.projectGuardrailsHint")}
                    </Typography.Paragraph>
                    <Space wrap size={16} align="start">
                      <Form.Item label={t("projects.guardrailsMaxConcurrent")} name="project_guardrails_max_concurrent">
                        <InputNumber min={1} max={64} style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item label={t("projects.guardrailsMinInterval")} name="project_guardrails_min_interval">
                        <Input placeholder="30s" style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item label={t("projects.guardrailsMaxPerMinute")} name="project_guardrails_max_per_minute">
                        <InputNumber min={1} max={100000} style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item label={t("projects.guardrailsMaxPerDay")} name="project_guardrails_max_per_day">
                        <InputNumber min={1} max={10000000} style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item label={t("projects.guardrailsMaxFailures")} name="project_guardrails_max_failures">
                        <InputNumber min={1} max={1000} style={{ width: 180 }} />
                      </Form.Item>
                      <Form.Item label={t("projects.guardrailsCooldown")} name="project_guardrails_cooldown">
                        <Input placeholder="10m" style={{ width: 180 }} />
                      </Form.Item>
                    </Space>
                  </>
                ),
              },
              {
                key: "triggers",
                label: t("projects.formTabs.triggers"),
                forceRender: true,
                children: (
                  <>
                    <Form.Item label={t("projects.mentions")} name="mention_names">
                      <Input placeholder={t("projects.mentionsPlaceholder")} />
                    </Form.Item>
                    <Form.Item label={t("projects.commands")} name="slash_commands">
                      <Input placeholder={t("projects.commandsPlaceholder")} />
                    </Form.Item>
                    <Form.Item label={t("projects.labels")} name="labels">
                      <Input placeholder={t("projects.labelsPlaceholder")} />
                    </Form.Item>
                    <Form.Item
                      label={t("projects.labelPrompts")}
                      name="label_prompts"
                      extra={t("projects.labelPromptsHint")}
                    >
                      <Input.TextArea rows={3} />
                    </Form.Item>
                    <Space wrap size={16}>
                      <Form.Item name="on_assign" valuePropName="checked" style={{ marginBottom: 0 }}>
                        <Checkbox>{t("projects.onAssign")}</Checkbox>
                      </Form.Item>
                      <Form.Item name="on_review_request" valuePropName="checked" style={{ marginBottom: 0 }}>
                        <Checkbox>{t("projects.onReview")}</Checkbox>
                      </Form.Item>
                      <Form.Item name="on_pr_open" valuePropName="checked" style={{ marginBottom: 0 }}>
                        <Checkbox>{t("projects.onPROpen")}</Checkbox>
                      </Form.Item>
                      <Form.Item name="on_pr_sync" valuePropName="checked" style={{ marginBottom: 0 }}>
                        <Checkbox>{t("projects.onPRSync")}</Checkbox>
                      </Form.Item>
                      <Form.Item name="reply_without_mention" valuePropName="checked" style={{ marginBottom: 0 }}>
                        <Checkbox>{t("projects.onReply")}</Checkbox>
                      </Form.Item>
                    </Space>
                  </>
                ),
              },
              {
                key: "workflow",
                label: t("projects.formTabs.workflow"),
                forceRender: true,
                children: (
                  <>
                    <Form.Item name="workflow_enabled" valuePropName="checked" extra={t("projects.workflowHint")}>
                      <Checkbox>{t("projects.workflowEnabled")}</Checkbox>
                    </Form.Item>
                    {workflowEnabled ? (
                      <>
                        <Form.Item name="workflow_participants_only" valuePropName="checked">
                          <Checkbox>{t("projects.workflowParticipantsOnly")}</Checkbox>
                        </Form.Item>
                        <Form.Item
                          name="workflow_semantic_intent_enabled"
                          valuePropName="checked"
                          extra={t("projects.workflowSemanticIntentHint")}
                        >
                          <Checkbox>{t("projects.workflowSemanticIntentEnabled")}</Checkbox>
                        </Form.Item>
                        <Tabs
                          size="small"
                          items={[
                            {
                              key: "design",
                              label: t("projects.workflowDesignTab"),
                              forceRender: true,
                              children: (
                                <>
                                  <Typography.Paragraph type="secondary" style={{ fontSize: 12 }}>
                                    {t("projects.workflowDesignHint")}
                                  </Typography.Paragraph>
                                  <div style={{ display: "grid", gridTemplateColumns: "repeat(3, minmax(0, 1fr))", gap: 16 }}>
                                    <Form.Item label={t("projects.workflowDesignInProgress")} name="workflow_design_in_progress_label">
                                      <Input placeholder="status/design-in-progress" />
                                    </Form.Item>
                                    <Form.Item label={t("projects.workflowDesignReview")} name="workflow_design_review_label">
                                      <Input placeholder="status/needs-design-review" />
                                    </Form.Item>
                                    <Form.Item label={t("projects.workflowDesignApproved")} name="workflow_design_approved_label">
                                      <Input placeholder="status/design-approved" />
                                    </Form.Item>
                                  </div>
                                  <Form.Item label={t("projects.workflowDesignPlaceholder")} name="workflow_design_placeholder">
                                    <Input placeholder={t("projects.workflowDesignPlaceholderHint")} />
                                  </Form.Item>
                                  <Form.Item
                                    label={t("projects.workflowDesignStartCommands")}
                                    name="workflow_design_start_commands"
                                    extra={t("projects.workflowDesignStartCommandsHint")}
                                  >
                                    <Select
                                      mode="tags"
                                      allowClear
                                      tokenSeparators={[","]}
                                      placeholder={t("projects.workflowDesignStartCommandsPlaceholder")}
                                      options={defaultWorkflow.designStartCommands.map((command) => ({
                                        value: command,
                                        label: command,
                                      }))}
                                    />
                                  </Form.Item>
                                  <Form.Item
                                    label={t("projects.workflowDesignConfirmCommands")}
                                    name="workflow_design_confirm_commands"
                                    extra={t("projects.workflowDesignConfirmCommandsHint")}
                                  >
                                    <Select
                                      mode="tags"
                                      allowClear
                                      tokenSeparators={[","]}
                                      placeholder={t("projects.workflowDesignConfirmCommandsPlaceholder")}
                                      options={defaultWorkflow.designConfirmCommands.map((command) => ({
                                        value: command,
                                        label: command,
                                      }))}
                                    />
                                  </Form.Item>
                                  <Collapse
                                    items={[
                                      {
                                        key: "design-prompts",
                                        label: t("projects.workflowAdvanced"),
                                        forceRender: true,
                                        children: (
                                          <>
                                            <Form.Item label={t("projects.workflowDesignPrompt")} name="workflow_design_prompt">
                                              <Input.TextArea rows={2} />
                                            </Form.Item>
                                            <Form.Item label={t("projects.workflowDesignReviewPrompt")} name="workflow_design_review_prompt">
                                              <Input.TextArea rows={2} />
                                            </Form.Item>
                                          </>
                                        ),
                                      },
                                    ]}
                                  />
                                </>
                              ),
                            },
                            {
                              key: "implementation",
                              label: t("projects.workflowImplementationTab"),
                              forceRender: true,
                              children: (
                                <>
                                  <Alert
                                    type="info"
                                    showIcon
                                    style={{ marginBottom: 16 }}
                                    message={t("projects.workflowImplementationHint")}
                                  />
                                  <Form.Item name="workflow_implementation_enabled" valuePropName="checked">
                                    <Checkbox>{t("projects.workflowImplementationEnabled")}</Checkbox>
                                  </Form.Item>
                                  <Alert
                                    type="warning"
                                    showIcon
                                    style={{ marginBottom: 16 }}
                                    message={t("projects.workflowImplementationGuardHint")}
                                  />
                                  <Form.Item label={t("projects.workflowImplementationClaimLabel")} name="workflow_implementation_claim_label">
                                    <Input placeholder="status/in-progress" />
                                  </Form.Item>
                                  <Form.Item label={t("projects.workflowImplementationPrompt")} name="workflow_implementation_prompt">
                                    <Input.TextArea rows={3} />
                                  </Form.Item>
                                </>
                              ),
                            },
                            {
                              key: "pr",
                              label: t("projects.workflowPRTab"),
                              forceRender: true,
                              children: (
                                <>
                                  <Alert
                                    type="info"
                                    showIcon
                                    style={{ marginBottom: 16 }}
                                    message={
                                      workflowPRAutoMerge
                                        ? t("projects.workflowPRAutoMergeOnHint")
                                        : t("projects.workflowPRAutoMergeOffHint")
                                    }
                                  />
                                  {workflowPRSkipChecks ? (
                                    <Alert
                                      type="warning"
                                      showIcon
                                      style={{ marginBottom: 16 }}
                                      message={t("projects.workflowPRSkipChecksHint")}
                                    />
                                  ) : null}
                                  <Card size="small" title={t("projects.workflowPRStrategyTitle")} style={{ marginBottom: 16 }}>
                                    <Space wrap size={16} align="start">
                                      <Form.Item label={t("projects.workflowPRReviewLabel")} name="workflow_pr_review_label" style={{ width: 260 }}>
                                        <Input placeholder="status/needs-human-review" />
                                      </Form.Item>
                                      <Form.Item label={t("projects.workflowPRMergeMethod")} name="workflow_pr_merge_method" style={{ width: 180 }}>
                                        <Select
                                          options={[
                                            { value: "squash", label: "squash" },
                                            { value: "merge", label: "merge" },
                                            { value: "rebase", label: "rebase" },
                                          ]}
                                        />
                                      </Form.Item>
                                    </Space>
                                    <Space wrap size={16}>
                                      <Form.Item name="workflow_pr_auto_merge" valuePropName="checked" style={{ marginBottom: 0 }}>
                                        <Checkbox>{t("projects.workflowPRAutoMerge")}</Checkbox>
                                      </Form.Item>
                                      <Form.Item name="workflow_pr_cleanup" valuePropName="checked" style={{ marginBottom: 0 }}>
                                        <Checkbox>{t("projects.workflowPRCleanup")}</Checkbox>
                                      </Form.Item>
                                      <Form.Item name="workflow_pr_label_new_pr" valuePropName="checked" style={{ marginBottom: 0 }}>
                                        <Checkbox>{t("projects.workflowPRLabelNewPR")}</Checkbox>
                                      </Form.Item>
                                    </Space>
                                    <Form.Item name="workflow_pr_skip_checks" valuePropName="checked" style={{ marginTop: 12, marginBottom: 0 }}>
                                      <Checkbox>{t("projects.workflowPRSkipChecks")}</Checkbox>
                                    </Form.Item>
                                    <Form.Item
                                      label={t("projects.workflowPRAutoMergeDelay")}
                                      name="workflow_pr_auto_merge_delay"
                                      extra={t("projects.workflowPRAutoMergeDelayHint")}
                                      style={{ marginTop: 12, marginBottom: 0 }}
                                    >
                                      <Input placeholder="5m" autoComplete="off" />
                                    </Form.Item>
                                  </Card>
                                  <Card size="small" title={t("projects.workflowPRReviewersTitle")} style={{ marginBottom: 16 }}>
                                    <Form.Item label={t("projects.workflowPRDefaultAssignees")} name="workflow_pr_default_assignees" extra={t("projects.workflowPRListHint")}>
                                      <Select
                                        mode="tags"
                                        tokenSeparators={[",", "，"]}
                                        placeholder={t("projects.workflowPRDefaultAssigneesPlaceholder")}
                                        style={{ width: "100%" }}
                                      />
                                    </Form.Item>
                                    <Form.Item label={t("projects.workflowPRDefaultReviewers")} name="workflow_pr_default_reviewers" style={{ marginBottom: 0 }}>
                                      <Select
                                        mode="tags"
                                        tokenSeparators={[",", "，"]}
                                        placeholder={t("projects.workflowPRDefaultReviewersPlaceholder")}
                                        style={{ width: "100%" }}
                                      />
                                    </Form.Item>
                                  </Card>
                                  <Card size="small" title={t("projects.workflowPRGuardTitle")} style={{ marginBottom: 16 }}>
                                    <Form.Item label={t("projects.workflowPRHighRiskPaths")} name="workflow_pr_high_risk_paths" extra={t("projects.workflowPRTagsHint")}>
                                      <Select
                                        mode="tags"
                                        tokenSeparators={[",", "，"]}
                                        placeholder={t("projects.workflowPRHighRiskPathsPlaceholder")}
                                        style={{ width: "100%" }}
                                      />
                                    </Form.Item>
                                    <Form.Item label={t("projects.workflowPRMergeCommands")} name="workflow_pr_merge_commands" style={{ marginBottom: 0 }}>
                                      <Select
                                        mode="tags"
                                        tokenSeparators={[",", "，"]}
                                        placeholder={t("projects.workflowPRMergeCommandsPlaceholder")}
                                        style={{ width: "100%" }}
                                      />
                                    </Form.Item>
                                  </Card>
                                  <Collapse
                                    items={[
                                      {
                                        key: "pr-prompts",
                                        label: t("projects.workflowAdvanced"),
                                        forceRender: true,
                                        children: (
                                          <>
                                            <Form.Item label={t("projects.workflowPRPrompt")} name="workflow_pr_prompt">
                                              <Input.TextArea rows={2} />
                                            </Form.Item>
                                            <Form.Item label={t("projects.workflowPRPostMergePrompt")} name="workflow_pr_post_merge_prompt">
                                              <Input.TextArea rows={2} />
                                            </Form.Item>
                                          </>
                                        ),
                                      },
                                    ]}
                                  />
                                </>
                              ),
                            },
                          ]}
                        />
                      </>
                    ) : null}
                  </>
                ),
              },
            ]}
          />
        </Form>
      </Modal>

      <Modal
        open={kitProjectId !== null}
        title={t("projects.workflowKitTitle", { id: kitProjectId ?? "" })}
        width={920}
        onCancel={() => setKitProjectId(null)}
        footer={[
          <Button key="close" onClick={() => setKitProjectId(null)}>
            {t("common.close")}
          </Button>,
        ]}
      >
        {workflowKit.isLoading ? (
          <Typography.Text type="secondary">{t("common.loading")}</Typography.Text>
        ) : workflowKit.isError ? (
          <Alert type="error" message={t(errorMessageKey(workflowKit.error))} />
        ) : workflowKit.data ? (
          <>
            <Typography.Paragraph type="secondary">
              {t("projects.workflowKitHint", {
                version: workflowKit.data.templateVersion,
                time: formatDateTime(workflowKit.data.generatedAt),
              })}
            </Typography.Paragraph>
            <Tabs
              activeKey={kitTab}
              onChange={setKitTab}
              items={[
                {
                  key: "onboarding",
                  label: t("projects.onboardingTab"),
                  children: onboarding.isLoading ? (
                    <Typography.Text type="secondary">{t("common.loading")}</Typography.Text>
                  ) : onboarding.isError ? (
                    <Alert type="error" message={t(errorMessageKey(onboarding.error))} />
                  ) : onboarding.data ? (
                    <>
                      {(() => {
                        const failedChecks = (onboarding.data.checks ?? []).filter((c) => !c.ok);
                        const ok = onboarding.data.giteaAvailable && onboardingMissing.length === 0 && failedChecks.length === 0;
                        return (
                          <Alert
                            type={ok ? "success" : "warning"}
                            showIcon
                            style={{ marginBottom: 12 }}
                            message={
                              ok
                                ? t("projects.onboardingReady")
                                : t("projects.onboardingNotReady", {
                                    missing: onboardingMissing.length,
                                    failed: failedChecks.length,
                                  })
                            }
                          />
                        );
                      })()}
                      <Space wrap style={{ marginBottom: 12 }}>
                        <Button
                          type="primary"
                          size="small"
                          icon={<FileTextOutlined />}
                          disabled={
                            !canAdmin ||
                            onboardingMissing.length > 0 ||
                            !onboarding.data.giteaAvailable ||
                            onboarding.data.checks?.some((c) => c.key === "publish" && !c.ok)
                          }
                          loading={startOnboarding.isPending}
                          onClick={() => kitProjectId && startOnboarding.mutate(kitProjectId)}
                        >
                          {t("projects.onboardingAiStart")}
                        </Button>
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          {t("projects.onboardingAiHint")}
                        </Typography.Text>
                      </Space>
                      {startOnboarding.data ? (
                        <Alert
                          type="success"
                          showIcon
                          style={{ marginBottom: 12 }}
                          message={
                            <span>
                              {t("projects.onboardingStarted", {
                                number: startOnboarding.data.issueNumber,
                                mode: startOnboarding.data.mode,
                                reused: startOnboarding.data.reusedIssue ? t("projects.onboardingReusedSuffix") : "",
                              })}{" "}
                              {startOnboarding.data.issueUrl ? (
                                <a href={startOnboarding.data.issueUrl} target="_blank" rel="noreferrer">
                                  {t("projects.onboardingOpenIssue")}
                                </a>
                              ) : null}
                            </span>
                          }
                        />
                      ) : null}
                      <Space wrap style={{ marginBottom: 12 }}>
                        <Button
                          size="small"
                          icon={<FileTextOutlined />}
                          disabled={
                            !canAdmin ||
                            !onboarding.data.giteaAvailable ||
                            onboarding.data.checks?.some((c) => c.key === "workflow" && !c.ok)
                          }
                          loading={syncWorkflowGuide.isPending}
                          onClick={() => kitProjectId && syncWorkflowGuide.mutate(kitProjectId)}
                        >
                          {t("projects.workflowGuideSync")}
                        </Button>
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          {t("projects.workflowGuideHint")}
                        </Typography.Text>
                      </Space>
                      {syncWorkflowGuide.data ? (
                        <Alert
                          type={
                            syncWorkflowGuide.data.warning ||
                            !syncWorkflowGuide.data.pinned ||
                            !syncWorkflowGuide.data.locked
                              ? "warning"
                              : "success"
                          }
                          showIcon
                          style={{ marginBottom: 12 }}
                          message={
                            <span>
                              {t("projects.workflowGuideSynced", {
                                number: syncWorkflowGuide.data.issueNumber,
                                action: syncWorkflowGuide.data.created
                                  ? t("projects.workflowGuideCreated")
                                  : syncWorkflowGuide.data.updated
                                    ? t("projects.workflowGuideUpdated")
                                    : t("projects.workflowGuideUnchanged"),
                              })}{" "}
                              {syncWorkflowGuide.data.issueUrl ? (
                                <a href={syncWorkflowGuide.data.issueUrl} target="_blank" rel="noreferrer">
                                  {t("projects.workflowGuideOpen")}
                                </a>
                              ) : null}
                            </span>
                          }
                          description={
                            [
                              syncWorkflowGuide.data.warning,
                              syncWorkflowGuide.data.pinned ? undefined : t("projects.workflowGuideUnpinned"),
                              syncWorkflowGuide.data.locked ? undefined : t("projects.workflowGuideUnlocked"),
                            ]
                              .filter(Boolean)
                              .join("；") || undefined
                          }
                        />
                      ) : null}
                      {!onboarding.data.giteaAvailable ? (
                        <Alert
                          type="warning"
                          showIcon
                          style={{ marginBottom: 12 }}
                          message={t("projects.onboardingGiteaUnavailable")}
                        />
                      ) : null}
                      <Table
                        size="small"
                        rowKey="key"
                        pagination={false}
                        style={{ marginBottom: 16 }}
                        dataSource={onboarding.data.checks ?? []}
                        columns={[
                          {
                            title: t("projects.onboardingCheckItem"),
                            dataIndex: "key",
                            width: 180,
                            render: (v: string) => <span className="mono">{v}</span>,
                          },
                          {
                            title: t("projects.onboardingCheckStatus"),
                            dataIndex: "ok",
                            width: 100,
                            render: (v: boolean) => (
                              <Tag color={v ? "success" : "error"}>
                                {v ? t("projects.onboardingCheckPass") : t("projects.onboardingCheckFail")}
                              </Tag>
                            ),
                          },
                          {
                            title: t("projects.onboardingCheckMessage"),
                            dataIndex: "message",
                            render: (v: string) => v || "-",
                          },
                        ]}
                      />
                      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", marginBottom: 8 }}>
                        <Typography.Text strong>
                          {t("projects.onboardingLabelCheck", { count: onboardingLabels.length })}
                        </Typography.Text>
                        <Button
                          size="small"
                          disabled={!canAdmin || onboardingMissing.length === 0}
                          loading={createMissingLabels.isPending}
                          onClick={() => kitProjectId && createMissingLabels.mutate(kitProjectId)}
                        >
                          {t("projects.onboardingCreateLabels", { count: onboardingMissing.length })}
                        </Button>
                      </div>
                      <Table
                        size="small"
                        rowKey="name"
                        pagination={false}
                        style={{ marginBottom: 12 }}
                        dataSource={onboardingLabels}
                        scroll={{ y: 360 }}
                        columns={[
                          {
                            title: t("projects.workflowKitLabelName"),
                            dataIndex: "name",
                            width: 240,
                            render: (v: string, row) => (
                              <Tag style={{ borderColor: row.color, color: row.color }}>{v}</Tag>
                            ),
                          },
                          {
                            title: t("projects.onboardingLabelState"),
                            dataIndex: "present",
                            width: 100,
                            render: (v: boolean) => (
                              <Tag color={v ? "success" : "error"}>
                                {v ? t("projects.onboardingLabelPresent") : t("projects.onboardingLabelMissing")}
                              </Tag>
                            ),
                          },
                          {
                            title: t("projects.workflowKitLabelDesc"),
                            dataIndex: "description",
                            render: (v: string) => v || "-",
                          },
                        ]}
                      />
                      <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 0 }}>
                        {t("projects.onboardingStepsHint")}
                      </Typography.Paragraph>
                    </>
                  ) : null,
                },
                {
                  key: "labels",
                  label: t("projects.workflowKitLabels", { count: workflowKit.data.labels.length }),
                  children: (
                    <Table
                      size="small"
                      rowKey="name"
                      pagination={false}
                      dataSource={workflowKit.data.labels}
                      scroll={{ y: 420 }}
                      columns={[
                        {
                          title: t("projects.workflowKitLabelName"),
                          dataIndex: "name",
                          width: 260,
                          render: (v: string, row) => (
                            <Tag style={{ borderColor: row.color, color: row.color }}>{v}</Tag>
                          ),
                        },
                        {
                          title: t("projects.workflowKitLabelColor"),
                          dataIndex: "color",
                          width: 120,
                          render: (v: string) => <span className="mono">{v}</span>,
                        },
                        {
                          title: t("projects.workflowKitLabelDesc"),
                          dataIndex: "description",
                          render: (v: string) => v || "-",
                        },
                      ]}
                    />
                  ),
                },
                ...(workflowKit.data.files ?? []).map((file) => ({
                  key: file.path,
                  label: file.path.split("/").pop() || file.path,
                  children: (
                    <div>
                      <Space style={{ marginBottom: 8 }} wrap>
                        <Typography.Text className="mono">{file.path}</Typography.Text>
                        <Typography.Text type="secondary">{file.description}</Typography.Text>
                        <Button
                          size="small"
                          icon={<CopyOutlined />}
                          onClick={() => void copyKitContent(file.content)}
                        >
                          {t("projects.workflowKitCopy")}
                        </Button>
                        <Button
                          size="small"
                          icon={<DownloadOutlined />}
                          onClick={() => downloadKitFile(file.path, file.content)}
                        >
                          {t("projects.workflowKitDownload")}
                        </Button>
                      </Space>
                      <Input.TextArea
                        readOnly
                        value={file.content}
                        autoSize={{ minRows: 16, maxRows: 26 }}
                        style={{ fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: 12 }}
                      />
                    </div>
                  ),
                })),
              ]}
            />
          </>
        ) : null}
      </Modal>
    </div>
  );
}
