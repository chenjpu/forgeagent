import {
  CheckCircleOutlined,
  CopyOutlined,
  DeleteOutlined,
  DownloadOutlined,
  EditOutlined,
  KeyOutlined,
  PlusOutlined,
  ReloadOutlined,
  SearchOutlined,
  StopOutlined,
} from "@ant-design/icons";
import {
  Alert,
  App,
  Badge,
  Button,
  Card,
  Checkbox,
  Form,
  Grid,
  Input,
  InputNumber,
  Modal,
  Select,
  Space,
  Switch,
  Table,
  Tabs,
  Tag,
  Typography,
} from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import type { Agent } from "../gen/forgeagent/v1/runtime_pb";
import { buildWorkerRegistrationConfig } from "../lib/agentConfig";
import { agentPackageFileName, buildAgentPackageZip } from "../lib/agentPackage";
import { agentClient, projectClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery } from "../lib/filter";
import { POLL_SLOW_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";

interface AgentFormValues {
  worker_id: string;
  name?: string;
  role: string;
  projects?: string[];
  model?: string;
  guardrails_enabled?: boolean;
  guardrails_max_concurrent?: number;
  guardrails_min_interval?: string;
  guardrails_max_per_minute?: number;
  guardrails_max_per_day?: number;
  guardrails_max_failures?: number;
  guardrails_cooldown?: string;
  mcp_enabled?: boolean;
  mcp_server_name?: string;
  mcp_url?: string;
  mcp_token?: string;
  mcp_clear_token?: boolean;
  mcp_allowed_tools?: string[];
}

const defaultMcpTools = [
  "issue_read",
  "list_issues",
  "pull_request_read",
  "get_file_contents",
  "get_repository_tree",
  "search_issues",
  "search_code",
  "branch_read",
  "commit_read",
  "repo_read",
  "label_read",
  "release_read",
  "tag_read",
  "wiki_read",
  "get_me",
];

function mcpFromValues(input: AgentFormValues) {
  const configured =
    input.mcp_enabled !== undefined ||
    Boolean(input.mcp_server_name?.trim()) ||
    Boolean(input.mcp_url?.trim()) ||
    Boolean(input.mcp_token?.trim()) ||
    (input.mcp_allowed_tools?.length ?? 0) > 0;
  if (!configured) return undefined;
  const clearToken = Boolean(input.mcp_clear_token);
  return {
    enabled: Boolean(input.mcp_enabled),
    serverName: (input.mcp_server_name ?? "").trim(),
    url: (input.mcp_url ?? "").trim(),
    token: clearToken ? "" : (input.mcp_token ?? "").trim(),
    clearToken,
    allowedTools: input.mcp_allowed_tools ?? [],
  };
}

const defaultGuardrails = {
  maxConcurrentTurns: 2,
  minTriggerInterval: "30s",
  maxTriggersPerMinute: 30,
  maxTriggersPerDay: 500,
  maxConsecutiveFailures: 5,
  cooldown: "10m",
};

function guardrailsFromValues(input: AgentFormValues) {
  if (input.guardrails_enabled === false) return { disable: true };
  return {
    disable: false,
    maxConcurrentTurns: input.guardrails_max_concurrent ?? defaultGuardrails.maxConcurrentTurns,
    minTriggerInterval: (input.guardrails_min_interval ?? defaultGuardrails.minTriggerInterval).trim(),
    maxTriggersPerMinute: input.guardrails_max_per_minute ?? defaultGuardrails.maxTriggersPerMinute,
    maxTriggersPerDay: input.guardrails_max_per_day ?? defaultGuardrails.maxTriggersPerDay,
    maxConsecutiveFailures: input.guardrails_max_failures ?? defaultGuardrails.maxConsecutiveFailures,
    cooldown: (input.guardrails_cooldown ?? defaultGuardrails.cooldown).trim(),
  };
}

interface McpToolOption {
  name: string;
  description: string;
  readOnly: boolean;
}

interface McpToolPickerProps {
  value?: string[];
  onChange?: (value: string[]) => void;
  tools: McpToolOption[];
  readOnlyLabel: string;
  notReadOnlyLabel: string;
  emptyLabel: string;
}

function McpToolPicker({ value = [], onChange, tools, readOnlyLabel, notReadOnlyLabel, emptyLabel }: McpToolPickerProps) {
  const selected = new Set(value);
  const toggle = (name: string) => {
    if (selected.has(name)) {
      onChange?.(value.filter((item) => item !== name));
    } else {
      onChange?.([...value, name]);
    }
  };
  return (
    <div
      style={{
        border: "1px solid #f0f0f0",
        borderRadius: 8,
        overflow: "hidden",
        background: "#fff",
      }}
    >
      <div style={{ height: 430, overflowY: "auto", overflowX: "hidden" }}>
        <table style={{ width: "100%", borderCollapse: "collapse", tableLayout: "fixed" }}>
          <thead
            style={{
              position: "sticky",
              top: 0,
              zIndex: 2,
              background: "#fafafa",
              boxShadow: "inset 0 -1px 0 #f0f0f0",
            }}
          >
            <tr style={{ height: 38 }}>
              <th style={{ textAlign: "left", padding: "0 14px", fontSize: 12, fontWeight: 500, color: "rgba(0,0,0,.65)" }}>
                工具
              </th>
              <th style={{ width: 82, textAlign: "center", fontSize: 12, fontWeight: 500, color: "rgba(0,0,0,.65)" }}>
                访问
              </th>
              <th style={{ width: 78, textAlign: "center", fontSize: 12, fontWeight: 500, color: "rgba(0,0,0,.65)" }}>
                启用
              </th>
            </tr>
          </thead>
          <tbody>
            {tools.length === 0 ? (
              <tr style={{ height: 120 }}>
                <td colSpan={3} style={{ textAlign: "center", color: "rgba(0,0,0,.45)", fontSize: 13 }}>
                  {emptyLabel}
                </td>
              </tr>
            ) : (
              tools.map((tool) => {
                const checked = selected.has(tool.name);
                return (
                  <tr key={tool.name} style={{ height: 92, borderTop: "1px solid #f0f0f0" }}>
                    <td style={{ padding: "10px 14px", verticalAlign: "middle" }}>
                      <div style={{ display: "flex", alignItems: "center", gap: 6, marginBottom: 4 }}>
                        <span
                          style={{
                            fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
                            fontWeight: 600,
                            fontSize: 13,
                            overflow: "hidden",
                            textOverflow: "ellipsis",
                            whiteSpace: "nowrap",
                          }}
                          title={tool.name}
                        >
                          {tool.name}
                        </span>
                      </div>
                      <div
                        title={tool.description || undefined}
                        style={{
                          fontSize: 12,
                          lineHeight: 1.45,
                          color: "rgba(0,0,0,.55)",
                          display: "-webkit-box",
                          WebkitLineClamp: 2,
                          WebkitBoxOrient: "vertical",
                          overflow: "hidden",
                          wordBreak: "break-word",
                        }}
                      >
                        {tool.description || "-"}
                      </div>
                    </td>
                    <td style={{ textAlign: "center", verticalAlign: "middle" }}>
                      <Tag color={tool.readOnly ? "green" : "orange"} style={{ marginInlineEnd: 0 }}>
                        {tool.readOnly ? readOnlyLabel : notReadOnlyLabel}
                      </Tag>
                    </td>
                    <td style={{ textAlign: "center", verticalAlign: "middle" }}>
                      <Switch
                        size="small"
                        checked={checked}
                        onChange={() => toggle(tool.name)}
                        aria-label={tool.name}
                      />
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}

interface McpToolsCache {
  tools: McpToolOption[];
  syncedAt: string;
  serverName: string;
}

function mcpCacheKey(workerId: string) {
  return `forgeagent:mcp-tools:${workerId}`;
}

function loadMcpToolsCache(workerId: string): McpToolsCache | null {
  if (!workerId || typeof window === "undefined") return null;
  try {
    const raw = window.localStorage.getItem(mcpCacheKey(workerId));
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<McpToolsCache>;
    if (!Array.isArray(parsed.tools)) return null;
    return {
      tools: parsed.tools.map((tool) => ({
        name: String(tool?.name ?? ""),
        description: String(tool?.description ?? ""),
        readOnly: Boolean(tool?.readOnly),
      })),
      syncedAt: String(parsed.syncedAt ?? ""),
      serverName: String(parsed.serverName ?? ""),
    };
  } catch {
    return null;
  }
}

function saveMcpToolsCache(workerId: string, cache: McpToolsCache) {
  if (!workerId || typeof window === "undefined") return;
  try {
    window.localStorage.setItem(mcpCacheKey(workerId), JSON.stringify(cache));
  } catch {
    // ignore storage quota/private mode errors
  }
}

interface TokenReveal {
  agent: Agent;
  token: string;
}

export function AgentsPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const [form] = Form.useForm<AgentFormValues>();
  const [formOpen, setFormOpen] = useState(false);
  const [editAgent, setEditAgent] = useState<Agent | null>(null);
  const [tokenReveal, setTokenReveal] = useState<TokenReveal | null>(null);
  const [mcpTools, setMcpTools] = useState<McpToolOption[]>([]);
  const [mcpToolsSynced, setMcpToolsSynced] = useState(false);
  const [mcpSyncedAt, setMcpSyncedAt] = useState("");
  const [mcpServerName, setMcpServerName] = useState("");
  const [mcpProbeError, setMcpProbeError] = useState("");
  const [formTab, setFormTab] = useState("basic");
  const [query, setQuery] = useState("");
  const screens = Grid.useBreakpoint();
  const modalTabPosition = screens.md ? "left" : "top";

  const agents = useQuery({
    queryKey: ["agents"],
    queryFn: () => agentClient.listAgents({}),
    ...pollQuery(POLL_SLOW_MS),
  });
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => projectClient.listProjects({}),
    ...pollQuery(POLL_SLOW_MS),
  });
  const agentRows = useMemo(() => agents.data?.agents ?? [], [agents.data?.agents]);
  const incompatAgents = useMemo(
    () => agentRows.filter((a) => a.versionStatus === "unsupported" || (Boolean(a.version) && !a.compatible)),
    [agentRows],
  );
  const outdatedAgents = useMemo(
    () => agentRows.filter((a) => a.versionStatus === "outdated"),
    [agentRows],
  );
  const agentVersionDetail = (a: Agent) => {
    if (a.versionStatus === "outdated") {
      return t("agents.versionDetailOutdated", {
        version: a.version || "-",
        server: a.serverVersion || agentRows[0]?.serverVersion || "-",
      });
    }
    if (a.versionStatus === "unsupported" || (a.version && !a.compatible)) {
      return t("agents.versionDetailIncompatible", {
        version: a.version || "-",
      });
    }
    return t("agents.versionDetailUnknown");
  };
  const filteredAgents = useMemo(
    () =>
      agentRows.filter((a) =>
        matchesQuery(
          query,
          a.workerId,
          a.name,
          a.settings?.role,
          a.settings?.model,
          a.version,
          a.versionStatus,
          a.tokenEnv,
          a.createdBy,
          ...(a.settings?.projects ?? []),
        ),
      ),
    [agentRows, query],
  );
  const hasFilters = Boolean(query.trim());

  const roleText = (role: string) => {
    if (role === "committer") return t("agents.roleCommitter");
    if (role === "editor") return t("agents.roleEditorReserved");
    return t("agents.roleViewer");
  };
  const roleColor = (role: string) => {
    if (role === "committer") return "green";
    if (role === "editor") return "gold";
    return "blue";
  };

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ["agents"] });
  };

  function downloadPackage(agent: Agent, token: string) {
    const zip = buildAgentPackageZip({
      workerId: agent.workerId,
      tokenEnv: agent.tokenEnv || "FORGEAGENT_WORKER_TOKEN",
      token,
      controlUrl: window.location.origin,
    });
    const buffer = new ArrayBuffer(zip.byteLength);
    new Uint8Array(buffer).set(zip);
    const blob = new Blob([buffer], { type: "application/zip" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = agentPackageFileName(agent.workerId);
    document.body.appendChild(link);
    link.click();
    link.remove();
    URL.revokeObjectURL(url);
  }

  const createAgent = useMutation({
    mutationFn: (input: AgentFormValues) =>
      agentClient.createAgent({
        workerId: input.worker_id.trim(),
        name: (input.name ?? "").trim(),
        settings: {
          projects: input.projects ?? [],
          model: (input.model ?? "").trim(),
          role: input.role || "viewer",
          guardrails: guardrailsFromValues(input),
          mcp: mcpFromValues(input),
        },
      }),
    onSuccess: async (res) => {
      const workerId = res.agent?.workerId ?? "";
      message.success(t("agents.created", { id: workerId }));
      setFormOpen(false);
      setEditAgent(null);
      form.resetFields();
      if (res.agent && res.token) {
        setTokenReveal({ agent: res.agent, token: res.token });
      }
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const updateAgent = useMutation({
    mutationFn: (input: AgentFormValues) =>
      agentClient.updateAgent({
        workerId: input.worker_id.trim(),
        name: (input.name ?? "").trim(),
        settings: {
          projects: input.projects ?? [],
          model: (input.model ?? "").trim(),
          role: input.role || "viewer",
          guardrails: guardrailsFromValues(input),
          mcp: mcpFromValues(input),
        },
      }),
    onSuccess: async (res) => {
      message.success(t("agents.saved", { id: res.agent?.workerId ?? "" }));
      setFormOpen(false);
      setEditAgent(null);
      form.resetFields();
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const probeMcp = useMutation({
    mutationFn: (workerId: string) => agentClient.probeAgentMcp({ workerId }),
    onSuccess: (res, workerId) => {
      const tools: McpToolOption[] = (res.tools ?? []).map((tool) => ({
        name: tool.name,
        description: tool.description,
        readOnly: tool.readOnly,
      }));
      const cache = {
        tools,
        syncedAt: res.refreshedAt || new Date().toISOString(),
        serverName: res.serverName || "forgeagent-gitea",
      };
      setMcpTools(tools);
      setMcpToolsSynced(true);
      setMcpSyncedAt(cache.syncedAt);
      setMcpServerName(cache.serverName);
      setMcpProbeError("");
      saveMcpToolsCache(workerId, cache);
    },
    onError: (err) => {
      // Keep the last successful tool list; errors are shown separately and
      // never replace the last known catalog.
      setMcpProbeError(t(errorMessageKey(err)));
    },
  });

  const rotateToken = useMutation({
    mutationFn: (workerId: string) => agentClient.rotateAgentToken({ workerId }),
    onSuccess: async (res, workerId) => {
      message.success(t("agents.rotated", { id: workerId }));
      if (res.agent && res.token) {
        setTokenReveal({ agent: res.agent, token: res.token });
      }
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const exportPackage = useMutation({
    mutationFn: (workerId: string) => agentClient.rotateAgentToken({ workerId }),
    onSuccess: async (res, workerId) => {
      if (res.agent && res.token) {
        downloadPackage(res.agent, res.token);
        message.success(t("agents.packageDownloaded", { id: workerId }));
      }
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const setDisabled = useMutation({
    mutationFn: (input: { workerId: string; disabled: boolean }) =>
      agentClient.setAgentDisabled({ workerId: input.workerId, disabled: input.disabled }),
    onSuccess: async (res, input) => {
      message.success(
        t(input.disabled ? "agents.disabledToast" : "agents.enabledToast", {
          id: res.agent?.workerId ?? input.workerId,
        }),
      );
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const deleteAgent = useMutation({
    mutationFn: (workerId: string) => agentClient.deleteAgent({ workerId }),
    onSuccess: async (res) => {
      message.success(t("agents.deleted", { id: res.deleted }));
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const openCreate = () => {
    setEditAgent(null);
    setFormTab("basic");
    setMcpTools([]);
    setMcpToolsSynced(false);
    setMcpSyncedAt("");
    setMcpServerName("");
    setMcpProbeError("");
    probeMcp.reset();
    form.resetFields();
    form.setFieldsValue({
      role: "viewer",
      projects: [],
      model: "",
      guardrails_enabled: true,
      guardrails_max_concurrent: defaultGuardrails.maxConcurrentTurns,
      guardrails_min_interval: defaultGuardrails.minTriggerInterval,
      guardrails_max_per_minute: defaultGuardrails.maxTriggersPerMinute,
      guardrails_max_per_day: defaultGuardrails.maxTriggersPerDay,
      guardrails_max_failures: defaultGuardrails.maxConsecutiveFailures,
      guardrails_cooldown: defaultGuardrails.cooldown,
      mcp_enabled: false,
      mcp_server_name: "forgeagent-gitea",
      mcp_url: "",
      mcp_token: "",
      mcp_clear_token: false,
      mcp_allowed_tools: [...defaultMcpTools],
    });
    setFormOpen(true);
  };

  const openEdit = (agent: Agent) => {
    setEditAgent(agent);
    setFormTab("basic");
    const cachedMcp = loadMcpToolsCache(agent.workerId);
    setMcpTools(cachedMcp?.tools ?? []);
    setMcpToolsSynced(Boolean(cachedMcp));
    setMcpSyncedAt(cachedMcp?.syncedAt ?? "");
    setMcpServerName(cachedMcp?.serverName ?? "");
    setMcpProbeError("");
    const mcp = agent.settings?.mcp;
    if (mcp?.url?.trim()) {
      probeMcp.mutate(agent.workerId);
    } else {
      probeMcp.reset();
    }
    const g = agent.settings?.guardrails;
    form.setFieldsValue({
      worker_id: agent.workerId,
      name: agent.name ?? "",
      role: agent.settings?.role || "viewer",
      projects: [...(agent.settings?.projects ?? [])],
      model: agent.settings?.model ?? "",
      guardrails_enabled: g ? !g.disable : true,
      guardrails_max_concurrent: g?.maxConcurrentTurns || defaultGuardrails.maxConcurrentTurns,
      guardrails_min_interval: g?.minTriggerInterval || defaultGuardrails.minTriggerInterval,
      guardrails_max_per_minute: g?.maxTriggersPerMinute || defaultGuardrails.maxTriggersPerMinute,
      guardrails_max_per_day: g?.maxTriggersPerDay || defaultGuardrails.maxTriggersPerDay,
      guardrails_max_failures: g?.maxConsecutiveFailures || defaultGuardrails.maxConsecutiveFailures,
      guardrails_cooldown: g?.cooldown || defaultGuardrails.cooldown,
      mcp_enabled: Boolean(mcp?.enabled),
      mcp_server_name: mcp?.serverName || "forgeagent-gitea",
      mcp_url: mcp?.url ?? "",
      mcp_token: "",
      mcp_clear_token: false,
      mcp_allowed_tools: mcp?.allowedTools?.length ? [...mcp.allowedTools] : [...defaultMcpTools],
    });
    setFormOpen(true);
  };

  const handleSave = async () => {
    const values = await form.validateFields();
    if (editAgent) await updateAgent.mutateAsync(values);
    else await createAgent.mutateAsync(values);
  };

  const confirmRotate = (agent: Agent) => {
    modal.confirm({
      title: t("agents.rotate"),
      content: t("agents.rotateConfirm", { id: agent.workerId }),
      okText: t("agents.rotate"),
      cancelText: t("common.cancel"),
      onOk: () => rotateToken.mutateAsync(agent.workerId),
    });
  };

  const confirmExportPackage = (agent: Agent) => {
    modal.confirm({
      title: t("agents.exportPackage"),
      content: t("agents.exportPackageConfirm", { id: agent.workerId }),
      okText: t("agents.exportPackage"),
      cancelText: t("common.cancel"),
      onOk: () => exportPackage.mutateAsync(agent.workerId),
    });
  };

  const confirmToggle = (agent: Agent, disabled: boolean) => {
    const run = () => setDisabled.mutateAsync({ workerId: agent.workerId, disabled });
    if (!disabled) {
      void run();
      return;
    }
    modal.confirm({
      title: t("agents.actionOffline"),
      content: t("agents.disableConfirm", { id: agent.workerId }),
      okText: t("agents.actionOffline"),
      cancelText: t("common.cancel"),
      okButtonProps: { danger: true },
      onOk: run,
    });
  };

  const confirmDelete = (agent: Agent) => {
    modal.confirm({
      title: t("common.delete"),
      content: t("agents.deleteConfirm", { id: agent.workerId }),
      okText: t("common.delete"),
      okButtonProps: { danger: true },
      cancelText: t("common.cancel"),
      onOk: () => deleteAgent.mutateAsync(agent.workerId),
    });
  };

  const mcpToolCatalog = mcpToolsSynced
    ? mcpTools.map((tool) => ({
        name: tool.name,
        description: tool.description,
        readOnly: tool.readOnly,
      }))
    : defaultMcpTools.map((name) => ({ name, description: "", readOnly: true }));
  const revealAgent = tokenReveal?.agent;
  const configText = revealAgent
    ? buildWorkerRegistrationConfig({
        workerId: revealAgent.workerId,
        tokenEnv: revealAgent.tokenEnv || "FORGEAGENT_WORKER_TOKEN",
        controlUrl: window.location.origin,
      })
    : "";

  const copyText = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      message.success(t("agents.copied"));
    } catch {
      message.error(t("agents.copyFailed"));
    }
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("agents.title")}</h2>
          <p className="page-subtitle">{t("agents.subtitle")}</p>
        </div>
        <Space align="center" size={12} className="page-header-actions">
          <AutoRefresh
            intervalMs={POLL_SLOW_MS}
            updatedAt={Math.max(agents.dataUpdatedAt, projects.dataUpdatedAt)}
            loading={agents.isFetching || projects.isFetching}
            onRefresh={() => Promise.all([agents.refetch(), projects.refetch()])}
          />
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
            {t("agents.newAgent")}
          </Button>
        </Space>
      </div>

      {incompatAgents.length > 0 || outdatedAgents.length > 0 ? (
        <Alert
          type={incompatAgents.length > 0 ? "error" : "info"}
          showIcon
          style={{ marginBottom: 16 }}
          message={t("agents.versionWarningTitle", {
            server: agentRows[0]?.serverVersion || "-",
          })}
          description={[
            incompatAgents.length > 0
              ? t("agents.versionIncompatibleCount", { count: incompatAgents.length })
              : "",
            outdatedAgents.length > 0
              ? t("agents.versionOutdatedCount", { count: outdatedAgents.length })
              : "",
          ]
            .filter(Boolean)
            .join("；")}
        />
      ) : null}

      <Card style={{ marginBottom: 16 }}>
        <Typography.Text strong>{t("agents.roleAdminHint")}</Typography.Text>
        <Typography.Paragraph style={{ margin: "8px 0 0", color: "rgba(0,0,0,.65)" }}>
          {t("agents.bootstrapHint")}
        </Typography.Paragraph>
      </Card>

      <Card>
        <AsyncView
          query={agents}
          isEmpty={(d) => d.agents.length === 0}
          emptyTitle={t("agents.empty")}
          emptyDescription={t("agents.tokenNotReturned")}
          onRetry={() => void agents.refetch()}
          retrying={agents.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("agents.searchPlaceholder")}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                <Button onClick={() => setQuery("")} disabled={!hasFilters}>
                  {t("common.clearFilters")}
                </Button>
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filteredAgents.length })}
                </Typography.Text>
              </Space>
              <Table<Agent>
                rowKey="workerId"
                size="middle"
                pagination={{
                  pageSize: 10,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{ emptyText: hasFilters ? t("agents.emptyFiltered") : t("common.empty") }}
                dataSource={filteredAgents}
                scroll={{ x: 1650 }}
              columns={[
                {
                  title: t("agents.workerId"),
                  dataIndex: "workerId",
                  render: (_: string, a) => (
                    <div>
                      <Space size={6}>
                        <Badge status={a.disabled ? "default" : a.online ? "success" : "default"} />
                        <Typography.Text strong>{a.workerId}</Typography.Text>
                      </Space>
                      <div style={{ color: "rgba(0,0,0,.45)" }}>{a.name || "-"}</div>
                    </div>
                  ),
                },
                {
                  title: t("agents.role"),
                  dataIndex: "settings",
                  render: (_: unknown, a) => {
                    const role = a.settings?.role || "viewer";
                    return <Tag color={roleColor(role)}>{roleText(role)}</Tag>;
                  },
                },
                {
                  title: t("agents.projects"),
                  dataIndex: "settings",
                  render: (_: unknown, a) => {
                    const list = a.settings?.projects ?? [];
                    return list.length ? (
                      <Space size={[4, 4]} wrap>
                        {list.map((p) => (
                          <Tag key={p}>{p}</Tag>
                        ))}
                      </Space>
                    ) : (
                      <Tag>{t("agents.allProjects")}</Tag>
                    );
                  },
                },
                {
                  title: t("agents.model"),
                  dataIndex: "settings",
                  render: (_: unknown, a) => a.settings?.model || "-",
                },
                {
                  title: t("agents.guardrails"),
                  dataIndex: "settings",
                  render: (_: unknown, a) => {
                    const g = a.settings?.guardrails;
                    if (!g) return <Tag>{t("agents.guardrailsInherit")}</Tag>;
                    if (g.disable) return <Tag color="warning">{t("agents.guardrailsDisabled")}</Tag>;
                    return (
                      <Tag color="blue">
                        {t("agents.guardrailsSummary", {
                          concurrency: g.maxConcurrentTurns,
                          perDay: g.maxTriggersPerDay,
                        })}
                      </Tag>
                    );
                  },
                },
                {
                  title: t("agents.version"),
                  dataIndex: "version",
                  render: (v: string, a) => (
                    <Space direction="vertical" size={2}>
                      <Space size={4} wrap>
                        <span className="mono">{v || "-"}</span>
                        {a.versionStatus === "unsupported" || (Boolean(v) && !a.compatible) ? (
                          <Tag color="error" title={agentVersionDetail(a)}>{t("agents.versionUnsupported")}</Tag>
                        ) : null}
                        {a.versionStatus === "outdated" ? (
                          <Tag color="default" title={agentVersionDetail(a)}>{t("agents.versionOutdated")}</Tag>
                        ) : null}
                        {(!v || a.versionStatus === "unknown") && a.versionStatus !== "unsupported" ? (
                          <Tag>{t("agents.versionUnknown")}</Tag>
                        ) : null}
                      </Space>
                      {a.versionStatus && a.versionStatus !== "ok" ? (
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          {agentVersionDetail(a)}
                        </Typography.Text>
                      ) : null}
                    </Space>
                  ),
                },
                {
                  title: t("agents.status"),
                  dataIndex: "disabled",
                  render: (_: unknown, a) => {
                    const incompatible =
                      a.versionStatus === "unsupported" || (Boolean(a.version) && !a.compatible);
                    const statusText = a.disabled
                      ? t("agents.statusManualOffline")
                      : a.online
                        ? t("agents.versionOnline")
                        : t("agents.versionOffline");
                    const unavailableReason = a.disabled
                      ? t("agents.statusManualOffline")
                      : incompatible
                        ? agentVersionDetail(a)
                        : t("agents.versionOffline");
                    return (
                      <Space size={4} wrap>
                        <Tag color={a.disabled ? "default" : a.online ? "success" : "default"}>
                          {statusText}
                        </Tag>
                        {a.available ? (
                          <Tag color="green">{t("agents.dispatchAvailable")}</Tag>
                        ) : (
                          <Tag title={unavailableReason}>{t("agents.dispatchUnavailable")}</Tag>
                        )}
                        {a.observeOnly ? (
                          <Tag color="blue" title={unavailableReason}>
                            {t("agents.observeOnlyTag")}
                          </Tag>
                        ) : null}
                      </Space>
                    );
                  },
                },
                {
                  title: t("agents.tokenSet"),
                  dataIndex: "tokenSet",
                  render: (set: boolean, a) => (
                    <Space direction="vertical" size={2}>
                      <Tag color={set ? "blue" : "warning"}>
                        {set ? t("agents.tokenSet") : t("agents.tokenMissing")}
                      </Tag>
                      {a.tokenEnv ? (
                        <Typography.Text code copyable={{ text: a.tokenEnv }}>
                          {a.tokenEnv}
                        </Typography.Text>
                      ) : null}
                    </Space>
                  ),
                },
                { title: t("agents.createdBy"), dataIndex: "createdBy", render: (v) => v || "-" },
                { title: t("agents.createdAt"), dataIndex: "createdAt", render: (v) => formatDateTime(v) },
                { title: t("agents.updatedAt"), dataIndex: "updatedAt", render: (v) => formatDateTime(v) },
                { title: t("agents.rotatedAt"), dataIndex: "rotatedAt", render: (v) => formatDateTime(v) },
                {
                  title: t("common.actions"),
                  render: (_: unknown, a) => (
                    <Space size={4} wrap>
                      <Button size="small" icon={<EditOutlined />} onClick={() => openEdit(a)}>
                        {t("common.edit")}
                      </Button>
                      <Button
                        size="small"
                        icon={<DownloadOutlined />}
                        loading={exportPackage.isPending}
                        onClick={() => confirmExportPackage(a)}
                      >
                        {t("agents.exportPackage")}
                      </Button>
                      <Button
                        size="small"
                        icon={<KeyOutlined />}
                        loading={rotateToken.isPending}
                        onClick={() => confirmRotate(a)}
                      >
                        {t("agents.rotate")}
                      </Button>
                      {a.disabled ? (
                        <Button
                          size="small"
                          icon={<CheckCircleOutlined />}
                          loading={setDisabled.isPending}
                          onClick={() => confirmToggle(a, false)}
                        >
                          {t("agents.actionEnable")}
                        </Button>
                      ) : (
                        <Button
                          size="small"
                          danger
                          icon={<StopOutlined />}
                          loading={setDisabled.isPending}
                          onClick={() => confirmToggle(a, true)}
                        >
                          {t("agents.actionOffline")}
                        </Button>
                      )}
                      <Button
                        size="small"
                        danger
                        icon={<DeleteOutlined />}
                        loading={deleteAgent.isPending}
                        onClick={() => confirmDelete(a)}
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
        title={editAgent ? t("agents.editAgent") : t("agents.newAgent")}
        width={860}
        onCancel={() => {
          setFormOpen(false);
          setEditAgent(null);
          form.resetFields();
        }}
        onOk={() => void handleSave()}
        okText={editAgent ? t("common.save") : t("common.create")}
        cancelText={t("common.cancel")}
        confirmLoading={createAgent.isPending || updateAgent.isPending}
        destroyOnHidden
      >
        <Form form={form} layout="vertical" requiredMark={false}>
          <Tabs
            tabPosition={modalTabPosition}
            activeKey={formTab}
            onChange={setFormTab}
            items={[
              {
                key: "basic",
                label: t("agents.formTabs.basic"),
                forceRender: true,
                children: (
                  <>
          <Form.Item
            label={t("agents.workerId")}
            name="worker_id"
            extra={editAgent ? undefined : t("agents.workerIdHint")}
            rules={[{ required: true, message: t("agents.requiredWorkerId") }]}
          >
            <Input
              disabled={Boolean(editAgent)}
              placeholder={t("agents.workerIdPlaceholder")}
              autoComplete="off"
            />
          </Form.Item>
          <Form.Item label={t("agents.name")} name="name">
            <Input placeholder={t("agents.namePlaceholder")} autoComplete="off" />
          </Form.Item>
          <Form.Item
            label={t("agents.role")}
            name="role"
            extra={t("agents.roleHint")}
            rules={[{ required: true, message: t("agents.requiredRole") }]}
          >
            <Select
              options={[
                { value: "viewer", label: `${t("agents.roleViewer")} (viewer)` },
                { value: "committer", label: `${t("agents.roleCommitter")} (committer)` },
              ]}
            />
          </Form.Item>
          <Form.Item
            label={t("agents.projects")}
            name="projects"
            extra={t("agents.projectsHint")}
          >
            <Select
              mode="multiple"
              allowClear
              optionFilterProp="label"
              loading={projects.isFetching}
              placeholder={t("agents.projectsPlaceholder")}
              options={(projects.data?.projects ?? []).map((p) => ({
                value: p.id,
                label: p.name ? `${p.id} · ${p.name}` : p.id,
              }))}
            />
          </Form.Item>
          <Form.Item label={t("agents.model")} name="model" extra={t("agents.modelHint")}>
            <Input placeholder={t("agents.modelPlaceholder")} autoComplete="off" />
          </Form.Item>
                  </>
                ),
              },
              {
                key: "mcp",
                label: t("agents.formTabs.mcp"),
                forceRender: true,
                children: (
                  <>
                    <Typography.Paragraph type="secondary" style={{ fontSize: 12, margin: "0 0 12px" }}>
                      {t("agents.mcpHint")}
                    </Typography.Paragraph>
                    {!editAgent ? (
                      <Alert
                        type="info"
                        showIcon
                        style={{ marginBottom: 12 }}
                        message={t("agents.mcpSyncSaveFirst")}
                      />
                    ) : null}
                    <Form.Item name="mcp_enabled" valuePropName="checked">
                      <Checkbox>{t("agents.mcpEnabled")}</Checkbox>
                    </Form.Item>
                    <Form.Item label={t("agents.mcpServerName")} name="mcp_server_name" extra={t("agents.mcpServerNameHint")}>
                      <Input placeholder="forgeagent-gitea" autoComplete="off" />
                    </Form.Item>
                    <Form.Item label={t("agents.mcpUrl")} name="mcp_url" extra={t("agents.mcpUrlHint")}>
                      <Input placeholder="http://127.0.0.1:18080/mcp" autoComplete="off" />
                    </Form.Item>
                    <Form.Item
                      label={t("agents.mcpToken")}
                      name="mcp_token"
                      extra={
                        editAgent?.settings?.mcp?.tokenSet
                          ? t("agents.mcpTokenKeepHint")
                          : t("agents.mcpTokenHint")
                      }
                    >
                      <Input.Password autoComplete="new-password" placeholder={t("agents.mcpTokenPlaceholder")} />
                    </Form.Item>
                    {editAgent?.settings?.mcp?.tokenSet ? (
                      <Form.Item name="mcp_clear_token" valuePropName="checked">
                        <Checkbox>{t("agents.mcpClearToken")}</Checkbox>
                      </Form.Item>
                    ) : null}
                    <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", margin: "4px 0 6px" }}>
                      <Typography.Text strong>{t("agents.mcpToolsListTitle")}</Typography.Text>
                      <Button
                        type="link"
                        size="small"
                        icon={<ReloadOutlined />}
                        loading={probeMcp.isPending}
                        disabled={!editAgent || !editAgent.settings?.mcp?.url}
                        onClick={() => editAgent && probeMcp.mutate(editAgent.workerId)}
                        style={{ paddingInline: 0 }}
                      >
                        {t("agents.mcpRefreshTools")}
                      </Button>
                    </div>
                    <div style={{ marginBottom: 8, fontSize: 12, color: "rgba(0,0,0,.45)" }}>
                      {mcpToolsSynced
                        ? t("agents.mcpToolsSyncedMeta", {
                            count: mcpTools.length,
                            server: mcpServerName || editAgent?.settings?.mcp?.serverName || "forgeagent-gitea",
                            time: mcpSyncedAt ? formatDateTime(mcpSyncedAt) : "-",
                          })
                        : t("agents.mcpToolsDefault", { count: defaultMcpTools.length })}
                    </div>
                    {mcpProbeError ? (
                      <Alert
                        type="warning"
                        showIcon
                        style={{ marginBottom: 10 }}
                        message={t("agents.mcpSyncFailed")}
                        description={mcpProbeError}
                      />
                    ) : null}
                    <Form.Item name="mcp_allowed_tools" extra={t("agents.mcpAllowedToolsHint")} style={{ marginBottom: 12 }}>
                      <McpToolPicker
                        tools={mcpToolCatalog}
                        readOnlyLabel={t("agents.mcpToolReadOnly")}
                        notReadOnlyLabel={t("agents.mcpToolNotReadOnly")}
                        emptyLabel={t("agents.mcpToolsEmpty")}
                      />
                    </Form.Item>
                  </>
                ),
              },
              {
                key: "guardrails",
                label: t("agents.formTabs.guardrails"),
                forceRender: true,
                children: (
                  <>
          <Typography.Paragraph type="secondary" style={{ fontSize: 12, margin: "0 0 12px" }}>
            {t("agents.guardrailsHint")}
          </Typography.Paragraph>
          <Form.Item name="guardrails_enabled" valuePropName="checked">
            <Checkbox>{t("agents.guardrailsEnabled")}</Checkbox>
          </Form.Item>
          <Space wrap size={16} align="start">
            <Form.Item label={t("agents.guardrailsMaxConcurrent")} name="guardrails_max_concurrent">
              <InputNumber min={1} max={64} style={{ width: 180 }} />
            </Form.Item>
            <Form.Item label={t("agents.guardrailsMinInterval")} name="guardrails_min_interval">
              <Input placeholder="30s" style={{ width: 180 }} />
            </Form.Item>
            <Form.Item label={t("agents.guardrailsMaxPerMinute")} name="guardrails_max_per_minute">
              <InputNumber min={1} max={100000} style={{ width: 180 }} />
            </Form.Item>
            <Form.Item label={t("agents.guardrailsMaxPerDay")} name="guardrails_max_per_day">
              <InputNumber min={1} max={10000000} style={{ width: 180 }} />
            </Form.Item>
            <Form.Item label={t("agents.guardrailsMaxFailures")} name="guardrails_max_failures">
              <InputNumber min={1} max={1000} style={{ width: 180 }} />
            </Form.Item>
            <Form.Item label={t("agents.guardrailsCooldown")} name="guardrails_cooldown">
              <Input placeholder="10m" style={{ width: 180 }} />
            </Form.Item>
          </Space>
                  </>
                ),
              },
            ]}
          />
        </Form>
      </Modal>

      <Modal
        open={Boolean(tokenReveal)}
        title={t("agents.tokenOnceTitle", { id: revealAgent?.workerId ?? "" })}
        width={760}
        onCancel={() => setTokenReveal(null)}
        footer={[
          <Button
            key="download"
            type="primary"
            icon={<DownloadOutlined />}
            onClick={() => revealAgent && tokenReveal && downloadPackage(revealAgent, tokenReveal.token)}
          >
            {t("agents.downloadPackage")}
          </Button>,
          <Button key="copy-config" icon={<CopyOutlined />} onClick={() => void copyText(configText)}>
            {t("agents.copyConfig")}
          </Button>,
          <Button key="close" onClick={() => setTokenReveal(null)}>
            {t("agents.close")}
          </Button>,
        ]}
        destroyOnHidden
      >
        <Alert
          type="warning"
          showIcon
          message={t("agents.tokenOnceWarning")}
          style={{ marginBottom: 12 }}
        />
        <Typography.Text strong>{t("agents.tokenLabel")}</Typography.Text>
        <Input.TextArea
          readOnly
          value={tokenReveal?.token ?? ""}
          autoSize={{ minRows: 2, maxRows: 3 }}
          style={{ margin: "6px 0 8px", fontFamily: "monospace" }}
        />
        <Space style={{ marginBottom: 12 }}>
          <Button
            icon={<CopyOutlined />}
            onClick={() => tokenReveal && void copyText(tokenReveal.token)}
          >
            {t("agents.copyToken")}
          </Button>
          <Typography.Text type="secondary">
            {t("agents.tokenEnvHint", {
              env: revealAgent?.tokenEnv || "FORGEAGENT_WORKER_TOKEN",
            })}
          </Typography.Text>
        </Space>
        <Typography.Text strong>{t("agents.exportConfig")}</Typography.Text>
        <Typography.Paragraph type="secondary" style={{ margin: "4px 0 6px" }}>
          {t("agents.exportConfigHint")}
        </Typography.Paragraph>
        <Input.TextArea
          readOnly
          value={configText}
          autoSize={{ minRows: 14, maxRows: 20 }}
          style={{ fontFamily: "monospace", fontSize: 12 }}
        />
      </Modal>
    </div>
  );
}
