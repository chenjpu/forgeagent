import { DeleteOutlined, EyeOutlined, PlayCircleOutlined, SearchOutlined } from "@ant-design/icons";
import { Alert, App, Button, Card, Descriptions, Drawer, Input, Select, Space, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { dlqClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery, uniqueSorted } from "../lib/filter";
import { POLL_MEDIUM_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { DLQRecord } from "../gen/forgeagent/v1/delivery_pb";

export function DLQPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const [query, setQuery] = useState("");
  const [projectFilter, setProjectFilter] = useState<string | undefined>();
  const [reasonFilter, setReasonFilter] = useState<string | undefined>();
  const [detail, setDetail] = useState<DLQRecord | null>(null);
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

  const confirmDelete = (id: string, onDeleted?: () => void) => {
    modal.confirm({
      title: t("dlq.deleteConfirm", { id }),
      okButtonProps: { danger: true },
      onOk: async () => {
        await remove.mutateAsync(id);
        onDeleted?.();
      },
    });
  };

  const rows = dlq.data?.records ?? [];
  const projectOptions = useMemo(
    () => uniqueSorted(rows.map((r) => r.project)).map((value) => ({ value, label: value })),
    [rows],
  );
  const reasonOptions = useMemo(
    () => uniqueSorted(rows.map((r) => r.reason)).map((value) => ({ value, label: value })),
    [rows],
  );
  const filtered = useMemo(
    () =>
      rows.filter(
        (r) =>
          (!projectFilter || r.project === projectFilter) &&
          (!reasonFilter || r.reason === reasonFilter) &&
          matchesQuery(query, r.id, r.delivery, r.project, r.key, r.reason, r.error, r.domain, r.number, r.subject),
      ),
    [projectFilter, query, reasonFilter, rows],
  );
  const hasFilters = Boolean(query.trim() || projectFilter || reasonFilter);
  const clearFilters = () => {
    setQuery("");
    setProjectFilter(undefined);
    setReasonFilter(undefined);
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("dlq.title")}</h2>
          <p className="page-subtitle">{t("dlq.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_MEDIUM_MS}
          updatedAt={dlq.dataUpdatedAt}
          loading={dlq.isFetching}
          onRefresh={() => dlq.refetch()}
        />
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
            {() => (
              <>
                <Space wrap className="table-toolbar" size={12}>
                  <Input
                    allowClear
                    prefix={<SearchOutlined />}
                    placeholder={t("dlq.searchPlaceholder")}
                    value={query}
                    onChange={(e) => setQuery(e.target.value)}
                  />
                  <Select
                    allowClear
                    placeholder={t("dlq.allProjects")}
                    value={projectFilter}
                    onChange={setProjectFilter}
                    options={projectOptions}
                    style={{ width: 160 }}
                  />
                  <Select
                    allowClear
                    placeholder={t("dlq.allReasons")}
                    value={reasonFilter}
                    onChange={setReasonFilter}
                    options={reasonOptions}
                    style={{ width: 190 }}
                  />
                  <Button onClick={clearFilters} disabled={!hasFilters}>
                    {t("common.clearFilters")}
                  </Button>
                  <Typography.Text type="secondary">
                    {t("common.totalItems", { total: filtered.length })}
                  </Typography.Text>
                </Space>
                <Table<DLQRecord>
                  rowKey="id"
                  size="small"
                  pagination={{
                    pageSize: 20,
                    showSizeChanger: true,
                    showTotal: (total) => t("common.totalItems", { total }),
                  }}
                  locale={{ emptyText: hasFilters ? t("dlq.emptyFiltered") : t("common.empty") }}
                  dataSource={filtered}
                  scroll={{ x: 1420 }}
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
                    { title: t("dlq.failedAt"), dataIndex: "failedAt", width: 190, render: (v) => formatDateTime(v) },
                    {
                      title: t("common.actions"),
                      fixed: "right",
                      width: 270,
                      render: (_: unknown, r) => (
                        <Space size={4}>
                          <Button size="small" icon={<EyeOutlined />} onClick={() => setDetail(r)}>
                            {t("common.details")}
                          </Button>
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
              </>
            )}
          </AsyncView>
        )}
      </Card>

      <Drawer
        open={detail !== null}
        onClose={() => setDetail(null)}
        title={t("dlq.detailTitle")}
        width="min(600px, 100vw)"
        extra={
          detail ? (
            <Space size={4}>
              <Button
                size="small"
                icon={<PlayCircleOutlined />}
                disabled={!canOperator}
                loading={replay.isPending}
                onClick={() => {
                  const id = detail.id;
                  void replay
                    .mutateAsync(id)
                    .then(() => setDetail(null))
                    .catch(() => undefined);
                }}
              >
                {t("dlq.replay")}
              </Button>
              <Button
                size="small"
                danger
                icon={<DeleteOutlined />}
                disabled={!canOperator}
                loading={remove.isPending}
                onClick={() => confirmDelete(detail.id, () => setDetail(null))}
              >
                {t("dlq.delete")}
              </Button>
            </Space>
          ) : null
        }
      >
        {detail ? (
          <Descriptions size="small" column={1} bordered>
            <Descriptions.Item label={t("dlq.id")}>
              <Typography.Text className="mono" copyable>
                {detail.id}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("dlq.delivery")}>
              <Typography.Text className="mono" copyable>
                {detail.delivery}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("dlq.project")}>{detail.project || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("dlq.resource")}>
              <Typography.Text className="mono">{detail.key || "-"}</Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("dlq.reason")}>
              <Tag color="error">{detail.reason || "-"}</Tag>
            </Descriptions.Item>
            <Descriptions.Item label={t("dlq.error")}>
              <div style={{ wordBreak: "break-word" }}>{detail.error || "-"}</div>
            </Descriptions.Item>
            <Descriptions.Item label={t("dlq.attempts")}>{detail.attempts}</Descriptions.Item>
            <Descriptions.Item label={t("dlq.delivered")}>{detail.numDelivered}</Descriptions.Item>
            <Descriptions.Item label={t("dlq.stream")}>{detail.stream || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("dlq.consumer")}>{detail.consumer || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("dlq.streamSeq")}>{detail.streamSeq}</Descriptions.Item>
            <Descriptions.Item label={t("dlq.subject")}>
              <Typography.Text className="mono" copyable>
                {detail.subject || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("dlq.failedAt")}>{formatDateTime(detail.failedAt)}</Descriptions.Item>
          </Descriptions>
        ) : null}
      </Drawer>
    </div>
  );
}
