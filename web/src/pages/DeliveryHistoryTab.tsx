import { ExportOutlined, EyeOutlined, PlayCircleOutlined, SearchOutlined } from "@ant-design/icons";
import { Alert, App, Button, Descriptions, Drawer, Input, Select, Space, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { deliveryClient, projectClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery, uniqueSorted } from "../lib/filter";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { DeliveryAttempt, DeliveryRecord } from "../gen/forgeagent/v1/delivery_pb";

function historyStatusColor(status: string): string {
  switch (status) {
    case "success":
      return "success";
    case "failed":
    case "dlq":
      return "error";
    case "ignored":
    case "duplicate":
      return "warning";
    case "queued":
    case "processing":
      return "processing";
    default:
      return "default";
  }
}

export function DeliveryHistoryTab() {
  const { t } = useTranslation();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const [query, setQuery] = useState("");
  const [projectFilter, setProjectFilter] = useState<string | undefined>();
  const [statusFilter, setStatusFilter] = useState<string | undefined>();
  const [detail, setDetail] = useState<DeliveryRecord | null>(null);

  const history = useQuery({
    queryKey: ["deliveries-history"],
    queryFn: () => deliveryClient.listDeliveries({ limit: 200 }),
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
  const detailQuery = useQuery({
    queryKey: ["delivery-history-detail", detail?.project, detail?.delivery],
    queryFn: () =>
      deliveryClient.getDelivery({ project: detail!.project, delivery: detail!.delivery }),
    enabled: detail !== null,
    ...pollQuery(POLL_FAST_MS),
  });
  const replay = useMutation({
    mutationFn: (rec: DeliveryRecord) =>
      deliveryClient.replayDelivery({ project: rec.project, delivery: rec.delivery }),
    onSuccess: async (res) => {
      message.success(
        t("deliveries.historyReplayDone", { delivery: res.delivery, subject: res.subject }),
      );
      await queryClient.invalidateQueries({ queryKey: ["deliveries-history"] });
      await queryClient.invalidateQueries({ queryKey: ["delivery-history-detail"] });
      await queryClient.invalidateQueries({ queryKey: ["events"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const statusLabel = (status: string) => {
    switch (status) {
      case "success":
        return t("deliveries.statusSuccess");
      case "skipped":
        return t("deliveries.statusSkipped");
      case "failed":
        return t("deliveries.statusFailed");
      case "dlq":
        return t("deliveries.statusDlq");
      case "ignored":
        return t("deliveries.statusIgnored");
      case "duplicate":
        return t("deliveries.statusDuplicate");
      case "queued":
        return t("deliveries.statusQueued");
      case "processing":
        return t("deliveries.statusProcessing");
      default:
        return status || "-";
    }
  };
  const skipReasonLabel = (reason: string) => {
    switch (reason) {
      case "not_triggered":
        return t("deliveries.reasonNotTriggered");
      case "project_paused":
        return t("deliveries.reasonProjectPaused");
      case "repo_mismatch":
        return t("deliveries.reasonRepoMismatch");
      case "resource_not_found":
        return t("deliveries.reasonResourceNotFound");
      case "unconfigured_project":
        return t("deliveries.reasonUnconfiguredProject");
      case "workflow_handled":
        return t("deliveries.reasonWorkflowHandled");
      case "coalesced":
        return t("deliveries.reasonCoalesced");
      case "handled_without_reply":
        return t("deliveries.reasonHandledWithoutReply");
      default:
        return reason || "-";
    }
  };
  const triggerLabel = (trigger: string) => {
    switch (trigger) {
      case "initial":
        return t("deliveries.triggerInitial");
      case "manual_replay":
        return t("deliveries.triggerManualReplay");
      case "dlq_replay":
        return t("deliveries.triggerDlqReplay");
      default:
        return trigger || "-";
    }
  };
  const replyURL = (rec: DeliveryRecord, commentId: bigint) => {
    if (!commentId) return "";
    const project = projectById.get(rec.project);
    if (!project?.giteaUrl || !project.repo || !rec.number) return "";
    const base = `${project.giteaUrl.replace(/\/+$/, "")}/${project.repo}`;
    const path = rec.domain === "pr" ? `/pulls/${rec.number}` : `/issues/${rec.number}`;
    return `${base}${path}#issuecomment-${commentId.toString()}`;
  };


  const rows = history.data?.deliveries ?? [];
  const available = history.data?.available ?? false;
  const projectOptions = useMemo(
    () => uniqueSorted(rows.map((r) => r.project)).map((value) => ({ value, label: value })),
    [rows],
  );
  const statusOptions = useMemo(
    () =>
      uniqueSorted(rows.map((r) => r.status))
        .filter(Boolean)
        .map((value) => ({ value, label: statusLabel(value) })),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [rows, t],
  );
  const filtered = useMemo(
    () =>
      rows.filter(
        (rec) =>
          (!projectFilter || rec.project === projectFilter) &&
          (!statusFilter || rec.status === statusFilter) &&
          matchesQuery(
            query,
            rec.project,
            rec.delivery,
            rec.repo,
            rec.domain,
            rec.number,
            rec.kind,
            rec.action,
            rec.actor,
            rec.workerId,
            rec.status,
          ),
      ),
    [projectFilter, query, rows, statusFilter],
  );
  const hasFilters = Boolean(query.trim() || projectFilter || statusFilter);
  const clearFilters = () => {
    setQuery("");
    setProjectFilter(undefined);
    setStatusFilter(undefined);
  };
  const detailRecord = detailQuery.data?.delivery ?? detail;
  const detailAttempts = detailQuery.data?.delivery?.attempts ?? detailRecord?.attempts ?? [];
  const detailReplayInProgress =
    detailRecord?.replayInProgress ||
    detailAttempts.some((a) => ["queued", "processing", "running", "replaying"].includes(a.status));

  return (
    <div>
      <div className="table-toolbar" style={{ marginBottom: 12 }}>
        <Typography.Text type="secondary">{t("deliveries.historySubtitle")}</Typography.Text>
      </div>
      {history.data && !available ? (
        <Alert type="info" showIcon message={t("deliveries.historyUnavailable")} />
      ) : (
        <AsyncView
          query={history}
          isEmpty={(d) => d.available && (d.deliveries?.length ?? 0) === 0}
          emptyTitle={t("deliveries.historyEmpty")}
          onRetry={() => void history.refetch()}
          retrying={history.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("deliveries.historySearchPlaceholder")}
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
                <Button onClick={clearFilters} disabled={!hasFilters}>
                  {t("common.clearFilters")}
                </Button>
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filtered.length })}
                </Typography.Text>
              </Space>
              <Table<DeliveryRecord>
                rowKey={(rec) => `${rec.project}:${rec.delivery}`}
                size="small"
                pagination={{
                  pageSize: 50,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{
                  emptyText: hasFilters ? t("deliveries.emptyFiltered") : t("common.empty"),
                }}
                dataSource={filtered}
                scroll={{ x: 1500 }}
                columns={[
                  {
                    title: t("deliveries.receivedAt"),
                    dataIndex: "receivedAt",
                    width: 180,
                    render: (v: string) => formatDateTime(v),
                  },
                  { title: t("deliveries.project"), dataIndex: "project", width: 110 },
                  {
                    title: t("deliveries.resource"),
                    width: 140,
                    render: (_: unknown, rec) => {
                      const label = rec.domain && rec.number ? `${rec.domain} #${rec.number}` : "";
                      if (rec.url && label) {
                        return (
                          <a href={rec.url} target="_blank" rel="noreferrer" title={rec.url}>
                            {label}
                            <ExportOutlined style={{ marginLeft: 4, fontSize: 11 }} />
                          </a>
                        );
                      }
                      return label || "-";
                    },
                  },
                  {
                    title: t("deliveries.status"),
                    dataIndex: "status",
                    width: 130,
                    render: (v: string, rec) => (
                      <Space size={4} wrap>
                        <Tag color={historyStatusColor(v)}>{statusLabel(v)}</Tag>
                        {rec.reason ? (
                          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                            {skipReasonLabel(rec.reason)}
                          </Typography.Text>
                        ) : null}
                        {rec.replayInProgress ? (
                          <Tag color="processing">{t("deliveries.replayInProgress")}</Tag>
                        ) : null}
                      </Space>
                    ),
                  },
                  {
                    title: t("deliveries.worker"),
                    dataIndex: "workerId",
                    width: 100,
                    render: (v: string) => (v ? <span className="mono">{v}</span> : "-"),
                  },
                  {
                    title: t("deliveries.replyComment"),
                    dataIndex: "replyCommentId",
                    width: 110,
                    render: (v: bigint, rec) => {
                      if (!v) return "-";
                      const href = replyURL(rec, v);
                      return href ? (
                        <a href={href} target="_blank" rel="noreferrer" title={t("deliveries.openReply")}>
                          #{v.toString()}
                        </a>
                      ) : (
                        `#${v.toString()}`
                      );
                    },
                  },
                  {
                    title: t("deliveries.replayCount"),
                    dataIndex: "replayCount",
                    width: 90,
                    align: "right",
                  },
                  {
                    title: t("deliveries.lastProcessed"),
                    dataIndex: "lastProcessedAt",
                    width: 180,
                    render: (v: string) => (v ? formatDateTime(v) : "-"),
                  },
                  {
                    title: t("common.actions"),
                    fixed: "right",
                    width: 190,
                    render: (_: unknown, rec) => (
                      <Space size={4}>
                        <Button size="small" icon={<EyeOutlined />} onClick={() => setDetail(rec)}>
                          {t("common.details")}
                        </Button>
                        <Button
                          size="small"
                          icon={<PlayCircleOutlined />}
                          title={t("deliveries.replayCurrentStateHint")}
                          disabled={!canOperator || rec.replayInProgress}
                          loading={replay.isPending && replay.variables?.delivery === rec.delivery}
                          onClick={() => replay.mutate(rec)}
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
      )}

      <Drawer
        open={detail !== null}
        onClose={() => setDetail(null)}
        title={t("deliveries.historyDetailTitle")}
        width="min(760px, 100vw)"
        extra={
          detailRecord ? (
            <Space size={6} wrap>
              <Button
                size="small"
                icon={<PlayCircleOutlined />}
                title={t("deliveries.replayCurrentStateHint")}
                disabled={!canOperator || detailReplayInProgress}
                loading={replay.isPending}
                onClick={() => replay.mutate(detailRecord)}
              >
                {t("deliveries.replay")}
              </Button>
            </Space>
          ) : null
        }
      >
        {detailRecord ? (
          <>
            <Alert
              type="info"
              showIcon
              style={{ marginBottom: 16 }}
              message={t("deliveries.replayCurrentStateHint")}
            />
            <Descriptions size="small" column={1} bordered style={{ marginBottom: 16 }}>
              <Descriptions.Item label={t("deliveries.delivery")}>
                <Typography.Text className="mono" copyable>
                  {detailRecord.delivery}
                </Typography.Text>
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.project")}>{detailRecord.project}</Descriptions.Item>
              <Descriptions.Item label={t("deliveries.resource")}>
                {detailRecord.domain && detailRecord.number && detailRecord.url ? (
                  <a href={detailRecord.url} target="_blank" rel="noreferrer" title={detailRecord.url}>
                    {detailRecord.domain} #{detailRecord.number}
                    <ExportOutlined style={{ marginLeft: 4, fontSize: 11 }} />
                  </a>
                ) : (
                  `${detailRecord.domain || "-"} #${detailRecord.number || "-"}`
                )}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.receivedAt")}>
                {formatDateTime(detailRecord.receivedAt)}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.status")}>
                <Space size={4} wrap>
                  <Tag color={historyStatusColor(detailRecord.status)}>
                    {statusLabel(detailRecord.status)}
                  </Tag>
                  {detailReplayInProgress ? (
                    <Tag color="processing">{t("deliveries.replayInProgress")}</Tag>
                  ) : null}
                </Space>
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.actor")}>{detailRecord.actor || "-"}</Descriptions.Item>
              {detailRecord.reason ? (
                <Descriptions.Item label={t("deliveries.skipReason")}>
                  {skipReasonLabel(detailRecord.reason)}
                </Descriptions.Item>
              ) : null}
              <Descriptions.Item label={t("deliveries.triggerComment")}>
                {detailRecord.triggerCommentId ? (
                  detailRecord.url ? (
                    <a href={detailRecord.url} target="_blank" rel="noreferrer" title={detailRecord.url}>
                      #{detailRecord.triggerCommentId.toString()}
                    </a>
                  ) : (
                    `#${detailRecord.triggerCommentId.toString()}`
                  )
                ) : (
                  "-"
                )}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.worker")}>
                {detailRecord.workerId ? <span className="mono">{detailRecord.workerId}</span> : "-"}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.replyComment")}>
                {detailRecord.replyCommentId ? (
                  replyURL(detailRecord, detailRecord.replyCommentId) ? (
                    <a
                      href={replyURL(detailRecord, detailRecord.replyCommentId)}
                      target="_blank"
                      rel="noreferrer"
                    >
                      #{detailRecord.replyCommentId.toString()}
                    </a>
                  ) : (
                    `#${detailRecord.replyCommentId.toString()}`
                  )
                ) : (
                  "-"
                )}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.replayCount")}>
                {detailRecord.replayCount}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.lastReplayed")}>
                {detailRecord.lastReplayedAt ? formatDateTime(detailRecord.lastReplayedAt) : "-"}
              </Descriptions.Item>
            </Descriptions>
            <Typography.Title level={5}>{t("deliveries.attemptsTitle")}</Typography.Title>
            <Table<DeliveryAttempt>
              rowKey={(a) => `${a.attemptNo}:${a.attemptDelivery}`}
              size="small"
              pagination={false}
              dataSource={detailAttempts}
              scroll={{ x: 900 }}
              locale={{ emptyText: t("common.empty") }}
              columns={[
                { title: t("deliveries.attemptNo"), dataIndex: "attemptNo", width: 60, render: (v: number) => `#${v}` },
                {
                  title: t("deliveries.trigger"),
                  dataIndex: "trigger",
                  width: 100,
                  render: (v: string) => triggerLabel(v),
                },
                {
                  title: t("deliveries.attemptDelivery"),
                  dataIndex: "attemptDelivery",
                  render: (v: string) => <span className="mono">{v}</span>,
                },
                {
                  title: t("deliveries.status"),
                  dataIndex: "status",
                  width: 100,
                  render: (v: string) => <Tag color={historyStatusColor(v)}>{statusLabel(v)}</Tag>,
                },
                {
                  title: t("deliveries.skipReason"),
                  dataIndex: "reason",
                  width: 170,
                  render: (v: string) => (v ? skipReasonLabel(v) : "-"),
                },
                {
                  title: t("deliveries.worker"),
                  dataIndex: "workerId",
                  width: 90,
                  render: (v: string) => (v ? <span className="mono">{v}</span> : "-"),
                },
                {
                  title: t("deliveries.replyAction"),
                  dataIndex: "replyAction",
                  width: 170,
                  render: (v: string, a) =>
                    a.replyCommentId ? (
                      <>
                        {v || "-"} #{a.replyCommentId.toString()}
                      </>
                    ) : (
                      v || "-"
                    ),
                },
                {
                  title: t("deliveries.time"),
                  dataIndex: "finishedAt",
                  width: 170,
                  render: (v: string) => (v ? formatDateTime(v) : "-"),
                },
                {
                  title: t("deliveries.errorCode"),
                  dataIndex: "errorCode",
                  width: 120,
                  render: (v: string) => v || "-",
                },
                {
                  title: t("deliveries.requestedBy"),
                  dataIndex: "requestedBy",
                  width: 110,
                  render: (v: string) => v || "-",
                },
              ]}
            />
          </>
        ) : null}
      </Drawer>
    </div>
  );
}
