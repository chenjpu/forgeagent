import { DeleteOutlined, EditOutlined, ReloadOutlined } from "@ant-design/icons";
import {
  App,
  Button,
  Card,
  Col,
  Descriptions,
  Form,
  Input,
  Modal,
  Row,
  Space,
  Statistic,
  Table,
  Tag,
  Typography,
} from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { overviewQueryKey, useMe, useOverview } from "../features/auth/hooks";
import { workerClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import type { Worker } from "../gen/forgeagent/v1/runtime_pb";

export function OverviewPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const canAdmin = role === "owner" || role === "admin";
  const [form] = Form.useForm<{ projects?: string; model?: string }>();
  const [settingsWorker, setSettingsWorker] = useState<string | null>(null);
  const overview = useOverview();
  const workers = useQuery({
    queryKey: ["workers"],
    queryFn: () => workerClient.listWorkers({}),
  });
  const updateWorkerSettings = useMutation({
    mutationFn: (args: { id: string; projects: string[]; model: string }) =>
      workerClient.updateWorkerSettings({
        workerId: args.id,
        settings: { projects: args.projects, model: args.model },
      }),
    onSuccess: async (res, args) => {
      message.success(
        t("overview.workerSettingsSaved", { id: args.id, revision: res.revision }),
      );
      setSettingsWorker(null);
      await queryClient.invalidateQueries({ queryKey: ["workers"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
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

  const handleForget = (id: string) => {
    modal.confirm({
      title: t("overview.forget"),
      content: t("overview.forgetConfirm"),
      onOk: () => deleteWorker.mutateAsync(id),
    });
  };

  const openWorkerSettings = (id: string) => {
    const ws = workers.data?.settings?.[id];
    form.setFieldsValue({
      projects: (ws?.projects ?? []).join(", "),
      model: ws?.model ?? "",
    });
    setSettingsWorker(id);
  };

  const handleSaveWorkerSettings = async () => {
    if (!settingsWorker) return;
    const values = await form.validateFields();
    const projects = (values.projects ?? "")
      .split(",")
      .map((v) => v.trim())
      .filter(Boolean);
    const model = (values.model ?? "").trim();
    try {
      await updateWorkerSettings.mutateAsync({ id: settingsWorker, projects, model });
    } catch {
      // Error toast is handled by the mutation.
    }
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("overview.title")}</h2>
          <p className="page-subtitle">{t("overview.configUpdatedAt")}: {overview.data?.configUpdatedAt || "-"}</p>
        </div>
        <Button
          icon={<ReloadOutlined />}
          loading={overview.isFetching || workers.isFetching}
          onClick={() => void queryClient.invalidateQueries()}
        >
          {t("common.refresh")}
        </Button>
      </div>

      <AsyncView query={overview} onRetry={() => void overview.refetch()} retrying={overview.isFetching}>
        {(o) => (
          <>
            <Row gutter={[16, 16]}>
              <Col xs={24} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.projects")} value={o.projects} /></Card>
              </Col>
              <Col xs={24} sm={12} lg={8} xl={4}>
                <Card>
                  <Statistic
                    title={t("overview.workersOnline")}
                    value={o.workersOnline}
                    suffix={`/ ${o.workersTotal}`}
                  />
                </Card>
              </Col>
              <Col xs={24} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.resources")} value={o.resources} /></Card>
              </Col>
              <Col xs={24} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.pending")} value={o.pending} /></Card>
              </Col>
              <Col xs={24} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.dlq")} value={o.dlq} /></Card>
              </Col>
              <Col xs={24} sm={12} lg={8} xl={4}>
                <Card><Statistic title={t("overview.configRevision")} value={Number(o.configRevision)} /></Card>
              </Col>
            </Row>

            <Card style={{ marginTop: 16 }} title={t("overview.reconcileTitle")}>
              <Descriptions column={{ xs: 1, sm: 2, lg: 4 }} size="small">
                <Descriptions.Item label={t("overview.lastReconcileAt")}>{o.lastReconcileAt || "-"}</Descriptions.Item>
                <Descriptions.Item label={t("overview.lastReconcileChecked")}>{o.lastReconcileChecked}</Descriptions.Item>
                <Descriptions.Item label={t("overview.lastReconcileSubmitted")}>{o.lastReconcileSubmitted}</Descriptions.Item>
                <Descriptions.Item label={t("overview.version")}>{o.version || "-"}</Descriptions.Item>
              </Descriptions>
            </Card>

            <Card style={{ marginTop: 16 }} title={t("overview.workersTitle")}>
              <AsyncView
                query={workers}
                isEmpty={(d) => d.workers.length === 0}
                emptyTitle={t("common.empty")}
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
                      { title: t("overview.workerId"), dataIndex: "workerId" },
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
                        render: (online: boolean) => (
                          <Tag color={online ? "success" : "default"}>
                            {online ? t("overview.online") : t("overview.offline")}
                          </Tag>
                        ),
                      },
                      {
                        title: t("overview.pendingTotal"),
                        render: (_: unknown, w) => w.summary?.pendingTotal ?? 0,
                      },
                      { title: t("overview.seen"), dataIndex: "lastSeen", render: (v) => v || "-" },
                      {
                        title: t("common.actions"),
                        render: (_: unknown, w) => (
                          <Space size={[4, 4]} wrap>
                            <Button
                              size="small"
                              icon={<EditOutlined />}
                              disabled={!canAdmin}
                              onClick={() => openWorkerSettings(w.workerId)}
                            >
                              {t("overview.editWorkerSettings")}
                            </Button>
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
      <Modal
        open={settingsWorker !== null}
        title={`${t("overview.editWorkerSettings")} · ${settingsWorker ?? ""}`}
        onCancel={() => setSettingsWorker(null)}
        onOk={() => void handleSaveWorkerSettings()}
        okText={t("common.save")}
        cancelText={t("common.cancel")}
        confirmLoading={updateWorkerSettings.isPending}
        destroyOnHidden
      >
        <Form form={form} layout="vertical">
          <Form.Item
            label={t("overview.workerProjects")}
            name="projects"
            extra={t("overview.workerProjectsHint")}
          >
            <Input placeholder={t("overview.workerProjectsPlaceholder")} />
          </Form.Item>
          <Form.Item label={t("overview.workerModel")} name="model" extra={t("overview.workerModelHint")}>
            <Input placeholder={t("overview.workerModelPlaceholder")} />
          </Form.Item>
        </Form>
      </Modal>
      <Typography.Paragraph type="secondary" style={{ marginTop: 16, fontSize: 12 }}>
        {t("app.subtitle")}
      </Typography.Paragraph>
    </div>
  );
}
