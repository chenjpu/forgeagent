import { DeleteOutlined, PlayCircleOutlined, ReloadOutlined } from "@ant-design/icons";
import { Alert, App, Button, Card, Space, Table, Tag } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { dlqClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { POLL_MEDIUM_MS, pollQuery } from "../lib/polling";
import type { DLQRecord } from "../gen/forgeagent/v1/delivery_pb";

export function DLQPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const dlq = useQuery({
    queryKey: ["dlq"],
    queryFn: () => dlqClient.listDLQ({ limit: 200 }),
    ...pollQuery(POLL_MEDIUM_MS),
  });

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ["dlq"] });
    await queryClient.invalidateQueries({ queryKey: ["events"] });
    await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
  };

  const replay = useMutation({
    mutationFn: (id: string) => dlqClient.replayDLQ({ id }),
    onSuccess: async (res) => {
      message.success(t("dlq.replayDone", { delivery: res.delivery, subject: res.subject }));
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const remove = useMutation({
    mutationFn: (id: string) => dlqClient.deleteDLQ({ id }),
    onSuccess: async (res) => {
      message.success(t("dlq.deleted", { id: res.deleted }));
      await invalidate();
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const confirmDelete = (id: string) => {
    modal.confirm({
      title: t("dlq.deleteConfirm", { id }),
      okButtonProps: { danger: true },
      onOk: () => remove.mutateAsync(id),
    });
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("dlq.title")}</h2>
          <p className="page-subtitle">{t("dlq.subtitle")}</p>
        </div>
        <Button icon={<ReloadOutlined />} loading={dlq.isFetching} onClick={() => void dlq.refetch()}>
          {t("common.refresh")}
        </Button>
      </div>
      <Card>
        {dlq.data && !dlq.data.supported ? (
          <Alert type="warning" showIcon title={t("dlq.unsupported")} />
        ) : (
          <AsyncView
            query={dlq}
            isEmpty={(d) => d.records.length === 0}
            emptyTitle={t("dlq.empty")}
            onRetry={() => void dlq.refetch()}
            retrying={dlq.isFetching}
          >
            {(data) => (
              <Table<DLQRecord>
                rowKey="id"
                size="small"
                pagination={{ pageSize: 20 }}
                dataSource={data.records}
                scroll={{ x: 1300 }}
                columns={[
                  {
                    title: t("dlq.delivery"),
                    dataIndex: "delivery",
                    render: (v: string, r) => (
                      <div>
                        <span className="mono">{v}</span>
                        <div style={{ color: "rgba(0,0,0,.45)", fontSize: 12 }}>
                          {r.project} · {r.domain} #{r.number}
                        </div>
                      </div>
                    ),
                  },
                  {
                    title: t("dlq.reason"),
                    dataIndex: "reason",
                    render: (v: string) => <Tag color="error">{v}</Tag>,
                  },
                  {
                    title: t("dlq.resource"),
                    render: (_: unknown, r) => <span className="mono">{r.key || "-"}</span>,
                  },
                  { title: t("dlq.attempts"), dataIndex: "attempts" },
                  { title: t("dlq.delivered"), dataIndex: "numDelivered" },
                  {
                    title: t("dlq.error"),
                    dataIndex: "error",
                    render: (v: string) => <span style={{ color: "rgba(0,0,0,.55)" }}>{v || "-"}</span>,
                  },
                  { title: t("dlq.failedAt"), dataIndex: "failedAt", width: 190 },
                  {
                    title: t("common.actions"),
                    fixed: "right",
                    width: 190,
                    render: (_: unknown, r) => (
                      <Space size={4}>
                        <Button
                          size="small"
                          icon={<PlayCircleOutlined />}
                          disabled={!canOperator}
                          loading={replay.isPending}
                          onClick={() => replay.mutate(r.id)}
                        >
                          {t("dlq.replay")}
                        </Button>
                        <Button
                          size="small"
                          danger
                          icon={<DeleteOutlined />}
                          disabled={!canOperator}
                          loading={remove.isPending}
                          onClick={() => confirmDelete(r.id)}
                        >
                          {t("dlq.delete")}
                        </Button>
                      </Space>
                    ),
                  },
                ]}
              />
            )}
          </AsyncView>
        )}
      </Card>
    </div>
  );
}
