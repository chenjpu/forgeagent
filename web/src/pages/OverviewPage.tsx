import { CheckCircleOutlined, DeleteOutlined, StopOutlined, UnorderedListOutlined, WarningOutlined } from "@ant-design/icons";
import {
  Alert,
  App,
  Badge,
  Button,
  Card,
  Descriptions,
  Drawer,
  Space,
  Statistic,
  Table,
  Tag,
  Typography,
} from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { overviewQueryKey, useMe, useOverview } from "../features/auth/hooks";
import { agentClient, workerClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { Worker } from "../gen/forgeagent/v1/runtime_pb";

export function OverviewPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canAdmin = role === "owner" || role === "admin";
  const canOperator = canAdmin || role === "operator";
  const [errorWorker, setErrorWorker] = useState<Worker | null>(null);
  const overview = useOverview();
  const workers = useQuery({
    queryKey: ["workers"],
    queryFn: () => workerClient.listWorkers({}),
    ...pollQuery(POLL_FAST_MS),
  });
  const deleteWorker = useMutation({
    mutationFn: (id: string) => workerClient.deleteWorker({ id }),
    onSuccess: async () => {
      message.success(t("common.success"));
      await queryClient.invalidateQueries({ queryKey: ["workers"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const setManualOffline = useMutation({
    mutationFn: (input: { id: string; disabled: boolean }) =>
      agentClient.setAgentDisabled({ workerId: input.id, disabled: input.disabled }),
    onSuccess: async (_, input) => {
      message.success(t(input.disabled ? "overview.offlineDone" : "overview.onlineDone", { id: input.id }));
      await queryClient.invalidateQueries({ queryKey: ["workers"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const handleForget = (id: string) => {
    modal.confirm({
      title: t("overview.forget"),
      content: t("overview.forgetConfirm"),
      onOk: () => deleteWorker.mutateAsync(id),
    });
  };

  const handleManualOffline = (worker: Worker, disabled: boolean) => {
    modal.confirm({
      title: t(disabled ? "overview.offlineTitle" : "overview.onlineTitle", { id: worker.workerId }),
      content: t(disabled ? "overview.offlineConfirm" : "overview.onlineConfirm", { id: worker.workerId }),
      okText: t(disabled ? "overview.offlineAction" : "overview.enableAction"),
      okButtonProps: disabled ? { danger: true } : undefined,
      cancelText: t("common.cancel"),
      onOk: () => setManualOffline.mutateAsync({ id: worker.workerId, disabled }),
    });
  };

  const detailWorkerErrors = errorWorker
    ? workers.data?.workers.find((w) => w.workerId === errorWorker.workerId) ?? errorWorker
    : null;
  const versionWorkers = workers.data?.workers ?? [];
  const incompatWorkers = versionWorkers.filter((w) => w.versionStatus === "unsupported" || !w.compatible);
  const outdatedWorkers = versionWorkers.filter((w) => w.versionStatus === "outdated");
  const versionDetail = (w: Worker) => {
    if (w.versionStatus === "outdated") {
      return t("overview.versionDetailOutdated", {
        version: w.version || "-",
        server: w.serverVersion || overview.data?.version || "-",
      });
    }
    if (w.versionStatus === "unsupported" || !w.compatible) {
      return t("overview.versionDetailIncompatible", {
        version: w.version || "-",
      });
    }
    return t("overview.versionDetailUnknown");
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("overview.title")}</h2>
          <p className="page-subtitle">
            {t("overview.configUpdatedAt")}: {formatDateTime(overview.data?.configUpdatedAt)}
          </p>
        </div>
        <AutoRefresh
          intervalMs={POLL_FAST_MS}
          updatedAt={Math.max(overview.dataUpdatedAt, workers.dataUpdatedAt)}
          loading={overview.isFetching || workers.isFetching}
          onRefresh={() => Promise.all([overview.refetch(), workers.refetch()])}
        />
      </div>

      <AsyncView query={overview} onRetry={() => void overview.refetch()} retrying={overview.isFetching}>
        {(o) => (
          <>
            {incompatWorkers.length > 0 || outdatedWorkers.length > 0 ? (
              <Alert
                type={incompatWorkers.length > 0 ? "error" : "info"}
                showIcon
                style={{ marginBottom: 16 }}
                message={t("overview.versionWarningTitle", {
                  server: o.version || "-",
                })}
                description={[
                  incompatWorkers.length > 0
                    ? t("overview.versionIncompatible", { count: incompatWorkers.length })
                    : "",
                  outdatedWorkers.length > 0
                    ? t("overview.versionOutdated", { count: outdatedWorkers.length })
                    : "",
                ]
                  .filter(Boolean)
                  .join("；")}
              />
            ) : null}
            <div className="overview-stats">
              <Card><Statistic title={t("overview.projects")} value={o.projects} /></Card>
              <Card>
                <Statistic
                  title={t("overview.workersOnline")}
                  value={o.workersOnline}
                  suffix={`/ ${o.workersTotal}`}
                />
              </Card>
              <Card>
                <Statistic
                  title={t("overview.workersAvailable")}
                  value={o.workersAvailable}
                  suffix={`/ ${o.workersOnline}`}
                />
              </Card>
              <Card><Statistic title={t("overview.resources")} value={o.resources} /></Card>
              <Card><Statistic title={t("overview.pending")} value={o.pending} /></Card>
              <Card><Statistic title={t("overview.dlq")} value={o.dlq} /></Card>
              <Card><Statistic title={t("overview.configRevision")} value={Number(o.configRevision)} /></Card>
            </div>

            <Card style={{ marginTop: 16 }} title={t("overview.reconcileTitle")}>
              <Descriptions column={{ xs: 1, sm: 2, lg: 4 }} size="small">
                <Descriptions.Item label={t("overview.lastReconcileAt")}>
                  {formatDateTime(o.lastReconcileAt)}
                </Descriptions.Item>
                <Descriptions.Item label={t("overview.lastReconcileChecked")}>{o.lastReconcileChecked}</Descriptions.Item>
                <Descriptions.Item label={t("overview.lastReconcileSubmitted")}>{o.lastReconcileSubmitted}</Descriptions.Item>
                <Descriptions.Item label={t("overview.version")}>{o.version || "-"}</Descriptions.Item>
              </Descriptions>
            </Card>

            <Card style={{ marginTop: 16 }} title={t("overview.workersTitle")}>
              <Typography.Paragraph type="secondary" style={{ marginTop: 0 }}>
                {t("overview.workerSettingsHint")}
              </Typography.Paragraph>
              <AsyncView
                query={workers}
                isEmpty={(d) => d.workers.length === 0}
                emptyTitle={t("overview.workersEmptyTitle")}
                emptyDescription={t("overview.workersEmptyHint")}
                onRetry={() => void workers.refetch()}
                retrying={workers.isFetching}
              >
                {(data) => (
                  <Table<Worker>
                    rowKey="workerId"
                    size="small"
                    pagination={false}
                    dataSource={data.workers}
                    scroll={{ x: 1280 }}
                    columns={[
                      {
                        title: t("overview.workerId"),
                        dataIndex: "workerId",
                        render: (_: string, w) => (
                          <div>
                            <Space size={6}>
                              <Badge status={w.disabled ? "default" : w.online ? "success" : "default"} />
                              <Typography.Text strong>{w.workerId}</Typography.Text>
                            </Space>
                            {w.name ? (
                              <div style={{ color: "rgba(0,0,0,.45)", fontSize: 12 }}>{w.name}</div>
                            ) : null}
                          </div>
                        ),
                      },
                      { title: t("overview.host"), dataIndex: "hostname", render: (v) => v || "-" },
                      {
                        title: t("overview.workerVersion"),
                        dataIndex: "version",
                        render: (v: string, w) => (
                          <Space size={4} wrap>
                            <span className="mono">{v || "-"}</span>
                            {w.versionStatus === "unsupported" || !w.compatible ? (
                              <Tag color="error" title={versionDetail(w)}>
                                {t("overview.versionUnsupportedTag")}
                              </Tag>
                            ) : null}
                            {w.versionStatus === "outdated" ? (
                              <Tag color="default" title={versionDetail(w)}>
                                {t("overview.versionOutdatedTag")}
                              </Tag>
                            ) : null}
                            {w.versionStatus === "unknown" && !v ? (
                              <Tag>{t("overview.versionUnknownTag")}</Tag>
                            ) : null}
                          </Space>
                        ),
                      },
                      {
                        title: t("overview.projectsList"),
                        dataIndex: "projects",
                        render: (list: string[]) => (list?.length ? list.map((p) => <Tag key={p}>{p}</Tag>) : "-"),
                      },
                      {
                        title: t("overview.workerSettings"),
                        render: (_: unknown, w) => {
                          const ws = data.settings?.[w.workerId];
                          const projects = ws?.projects ?? [];
                          return (
                            <div>
                              <Space size={[4, 4]} wrap>
                                {ws?.role ? <Tag color={ws.role === "committer" ? "green" : "blue"}>{ws.role}</Tag> : null}
                                {projects.length ? (
                                  projects.map((p) => <Tag key={p}>{p}</Tag>)
                                ) : (
                                  <Tag>{t("overview.allProjects")}</Tag>
                                )}
                              </Space>
                              {ws?.model ? (
                                <div style={{ color: "rgba(0,0,0,.45)", fontSize: 12 }}>{ws.model}</div>
                              ) : null}
                            </div>
                          );
                        },
                      },
                      {
                        title: t("overview.status"),
                        dataIndex: "online",
                        render: (_: unknown, w) => {
                          const errorCount = w.summary?.recentErrors?.length ?? 0;
                          const incompatible = w.versionStatus === "unsupported" || !w.compatible;
                          const unavailable = w.online && !w.disabled && !w.available;
                          const processing = w.summary?.processing;
                          const busy = typeof processing === "number" && processing > 0;
                          const idle = typeof processing === "number" && processing === 0;
                          return (
                            <Space size={4} wrap>
                              {w.disabled ? (
                                <Tag color="default">{t("overview.manuallyOffline")}</Tag>
                              ) : (
                                <Tag color={w.online ? "success" : "default"}>
                                  {w.online ? t("overview.online") : t("overview.offline")}
                                </Tag>
                              )}
                              {w.online && !w.disabled && !unavailable && !w.observeOnly ? (
                                busy ? (
                                  <Tag
                                    color="processing"
                                    title={(w.summary?.processingKeys ?? []).join("\n") || undefined}
                                  >
                                    {t("overview.busyCount", { count: processing })}
                                  </Tag>
                                ) : idle ? (
                                  <Tag color="default">{t("overview.idle")}</Tag>
                                ) : null
                              ) : null}
                              {unavailable ? (
                                <Tag color="default" title={incompatible ? versionDetail(w) : t("agents.dispatchUnavailable")}>
                                  {t("agents.dispatchUnavailable")}
                                </Tag>
                              ) : null}
                              {w.observeOnly ? (
                                <Tag color="blue" title={versionDetail(w)}>
                                  {t("overview.observeOnlyTag")}
                                </Tag>
                              ) : null}
                              {errorCount > 0 ? (
                                <Button
                                  size="small"
                                  danger
                                  icon={<WarningOutlined />}
                                  onClick={() => setErrorWorker(w)}
                                >
                                  {t("overview.errorCount", { count: errorCount })}
                                </Button>
                              ) : null}
                            </Space>
                          );
                        },
                      },
                      {
                        title: t("overview.seen"),
                        dataIndex: "lastSeen",
                        render: (v: string) => formatDateTime(v),
                      },
                      {
                        title: t("common.actions"),
                        render: (_: unknown, w) => (
                          <Space size={[4, 4]} wrap>
                            <Button
                              size="small"
                              icon={<UnorderedListOutlined />}
                              onClick={() => {
                                const wsProjects = data.settings?.[w.workerId]?.projects ?? [];
                                const projects = wsProjects.length > 0 ? wsProjects : w.projects ?? [];
                                const params = new URLSearchParams();
                                params.set("worker", w.workerId);
                                if (projects.length > 0) params.set("projects", projects.join(","));
                                navigate(`/deliveries?${params.toString()}`);
                              }}
                            >
                              {t("overview.viewDeliveries")}
                            </Button>
                            {w.registered ? (
                              w.disabled ? (
                                <Button
                                  size="small"
                                  icon={<CheckCircleOutlined />}
                                  disabled={!canAdmin}
                                  title={!canAdmin ? t("overview.offlineAdminOnly") : undefined}
                                  loading={setManualOffline.isPending}
                                  onClick={() => handleManualOffline(w, false)}
                                >
                                  {t("overview.enableAction")}
                                </Button>
                              ) : (
                                <Button
                                  size="small"
                                  danger
                                  icon={<StopOutlined />}
                                  disabled={!canAdmin}
                                  title={!canAdmin ? t("overview.offlineAdminOnly") : undefined}
                                  loading={setManualOffline.isPending}
                                  onClick={() => handleManualOffline(w, true)}
                                >
                                  {t("overview.offlineAction")}
                                </Button>
                              )
                            ) : (
                              <Button
                                size="small"
                                danger
                                icon={<DeleteOutlined />}
                                disabled={!canOperator}
                                loading={deleteWorker.isPending}
                                onClick={() => handleForget(w.workerId)}
                              >
                                {t("overview.forget")}
                              </Button>
                            )}
                          </Space>
                        ),
                      },
                    ]}
                  />
                )}
              </AsyncView>
            </Card>
          </>
        )}
      </AsyncView>

      <Drawer
        open={errorWorker !== null}
        onClose={() => setErrorWorker(null)}
        title={t("overview.workerErrorsTitle", { id: detailWorkerErrors?.workerId ?? "" })}
        width="min(640px, 100vw)"
      >
        {detailWorkerErrors?.summary?.recentErrors?.length ? (
          <Space direction="vertical" size={12} style={{ width: "100%" }}>
            {detailWorkerErrors.summary.recentErrors.map((err) => (
              <Card
                key={`${err.delivery}:${err.at}`}
                size="small"
                title={
                  <Space size={8} wrap>
                    <Typography.Text className="mono">{err.key || "-"}</Typography.Text>
                    {err.kind || err.action ? (
                      <Tag>{[err.kind, err.action].filter(Boolean).join("/")}</Tag>
                    ) : null}
                  </Space>
                }
                extra={
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    {formatDateTime(err.at)}
                  </Typography.Text>
                }
              >
                <Typography.Paragraph style={{ marginBottom: 8, color: "rgba(0,0,0,.55)", fontSize: 12 }}>
                  {t("overview.errorDelivery")}: <span className="mono">{err.delivery || "-"}</span>
                </Typography.Paragraph>
                <Typography.Paragraph style={{ marginBottom: 0, whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
                  {err.error || "-"}
                </Typography.Paragraph>
              </Card>
            ))}
          </Space>
        ) : (
          <Typography.Text type="secondary">{t("overview.noRecentErrors")}</Typography.Text>
        )}
      </Drawer>

      <Typography.Paragraph type="secondary" style={{ marginTop: 16, fontSize: 12 }}>
        {t("app.subtitle")}
      </Typography.Paragraph>
    </div>
  );
}
