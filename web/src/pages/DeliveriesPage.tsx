import { EyeOutlined, PlayCircleOutlined, SearchOutlined } from "@ant-design/icons";
import { App, Button, Card, Descriptions, Drawer, Input, Select, Space, Table, Tag, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { eventClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery, uniqueSorted } from "../lib/filter";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { HookEvent } from "../gen/forgeagent/v1/delivery_pb";

function statusColor(status: string): string {
  if (status === "accepted") return "success";
  if (status === "ignored" || status === "duplicate") return "warning";
  return "error";
}

export function DeliveriesPage() {
  const { t } = useTranslation();
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const [query, setQuery] = useState("");
  const [projectFilter, setProjectFilter] = useState<string | undefined>();
  const [statusFilter, setStatusFilter] = useState<string | undefined>();
  const [detail, setDetail] = useState<HookEvent | null>(null);
  const events = useQuery({
    queryKey: ["events"],
    queryFn: () => eventClient.listEvents({ limit: 200 }),
    ...pollQuery(POLL_FAST_MS),
  });
  const replay = useMutation({
    mutationFn: (ev: HookEvent) =>
      eventClient.replayEvent({
        project: ev.project,
        domain: ev.domain,
        number: ev.number,
        kind: ev.kind || "comment",
        action: ev.action || "created",
        actor: ev.actor,
        delivery: ev.delivery,
      }),
    onSuccess: async (res) => {
      message.success(t("deliveries.replayDone", { delivery: res.delivery, subject: res.subject }));
      await queryClient.invalidateQueries({ queryKey: ["events"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const rows = events.data?.events ?? [];
  const projectOptions = useMemo(
    () => uniqueSorted(rows.map((ev) => ev.project)).map((value) => ({ value, label: value })),
    [rows],
  );
  const statusOptions = useMemo(
    () => uniqueSorted(rows.map((ev) => ev.status)).map((value) => ({ value, label: value })),
    [rows],
  );
  const filtered = useMemo(
    () =>
      rows.filter(
        (ev) =>
          (!projectFilter || ev.project === projectFilter) &&
          (!statusFilter || ev.status === statusFilter) &&
          matchesQuery(
            query,
            ev.project,
            ev.event,
            ev.delivery,
            ev.actor,
            ev.domain,
            ev.number,
            ev.kind,
            ev.action,
            ev.status,
            ev.reason,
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

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("deliveries.title")}</h2>
          <p className="page-subtitle">{t("deliveries.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_FAST_MS}
          updatedAt={events.dataUpdatedAt}
          loading={events.isFetching}
          onRefresh={() => events.refetch()}
        />
      </div>
      <Card>
        <AsyncView
          query={events}
          isEmpty={(d) => d.events.length === 0}
          emptyTitle={t("deliveries.empty")}
          onRetry={() => void events.refetch()}
          retrying={events.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("deliveries.searchPlaceholder")}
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
              <Table<HookEvent>
                rowKey={(ev) => `${ev.delivery}:${ev.time}`}
                size="small"
                pagination={{
                  pageSize: 50,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{ emptyText: hasFilters ? t("deliveries.emptyFiltered") : t("common.empty") }}
                dataSource={filtered}
                scroll={{ x: 1180 }}
                columns={[
                  { title: t("deliveries.time"), dataIndex: "time", width: 190, render: (v) => formatDateTime(v) },
                  { title: t("deliveries.project"), dataIndex: "project", width: 110 },
                  { title: t("deliveries.event"), dataIndex: "event", width: 150 },
                  {
                    title: t("deliveries.delivery"),
                    dataIndex: "delivery",
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                  {
                    title: t("deliveries.status"),
                    dataIndex: "status",
                    render: (v: string) => <Tag color={statusColor(v)}>{v}</Tag>,
                  },
                  {
                    title: t("deliveries.resource"),
                    render: (_: unknown, ev) =>
                      ev.domain && ev.number ? `${ev.domain} #${ev.number}` : "-",
                  },
                  { title: t("deliveries.actor"), dataIndex: "actor", render: (v) => v || "-" },
                  { title: t("deliveries.reason"), dataIndex: "reason", render: (v) => v || "-" },
                  {
                    title: t("common.actions"),
                    fixed: "right",
                    width: 200,
                    render: (_: unknown, ev) => (
                      <Space size={4}>
                        <Button size="small" icon={<EyeOutlined />} onClick={() => setDetail(ev)}>
                          {t("common.details")}
                        </Button>
                        <Button
                          size="small"
                          icon={<PlayCircleOutlined />}
                          disabled={!canOperator || !ev.project || !ev.domain || !ev.number}
                          loading={replay.isPending}
                          onClick={() => replay.mutate(ev)}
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
      </Card>

      <Drawer
        open={detail !== null}
        onClose={() => setDetail(null)}
        title={t("deliveries.detailTitle")}
        width="min(560px, 100vw)"
        extra={
          detail ? (
            <Button
              size="small"
              icon={<PlayCircleOutlined />}
              disabled={!canOperator || !detail.project || !detail.domain || !detail.number}
              loading={replay.isPending}
              onClick={() => replay.mutate(detail)}
            >
              {t("deliveries.replay")}
            </Button>
          ) : null
        }
      >
        {detail ? (
          <Descriptions size="small" column={1} bordered>
            <Descriptions.Item label={t("deliveries.time")}>{formatDateTime(detail.time)}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.project")}>{detail.project || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.event")}>{detail.event || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.resource")}>
              {detail.domain && detail.number ? `${detail.domain} #${detail.number}` : "-"}
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.status")}>
              <Tag color={statusColor(detail.status)}>{detail.status || "-"}</Tag>
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.reason")}>{detail.reason || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("deliveries.delivery")}>
              <Typography.Text className="mono" copyable>
                {detail.delivery || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.subject")}>
              <Typography.Text className="mono" copyable>
                {detail.subject || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("deliveries.actor")}>{detail.actor || "-"}</Descriptions.Item>
          </Descriptions>
        ) : null}
      </Drawer>
    </div>
  );
}
