import { ExportOutlined, EyeOutlined, PlayCircleOutlined, SearchOutlined } from "@ant-design/icons";
import { Alert, App, Button, Card, Descriptions, Drawer, Input, Select, Space, Table, Tabs, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { useLocation, useNavigate } from "react-router";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { eventClient, projectClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery, uniqueSorted } from "../lib/filter";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import { DeliveryHistoryTab } from "./DeliveryHistoryTab";
import { IgnoredReceiptsPanel } from "./IgnoredReceiptsPanel";
import type { HookEvent } from "../gen/forgeagent/v1/delivery_pb";

function statusColor(status: string): string {
  if (status === "accepted") return "success";
  if (status === "ignored" || status === "duplicate") return "warning";
  return "error";
}

function processingStateColor(state: string): string {
  if (state === "success") return "success";
  if (state === "processing") return "processing";
  if (state === "queued") return "default";
  if (state === "offline") return "warning";
  return "error";
}

export function DeliveriesPage() {
  const { t } = useTranslation();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const location = useLocation();
  const navigate = useNavigate();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const [activeTab, setActiveTab] = useState("active");
  const [query, setQuery] = useState("");
  const [projectFilter, setProjectFilter] = useState<string | undefined>();
  const [statusFilter, setStatusFilter] = useState<string | undefined>("accepted");
  const [processingStateFilter, setProcessingStateFilter] = useState<string | undefined>();
  const [detail, setDetail] = useState<HookEvent | null>(null);
  const events = useQuery({
    queryKey: ["events"],
    queryFn: () => eventClient.listEvents({ limit: 200 }),
    ...pollQuery(POLL_FAST_MS),
  });
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => projectClient.listProjects({}),
    staleTime: 60_000,
  });
  const projectById = useMemo(
    () => new Map((projects.data?.projects ?? []).map((p) => [p.id, p])),
    [projects.data],
  );
  const giteaMessageURL = (ev: HookEvent) => {
    if (ev.url) return ev.url;
    const project = projectById.get(ev.project);
    if (!project?.giteaUrl || !project.repo || !ev.number) return "";
    const base = `${project.giteaUrl.replace(/\/+$/, "")}/${project.repo}`;
    const path = ev.domain === "pr" ? `/pulls/${ev.number}` : `/issues/${ev.number}`;
    return `${base}${path}`;
  };
  const giteaWebhookURL = (projectId: string) => {
    const project = projectById.get(projectId);
    if (!project?.giteaUrl || !project.repo) return "";
    return `${project.giteaUrl.replace(/\/+$/, "")}/${project.repo}/settings/hooks`;
  };
  const replay = useMutation({
    mutationFn: (ev: HookEvent) =>
      eventClient.replayEvent({
        project: ev.project,
        domain: ev.domain,
        number: ev.number,
        kind: ev.kind || "comment",
        action: ev.action || "created",
        actor: ev.actor,
        url: ev.url,
        delivery: ev.delivery,
      }),
    onSuccess: async (res) => {
      message.success(t("deliveries.replayDone", { delivery: res.delivery, subject: res.subject }));
      await queryClient.invalidateQueries({ queryKey: ["events"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const searchParams = useMemo(() => new URLSearchParams(location.search), [location.search]);
  const scopedWorker = searchParams.get("worker") ?? "";
  const scopedProjects = useMemo(
    () =>
      (searchParams.get("projects") ?? "")
        .split(",")
        .map((value) => value.trim())
        .filter(Boolean),
    [searchParams],
  );
  const rows = events.data?.events ?? [];
  const scopedAllRows = useMemo(
    () =>
      rows.filter((ev) => {
        if (scopedProjects.length && !scopedProjects.includes(ev.project)) return false;
        if (scopedWorker && ev.workerId !== scopedWorker) return false;
        return true;
      }),
    [rows, scopedProjects, scopedWorker],
  );
  const scopedRows = useMemo(
    () =>
      scopedAllRows.filter((ev) => {
        // The active tab only shows in-flight deliveries; terminal records
        // move to the persistent History tab.
        if (ev.status !== "accepted") return false;
        if (ev.processingState === "success") return false;
        if (ev.workerErrorSource === "dlq") return false;
        return true;
      }),
    [scopedAllRows],
  );
  const receiptRows = useMemo(
    () => scopedAllRows.filter((ev) => ev.status !== "accepted"),
    [scopedAllRows],
  );
  const receiptStatusLabel = (status: string) => {
    switch (status) {
      case "ignored":
        return t("deliveries.statusIgnored");
      case "duplicate":
        return t("deliveries.statusDuplicate");
      case "rejected":
        return t("deliveries.receiptStatusRejected");
      case "invalid":
        return t("deliveries.receiptStatusInvalid");
      case "error":
        return t("deliveries.receiptStatusError");
      default:
        return status || "-";
    }
  };
  const receiptReasonLabel = (reason: string) => {
    const r = (reason || "").toLowerCase();
    if (!r) return "-";
    if (r.includes("bot account")) return t("deliveries.reasonBotAccount");
    if (r.includes("project paused")) return t("deliveries.reasonProjectPaused");
    if (r.includes("already accepted")) return t("deliveries.reasonDuplicate");
    if (r.includes("invalid signature")) return t("deliveries.reasonInvalidSignature");
    if (r.includes("repository mismatch")) return t("deliveries.reasonRepositoryMismatch");
    if (r.includes("unsupported event type")) return t("deliveries.reasonUnsupportedEvent");
    if (r.includes("unsupported comment action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("unsupported review action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("unsupported review comment action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("unsupported label action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("unsupported assign action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("unsupported issue action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("unsupported pull_request action")) return t("deliveries.reasonUnsupportedAction");
    if (r.includes("missing x-gitea-delivery")) return t("deliveries.reasonMissingDelivery");
    if (r.includes("invalid webhook payload")) return t("deliveries.reasonInvalidPayload");
    if (r.includes("failed to publish")) return t("deliveries.reasonPublishFailed");
    return reason;
  };
  const projectOptions = useMemo(
    () => uniqueSorted(scopedRows.map((ev) => ev.project)).map((value) => ({ value, label: value })),
    [scopedRows],
  );
  const statusOptions = useMemo(
    () => uniqueSorted(scopedRows.map((ev) => ev.status)).map((value) => ({ value, label: value })),
    [scopedRows],
  );
  const processingStateLabel = (state: string) => {
    switch (state) {
      case "processing":
        return t("deliveries.stateProcessing");
      case "success":
        return t("deliveries.stateSuccess");
      case "error":
        return t("deliveries.stateError");
      case "queued":
        return t("deliveries.stateQueued");
      case "offline":
        return t("deliveries.workerOffline");
      case "unassigned":
        return t("deliveries.workerUnassigned");
      default:
        return state || "-";
    }
  };
  const processingStateOptions = useMemo(
    () =>
      uniqueSorted(scopedRows.map((ev) => ev.processingState))
        .filter(Boolean)
        .map((value) => ({ value, label: processingStateLabel(value) })),
    // processingStateLabel depends only on the stable translation function.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [scopedRows, t],
  );
  const filtered = useMemo(
    () =>
      scopedRows.filter(
        (ev) =>
          (!projectFilter || ev.project === projectFilter) &&
          (!statusFilter || ev.status === statusFilter) &&
          (!processingStateFilter || ev.processingState === processingStateFilter) &&
          matchesQuery(
            query,
            ev.project,
            ev.event,
            ev.delivery,
            ev.actor,
            ev.workerId,
            ev.domain,
            ev.number,
            ev.kind,
            ev.action,
            ev.status,
            ev.reason,
            ev.processingState,
            ev.workerError,
          ),
      ),
    [processingStateFilter, projectFilter, query, scopedRows, statusFilter],
  );
  const hasFilters = Boolean(query.trim() || projectFilter || statusFilter || processingStateFilter);
  const clearFilters = () => {
    setQuery("");
    setProjectFilter(undefined);
    setStatusFilter(undefined);
    setProcessingStateFilter(undefined);
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("deliveries.title")}</h2>
          <p className="page-subtitle">{t("deliveries.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_FAST_MS}
          updatedAt={events.dataUpdatedAt}
          loading={events.isFetching}
          onRefresh={() => events.refetch()}
        />
      </div>
      <Card>
        <Tabs
          activeKey={activeTab}
          onChange={setActiveTab}
          items={[
            {
              key: "active",
              label: `${t("deliveries.activeTab")}（${scopedRows.length}）`,
              children: (
                <AsyncView
                  query={events}
                  isEmpty={(d) => d.events.length === 0}
                  emptyTitle={t("deliveries.empty")}
                  onRetry={() => void events.refetch()}
                  retrying={events.isFetching}
                >
                  {() => (
                    <>
              {scopedWorker || scopedProjects.length > 0 ? (
                <Alert
                  type="info"
                  showIcon
                  style={{ marginBottom: 16 }}
                  message={t("deliveries.workerScope", {
                    worker: scopedWorker || "-",
                    projects: scopedProjects.join(", ") || t("deliveries.allProjects"),
                  })}
                  action={
                    <Button size="small" onClick={() => navigate("/deliveries", { replace: true })}>
                      {t("deliveries.clearWorkerScope")}
                    </Button>
                  }
                />
              ) : null}
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("deliveries.searchPlaceholder")}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                <Select
                  allowClear
                  placeholder={t("deliveries.allProjects")}
                  value={projectFilter}
                  onChange={setProjectFilter}
                  options={projectOptions}
                  style={{ width: 160 }}
                />
                <Select
                  allowClear
                  placeholder={t("deliveries.allStatuses")}
                  value={statusFilter}
                  onChange={setStatusFilter}
                  options={statusOptions}
                  style={{ width: 160 }}
                />
                <Select
                  allowClear
                  placeholder={t("deliveries.allProcessingStates")}
                  value={processingStateFilter}
                  onChange={setProcessingStateFilter}
                  options={processingStateOptions}
                  style={{ width: 170 }}
                />
                <Button onClick={clearFilters} disabled={!hasFilters}>
                  {t("common.clearFilters")}
                </Button>
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filtered.length })}
                </Typography.Text>
              </Space>
              <Table<HookEvent>
                rowKey={(ev) => `${ev.delivery}:${ev.time}`}
                size="small"
                pagination={{
                  pageSize: 50,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{ emptyText: hasFilters ? t("deliveries.emptyFiltered") : t("common.empty") }}
                dataSource={filtered}
                scroll={{ x: 1570 }}
                columns={[
                  { title: t("deliveries.time"), dataIndex: "time", width: 190, render: (v) => formatDateTime(v) },
                  { title: t("deliveries.project"), dataIndex: "project", width: 110 },
                  { title: t("deliveries.event"), dataIndex: "event", width: 150 },
                  {
                    title: t("deliveries.delivery"),
                    dataIndex: "delivery",
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                  {
                    title: t("deliveries.status"),
                    dataIndex: "status",
                    render: (v: string) => <Tag color={statusColor(v)}>{v}</Tag>,
                  },
                  {
                    title: t("deliveries.processingState"),
                    dataIndex: "processingState",
                    width: 140,
                    render: (v: string) => {
                      if (!v) return "-";
                      return <Tag color={processingStateColor(v)}>{processingStateLabel(v)}</Tag>;
                    },
                  },
                  {
                    title: t("deliveries.worker"),
                    dataIndex: "workerId",
                    width: 110,
                    render: (v: string) => (v ? <span className="mono">{v}</span> : "-"),
                  },
                  {
                    title: t("deliveries.resource"),
                    width: 140,
                    render: (_: unknown, ev) => {
                      const label = ev.domain && ev.number ? `${ev.domain} #${ev.number}` : "";
                      if (ev.url && label) {
                        return (
                          <a href={ev.url} target="_blank" rel="noreferrer" title={t("deliveries.openMessage")}>
                            {label}
                            <ExportOutlined style={{ marginLeft: 4, fontSize: 11 }} />
                          </a>
                        );
                      }
                      return label || "-";
                    },
                  },
                  { title: t("deliveries.actor"), dataIndex: "actor", render: (v) => v || "-" },
                  { title: t("deliveries.reason"), dataIndex: "reason", render: (v) => v || "-" },
                  {
                    title: t("common.actions"),
                    fixed: "right",
                    width: 200,
                    render: (_: unknown, ev) => (
                      <Space size={4}>
                        <Button size="small" icon={<EyeOutlined />} onClick={() => setDetail(ev)}>
                          {t("common.details")}
                        </Button>
                        <Button
                          size="small"
                          icon={<PlayCircleOutlined />}
                          title={t("deliveries.replayCurrentStateHint")}
                          disabled={!canOperator || !ev.project || !ev.domain || !ev.number}
                          loading={replay.isPending}
                          onClick={() => replay.mutate(ev)}
                        >
                          {t("deliveries.replay")}
                        </Button>
                      </Space>
                    ),
                  },
                ]}
              />
            </>
                  )}
                </AsyncView>
              ),
            },
            {
              key: "receipts",
              label: `${t("deliveries.receiptsTab")}（${receiptRows.length}）`,
              children: (
                <AsyncView
                  query={events}
                  isEmpty={() => receiptRows.length === 0}
                  emptyTitle={t("deliveries.receiptsEmpty")}
                  onRetry={() => void events.refetch()}
                  retrying={events.isFetching}
                >
                  {() => (
                    <>
                      <IgnoredReceiptsPanel canOperator={canOperator} />
                      <Alert
                        type="info"
                        showIcon
                        style={{ marginBottom: 16 }}
                        message={t("deliveries.receiptsSubtitle")}
                      />
                      <Table<HookEvent>
                        rowKey={(ev) => `${ev.delivery}:${ev.time}`}
                        size="small"
                        pagination={{
                          pageSize: 50,
                          showSizeChanger: true,
                          showTotal: (total) => t("common.totalItems", { total }),
                        }}
                        locale={{ emptyText: t("deliveries.receiptsEmpty") }}
                        dataSource={receiptRows}
                        scroll={{ x: 900 }}
                        columns={[
                          {
                            title: t("deliveries.time"),
                            dataIndex: "time",
                            width: 190,
                            render: (v: string) => formatDateTime(v),
                          },
                          { title: t("deliveries.project"), dataIndex: "project", width: 110 },
                          {
                            title: t("deliveries.delivery"),
                            dataIndex: "delivery",
                            render: (v: string) => <span className="mono">{v || "-"}</span>,
                          },
                          {
                            title: t("deliveries.event"),
                            dataIndex: "event",
                            width: 150,
                            render: (v: string) => v || "-",
                          },
                          {
                            title: t("deliveries.status"),
                            dataIndex: "status",
                            width: 100,
                            render: (v: string) => (
                              <Tag color={statusColor(v)}>{receiptStatusLabel(v)}</Tag>
                            ),
                          },
                          {
                            title: t("deliveries.reason"),
                            dataIndex: "reason",
                            render: (v: string) => receiptReasonLabel(v),
                          },
                          {
                            title: t("deliveries.actor"),
                            dataIndex: "actor",
                            width: 120,
                            render: (v: string) => v || "-",
                          },
                        ]}
                      />
                    </>
                  )}
                </AsyncView>
              ),
            },
            {
              key: "history",
              label: t("deliveries.historyTab"),
              children: <DeliveryHistoryTab />,
            },
          ]}
        />
      </Card>

      <Drawer
        open={detail !== null}
        onClose={() => setDetail(null)}
        title={t("deliveries.detailTitle")}
        width="min(560px, 100vw)"
        extra={
          detail ? (
            <Space size={6} wrap>
              {giteaMessageURL(detail) ? (
                <Button
                  size="small"
                  icon={<ExportOutlined />}
                  href={giteaMessageURL(detail)}
                  target="_blank"
                  rel="noreferrer"
                >
                  {t("deliveries.openMessageShort")}
                </Button>
              ) : null}
              {giteaWebhookURL(detail.project) ? (
                <Button
                  size="small"
                  icon={<ExportOutlined />}
                  href={giteaWebhookURL(detail.project)}
                  target="_blank"
                  rel="noreferrer"
                  title={t("deliveries.openGiteaWebhookHint")}
                >
                  {t("deliveries.openGiteaWebhook")}
                </Button>
              ) : null}
              <Button
                size="small"
                icon={<PlayCircleOutlined />}
                disabled={!canOperator || !detail.project || !detail.domain || !detail.number}
                loading={replay.isPending}
                onClick={() => replay.mutate(detail)}
              >
                {t("deliveries.replay")}
              </Button>
            </Space>
          ) : null
        }
      >
        {detail ? (
          <Descriptions size="small" column={1} bordered>
            <Descriptions.Item label={t("deliveries.time")}>{formatDateTime(detail.time)}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.project")}>{detail.project || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.worker")}>
              {detail.workerId ? <span className="mono">{detail.workerId}</span> : "-"}
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.event")}>{detail.event || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.resource")}>
              {detail.domain && detail.number ? (
                detail.url ? (
                  <a href={detail.url} target="_blank" rel="noreferrer" title={t("deliveries.openMessage")}>
                    {detail.domain} #{detail.number}
                    <ExportOutlined style={{ marginLeft: 4, fontSize: 11 }} />
                  </a>
                ) : (
                  `${detail.domain} #${detail.number}`
                )
              ) : (
                "-"
              )}
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.status")}>
              <Tag color={statusColor(detail.status)}>{detail.status || "-"}</Tag>
            </Descriptions.Item>
            {detail.processingState ? (
              <Descriptions.Item label={t("deliveries.processingState")}>
                <Tag color={processingStateColor(detail.processingState)}>
                  {processingStateLabel(detail.processingState)}
                </Tag>
              </Descriptions.Item>
            ) : null}
            {detail.workerError ? (
              <Descriptions.Item label={t("deliveries.workerError")}>
                <div style={{ whiteSpace: "pre-wrap", wordBreak: "break-word" }}>{detail.workerError}</div>
                {detail.workerErrorSource ? (
                  <Tag color={detail.workerErrorSource === "dlq" ? "error" : "warning"} style={{ marginTop: 8 }}>
                    {detail.workerErrorSource === "dlq"
                      ? t("deliveries.errorSourceDlq")
                      : t("deliveries.errorSourceWorker")}
                  </Tag>
                ) : null}
              </Descriptions.Item>
            ) : null}
            {detail.workerErrorAt ? (
              <Descriptions.Item label={t("deliveries.workerErrorAt")}>
                {formatDateTime(detail.workerErrorAt)}
              </Descriptions.Item>
            ) : null}
            <Descriptions.Item label={t("deliveries.reason")}>{detail.reason || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.delivery")}>
              <Typography.Text className="mono" copyable>
                {detail.delivery || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.subject")}>
              <Typography.Text className="mono" copyable>
                {detail.subject || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.actor")}>{detail.actor || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.giteaEntry")}>
              <Space size={12} wrap>
                {giteaMessageURL(detail) ? (
                  <a href={giteaMessageURL(detail)} target="_blank" rel="noreferrer">
                    {t("deliveries.openMessageShort")}
                  </a>
                ) : null}
                {giteaWebhookURL(detail.project) ? (
                  <a
                    href={giteaWebhookURL(detail.project)}
                    target="_blank"
                    rel="noreferrer"
                    title={t("deliveries.openGiteaWebhookHint")}
                  >
                    {t("deliveries.openGiteaWebhook")}
                  </a>
                ) : null}
                {!giteaMessageURL(detail) && !giteaWebhookURL(detail.project) ? "-" : null}
              </Space>
            </Descriptions.Item>
          </Descriptions>
        ) : null}
      </Drawer>
    </div>
  );
}
