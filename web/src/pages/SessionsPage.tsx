import { ReloadOutlined, UndoOutlined } from "@ant-design/icons";
import { App, Button, Card, Table, Tag } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { stateClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import type { Pending, Resource } from "../gen/forgeagent/v1/runtime_pb";

export function SessionsPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const state = useQuery({
    queryKey: ["state"],
    queryFn: () => stateClient.getState({}),
    ...pollQuery(POLL_FAST_MS),
  });
  const resetSession = useMutation({
    mutationFn: (key: string) => stateClient.resetSession({ key }),
    onSuccess: async (res) => {
      message.success(t("sessions.resetDone", { key: res.key }));
      await queryClient.invalidateQueries({ queryKey: ["state"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const confirmReset = (key: string) => {
    modal.confirm({
      title: t("sessions.reset"),
      content: t("sessions.resetConfirm", { key }),
      onOk: () => resetSession.mutateAsync(key),
    });
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("sessions.title")}</h2>
          <p className="page-subtitle">{t("sessions.subtitle")}</p>
        </div>
        <Button
          icon={<ReloadOutlined />}
          loading={state.isFetching}
          onClick={() => void state.refetch()}
        >
          {t("common.refresh")}
        </Button>
      </div>

      <AsyncView query={state} isEmpty={() => false} onRetry={() => void state.refetch()} retrying={state.isFetching}>
        {(data) => (
          <>
            <Card title={t("sessions.resources")} style={{ marginBottom: 16 }}>
              {data.resources.length === 0 ? (
                <div className="page-subtitle">{t("sessions.emptyResources")}</div>
              ) : (
                <Table<Resource>
                  rowKey="key"
                  size="small"
                  pagination={{ pageSize: 20 }}
                  dataSource={data.resources}
                  scroll={{ x: 1100 }}
                  columns={[
                    {
                      title: t("sessions.key"),
                      dataIndex: "key",
                      render: (v: string) => <span className="mono">{v}</span>,
                    },
                    {
                      title: t("sessions.session"),
                      dataIndex: "sessionId",
                      render: (v: string) =>
                        v ? <span className="mono">{v}</span> : <Tag>{t("common.empty")}</Tag>,
                    },
                    { title: t("sessions.titleCol"), dataIndex: "title", render: (v) => v || "-" },
                    { title: t("sessions.deliveries"), dataIndex: "deliveries" },
                    { title: t("sessions.lastComment"), dataIndex: "lastCommentId" },
                    {
                      title: t("sessions.branch"),
                      dataIndex: "branch",
                      render: (v: string) => (v ? <span className="mono">{v}</span> : "-"),
                    },
                    {
                      title: t("sessions.pullRequest"),
                      dataIndex: "pullRequestUrl",
                      render: (v: string) =>
                        v ? (
                          <a href={v} target="_blank" rel="noreferrer">
                            {v}
                          </a>
                        ) : (
                          "-"
                        ),
                    },
                    { title: t("sessions.updated"), dataIndex: "updatedAt", render: (v) => v || "-" },
                    {
                      title: t("common.actions"),
                      render: (_: unknown, r) => (
                        <Button
                          size="small"
                          icon={<UndoOutlined />}
                          disabled={!canOperator || !r.sessionId}
                          loading={resetSession.isPending}
                          onClick={() => confirmReset(r.key)}
                        >
                          {t("sessions.reset")}
                        </Button>
                      ),
                    },
                  ]}
                />
              )}
            </Card>

            <Card title={t("sessions.pending")}>
              {data.pending.length === 0 ? (
                <div className="page-subtitle">{t("sessions.emptyPending")}</div>
              ) : (
                <Table<Pending>
                  rowKey={(p) => `${p.key}:${p.delivery}:${p.seq}`}
                  size="small"
                  pagination={{ pageSize: 20 }}
                  dataSource={data.pending}
                  scroll={{ x: 1000 }}
                  columns={[
                    {
                      title: t("sessions.key"),
                      dataIndex: "key",
                      render: (v: string) => <span className="mono">{v}</span>,
                    },
                    {
                      title: t("sessions.delivery"),
                      dataIndex: "delivery",
                      render: (v: string) => <span className="mono">{v}</span>,
                    },
                    { title: t("sessions.kind"), dataIndex: "kind" },
                    { title: t("sessions.action"), dataIndex: "action" },
                    { title: t("sessions.actor"), dataIndex: "actor", render: (v) => v || "-" },
                    { title: t("sessions.received"), dataIndex: "receivedAt", render: (v) => v || "-" },
                    { title: t("sessions.seq"), dataIndex: "seq" },
                  ]}
                />
              )}
            </Card>
          </>
        )}
      </AsyncView>
    </div>
  );
}
