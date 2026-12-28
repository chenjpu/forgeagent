import { CheckCircleOutlined, DeleteOutlined, StopOutlined } from "@ant-design/icons";
import {
  App,
  Button,
  Card,
  Col,
  Descriptions,
  Row,
  Space,
  Statistic,
  Table,
  Tag,
  Typography,
} from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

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
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canAdmin = role === "owner" || role === "admin";
  const canOperator = canAdmin || role === "operator";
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
            <Row className="overview-stats" gutter={[16, 16]}>
              <Col xs={12} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.projects")} value={o.projects} /></Card>
              </Col>
              <Col xs={12} sm={12} lg={8} xl={4}>
                <Card>
                  <Statistic
                    title={t("overview.workersOnline")}
                    value={o.workersOnline}
                    suffix={`/ ${o.workersTotal}`}
                  />
                </Card>
              </Col>
              <Col xs={12} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.resources")} value={o.resources} /></Card>
              </Col>
              <Col xs={12} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.pending")} value={o.pending} /></Card>
              </Col>
              <Col xs={12} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.dlq")} value={o.dlq} /></Card>
              </Col>
              <Col xs={12} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.configRevision")} value={Number(o.configRevision)} /></Card>
              </Col>
            </Row>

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
                    scroll={{ x: 1180 }}
                    columns={[
                      {
                        title: t("overview.workerId"),
                        dataIndex: "workerId",
                        render: (_: string, w) => (
                          <div>
                            <Typography.Text strong>{w.workerId}</Typography.Text>
                            {w.name ? (
                              <div style={{ color: "rgba(0,0,0,.45)", fontSize: 12 }}>{w.name}</div>
                            ) : null}
                          </div>
                        ),
                      },
                      { title: t("overview.host"), dataIndex: "hostname", render: (v) => v || "-" },
                      { title: t("overview.version"), dataIndex: "version", render: (v) => v || "-" },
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
                        render: (_: unknown, w) =>
                          w.disabled ? (
                            <Tag color="default">{t("overview.manuallyOffline")}</Tag>
                          ) : (
                            <Tag color={w.online ? "success" : "default"}>
                              {w.online ? t("overview.online") : t("overview.offline")}
                            </Tag>
                          ),
                      },
                      {
                        title: t("overview.processingStatus"),
                        render: (_: unknown, w) => {
                          if (!w.online) return "-";
                          const processing = w.summary?.processing;
                          if (processing === undefined) {
                            return <Tag>{t("overview.processingUnknown")}</Tag>;
                          }
                          if (processing > 0) {
                            const keys = w.summary?.processingKeys ?? [];
                            return (
                              <Tag color="processing" title={keys.join(", ")}>
                                {t("overview.processingCount", { count: Number(processing) })}
                              </Tag>
                            );
                          }
                          return <Tag color="success">{t("overview.idle")}</Tag>;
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
      <Typography.Paragraph type="secondary" style={{ marginTop: 16, fontSize: 12 }}>
        {t("app.subtitle")}
      </Typography.Paragraph>
    </div>
  );
}
