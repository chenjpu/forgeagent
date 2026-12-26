import {
  CheckCircleOutlined,
  CopyOutlined,
  DeleteOutlined,
  DownloadOutlined,
  KeyOutlined,
  PlusOutlined,
  StopOutlined,
} from "@ant-design/icons";
import { Alert, App, Button, Card, Form, Input, Modal, Space, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import type { Agent } from "../gen/forgeagent/v1/runtime_pb";
import { buildWorkerRegistrationConfig } from "../lib/agentConfig";
import { agentPackageFileName, buildAgentPackageZip } from "../lib/agentPackage";
import { agentClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";

interface AgentFormValues {
  worker_id: string;
  name?: string;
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
  const [tokenReveal, setTokenReveal] = useState<TokenReveal | null>(null);

  const agents = useQuery({
    queryKey: ["agents"],
    queryFn: () => agentClient.listAgents({}),
  });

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
      }),
    onSuccess: async (res) => {
      const workerId = res.agent?.workerId ?? "";
      message.success(t("agents.created", { id: workerId }));
      setFormOpen(false);
      form.resetFields();
      if (res.agent && res.token) {
        setTokenReveal({ agent: res.agent, token: res.token });
      }
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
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
    form.resetFields();
    setFormOpen(true);
  };

  const handleCreate = async () => {
    const values = await form.validateFields();
    await createAgent.mutateAsync(values);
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
      title: t("agents.disable"),
      content: t("agents.disableConfirm", { id: agent.workerId }),
      okText: t("agents.disable"),
      cancelText: t("common.cancel"),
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
        <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>
          {t("agents.newAgent")}
        </Button>
      </div>

      <Card style={{ marginBottom: 16 }}>
        <Typography.Text strong>{t("agents.roleHint")}</Typography.Text>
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
          {(data) => (
            <Table<Agent>
              rowKey="workerId"
              size="middle"
              pagination={false}
              dataSource={data.agents}
              scroll={{ x: 1080 }}
              columns={[
                {
                  title: t("agents.workerId"),
                  dataIndex: "workerId",
                  render: (_: string, a) => (
                    <div>
                      <Typography.Text strong>{a.workerId}</Typography.Text>
                      <div style={{ color: "rgba(0,0,0,.45)" }}>{a.name || "-"}</div>
                    </div>
                  ),
                },
                {
                  title: t("agents.status"),
                  dataIndex: "disabled",
                  render: (disabled: boolean) => (
                    <Tag color={disabled ? "default" : "success"}>
                      {disabled ? t("agents.disabledState") : t("agents.enabled")}
                    </Tag>
                  ),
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
                { title: t("agents.createdAt"), dataIndex: "createdAt", render: (v) => v || "-" },
                { title: t("agents.updatedAt"), dataIndex: "updatedAt", render: (v) => v || "-" },
                { title: t("agents.rotatedAt"), dataIndex: "rotatedAt", render: (v) => v || "-" },
                {
                  title: t("common.actions"),
                  render: (_: unknown, a) => (
                    <Space size={4} wrap>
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
                          {t("agents.enabled")}
                        </Button>
                      ) : (
                        <Button
                          size="small"
                          icon={<StopOutlined />}
                          loading={setDisabled.isPending}
                          onClick={() => confirmToggle(a, true)}
                        >
                          {t("agents.disabledState")}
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
          )}
        </AsyncView>
      </Card>

      <Modal
        open={formOpen}
        title={t("agents.newAgent")}
        width={560}
        onCancel={() => {
          setFormOpen(false);
          form.resetFields();
        }}
        onOk={() => void handleCreate()}
        okText={t("common.create")}
        cancelText={t("common.cancel")}
        confirmLoading={createAgent.isPending}
        destroyOnHidden
      >
        <Form form={form} layout="vertical" requiredMark={false}>
          <Form.Item
            label={t("agents.workerId")}
            name="worker_id"
            extra={t("agents.workerIdHint")}
            rules={[{ required: true, message: t("agents.requiredWorkerId") }]}
          >
            <Input placeholder={t("agents.workerIdPlaceholder")} autoComplete="off" />
          </Form.Item>
          <Form.Item label={t("agents.name")} name="name">
            <Input placeholder={t("agents.namePlaceholder")} autoComplete="off" />
          </Form.Item>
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
