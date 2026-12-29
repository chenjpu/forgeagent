import { PlayCircleOutlined } from "@ant-design/icons";
import { Alert, App, Button, Space, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { overviewQueryKey } from "../features/auth/hooks";
import { deliveryClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { IgnoredReceipt } from "../gen/forgeagent/v1/delivery_pb";

export function IgnoredReceiptsPanel({ canOperator }: { canOperator: boolean }) {
  const { t } = useTranslation();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const receipts = useQuery({
    queryKey: ["ignored-receipts"],
    queryFn: () => deliveryClient.listIgnoredReceipts({ limit: 100 }),
    ...pollQuery(POLL_FAST_MS),
  });
  const redeliver = useMutation({
    mutationFn: (rec: IgnoredReceipt) =>
      deliveryClient.redeliverIgnoredReceipt({ project: rec.project, delivery: rec.delivery }),
    onSuccess: async (res) => {
      message.success(t("deliveries.redeliverDone", { delivery: res.delivery }));
      await queryClient.invalidateQueries({ queryKey: ["ignored-receipts"] });
      await queryClient.invalidateQueries({ queryKey: ["events"] });
      await queryClient.invalidateQueries({ queryKey: ["deliveries-history"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  if (!receipts.data?.available) return null;
  const rows = receipts.data.receipts ?? [];
  if (rows.length === 0) return null;

  return (
    <div style={{ marginBottom: 20 }}>
      <Alert
        type="info"
        showIcon
        style={{ marginBottom: 12 }}
        message={t("deliveries.replayableIgnoredTitle")}
        description={t("deliveries.replayableIgnoredHint")}
      />
      <Table<IgnoredReceipt>
        rowKey={(rec) => `${rec.project}:${rec.delivery}`}
        size="small"
        pagination={{ pageSize: 10, hideOnSinglePage: true }}
        dataSource={rows}
        scroll={{ x: 1100 }}
        locale={{ emptyText: t("common.empty") }}
        columns={[
          {
            title: t("deliveries.receivedAt"),
            dataIndex: "receivedAt",
            width: 170,
            render: (v: string) => formatDateTime(v),
          },
          { title: t("deliveries.project"), dataIndex: "project", width: 100 },
          {
            title: t("deliveries.resource"),
            width: 130,
            render: (_: unknown, rec) => {
              const label = rec.domain && rec.number ? `${rec.domain} #${rec.number}` : "-";
              if (rec.url && label !== "-") {
                return (
                  <a href={rec.url} target="_blank" rel="noreferrer">
                    {label}
                  </a>
                );
              }
              return label;
            },
          },
          {
            title: t("deliveries.delivery"),
            dataIndex: "delivery",
            render: (v: string) => <span className="mono">{v}</span>,
          },
          {
            title: t("deliveries.reason"),
            dataIndex: "reasonCode",
            width: 140,
            render: (v: string) => {
              const label = v === "project_paused" ? t("deliveries.reasonProjectPaused") : v || "-";
              return <Tag color="warning">{label}</Tag>;
            },
          },
          {
            title: t("deliveries.status"),
            dataIndex: "status",
            width: 100,
            render: (v: string) => (
              <Tag color={v === "redelivered" ? "success" : "default"}>
                {v === "redelivered"
                  ? t("deliveries.receiptStatusRedelivered")
                  : t("deliveries.receiptStatusPending")}
              </Tag>
            ),
          },
          {
            title: t("deliveries.redeliveredDelivery"),
            dataIndex: "redeliveredDelivery",
            render: (v: string, rec) =>
              v ? (
                <Space size={6} wrap>
                  <span className="mono">{v}</span>
                  {rec.redeliveredBy ? (
                    <Typography.Text type="secondary">{rec.redeliveredBy}</Typography.Text>
                  ) : null}
                </Space>
              ) : (
                "-"
              ),
          },
          {
            title: t("common.actions"),
            fixed: "right",
            width: 120,
            render: (_: unknown, rec) => (
              <Button
                size="small"
                icon={<PlayCircleOutlined />}
                disabled={!canOperator || rec.status !== "pending"}
                loading={redeliver.isPending && redeliver.variables?.delivery === rec.delivery}
                onClick={() => redeliver.mutate(rec)}
              >
                {t("deliveries.redeliver")}
              </Button>
            ),
          },
        ]}
      />
    </div>
  );
}
