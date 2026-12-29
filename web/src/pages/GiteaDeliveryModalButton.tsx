import { FileSearchOutlined } from "@ant-design/icons";
import { Alert, Button, Descriptions, Modal, Space, Tag, Typography } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { PageLoading } from "../components/PageLoading";
import { deliveryClient } from "../lib/clients";
import { formatDateTime } from "../lib/time";
import type { GiteaWebhookDelivery } from "../gen/forgeagent/v1/delivery_pb";

function prettyBody(raw: string): string {
  if (!raw) return "";
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

function headerText(headers: Record<string, string> | undefined): string {
  if (!headers || Object.keys(headers).length === 0) return "(无)";
  return Object.entries(headers)
    .map(([k, v]) => `${k}: ${v}`)
    .join("\n");
}

export function GiteaDeliveryModalButton({
  project,
  delivery,
  canOperator,
}: {
  project: string;
  delivery: string;
  canOperator: boolean;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const query = useQuery({
    queryKey: ["gitea-webhook-delivery", project, delivery],
    queryFn: () => deliveryClient.getGiteaWebhookDelivery({ project, delivery }),
    enabled: open && canOperator && Boolean(project) && Boolean(delivery),
    staleTime: 0,
  });
  if (!canOperator) return null;

  const reasonLabel = (reason: string) => {
    switch (reason) {
      case "hook_not_found":
        return t("deliveries.giteaDeliveryReasonHookNotFound");
      case "delivery_not_found_or_unsupported":
        return t("deliveries.giteaDeliveryReasonNotFoundOrUnsupported");
      case "unsupported":
        return t("deliveries.giteaDeliveryReasonUnsupported");
      case "gitea_error":
      case "gitea_unavailable":
        return t("deliveries.giteaDeliveryReasonUnavailable");
      default:
        return reason || t("deliveries.giteaDeliveryReasonNotFoundOrUnsupported");
    }
  };
  const data = query.data;
  const detail: GiteaWebhookDelivery | undefined = data?.delivery;

  return (
    <>
      <Button
        size="small"
        icon={<FileSearchOutlined />}
        title={t("deliveries.viewGiteaDeliveryHint")}
        onClick={() => setOpen(true)}
      >
        {t("deliveries.viewGiteaDelivery")}
      </Button>
      <Modal
        open={open}
        onCancel={() => setOpen(false)}
        title={t("deliveries.giteaDeliveryTitle")}
        width="min(900px, 100vw)"
        footer={
          <Space>
            {data?.hookUrl ? (
              <Button href={data.hookUrl} target="_blank" rel="noreferrer">
                {t("deliveries.openGiteaWebhook")}
              </Button>
            ) : null}
            <Button onClick={() => setOpen(false)}>{t("common.close")}</Button>
          </Space>
        }
      >
        {query.isLoading ? (
          <PageLoading />
        ) : query.isError ? (
          <Alert type="error" showIcon message={t("deliveries.giteaDeliveryLoadFailed")} />
        ) : data && !data.available ? (
          <Space direction="vertical" style={{ width: "100%" }}>
            <Alert
              type="warning"
              showIcon
              message={reasonLabel(data.reason)}
              description={t("deliveries.giteaDeliveryFallbackHint")}
            />
            {data.hookUrl ? (
              <Typography.Text>
                <a href={data.hookUrl} target="_blank" rel="noreferrer">
                  {t("deliveries.openGiteaWebhookPage")}
                </a>
              </Typography.Text>
            ) : null}
          </Space>
        ) : detail ? (
          <Space direction="vertical" style={{ width: "100%" }} size={12}>
            <Alert type="info" showIcon message={t("deliveries.giteaDeliverySourceHint")} />
            <Descriptions size="small" column={1} bordered>
              <Descriptions.Item label="Delivery UUID">
                <Typography.Text className="mono" copyable>
                  {detail.uuid}
                </Typography.Text>
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.event")}>
                {detail.eventType || "-"}
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.status")}>
                <Space size={6} wrap>
                  <Tag color={detail.isSucceeded ? "success" : "error"}>
                    {detail.isSucceeded
                      ? t("deliveries.giteaDeliverySucceeded")
                      : detail.isDelivered
                        ? t("deliveries.giteaDeliveryFailed")
                        : t("deliveries.giteaDeliveryPending")}
                  </Tag>
                  {detail.response?.status ? <Tag>HTTP {detail.response.status}</Tag> : null}
                </Space>
              </Descriptions.Item>
              <Descriptions.Item label={t("deliveries.time")}>
                {detail.deliveredAt ? formatDateTime(detail.deliveredAt) : "-"}
              </Descriptions.Item>
            </Descriptions>
            {detail.request ? (
              <>
                <Typography.Title level={5}>{t("deliveries.giteaRequest")}</Typography.Title>
                <Typography.Text type="secondary">
                  {detail.request.httpMethod || "POST"} {detail.request.url}
                </Typography.Text>
                <pre className="webhook-debug-pre">{headerText(detail.request.headers)}</pre>
                <pre className="webhook-debug-pre">{prettyBody(detail.request.body)}</pre>
              </>
            ) : null}
            {detail.response ? (
              <>
                <Typography.Title level={5}>{t("deliveries.giteaResponse")}</Typography.Title>
                <pre className="webhook-debug-pre">{headerText(detail.response.headers)}</pre>
                <pre className="webhook-debug-pre">{prettyBody(detail.response.body)}</pre>
              </>
            ) : null}
          </Space>
        ) : null}
      </Modal>
    </>
  );
}
