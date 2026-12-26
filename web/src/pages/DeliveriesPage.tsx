import { PlayCircleOutlined, ReloadOutlined } from "@ant-design/icons";
import { App, Button, Card, Table, Tag } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { eventClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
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

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("deliveries.title")}</h2>
          <p className="page-subtitle">{t("deliveries.subtitle")}</p>
        </div>
        <Button
          icon={<ReloadOutlined />}
          loading={events.isFetching}
          onClick={() => void events.refetch()}
        >
          {t("common.refresh")}
        </Button>
      </div>
      <Card>
        <AsyncView
          query={events}
          isEmpty={(d) => d.events.length === 0}
          emptyTitle={t("deliveries.empty")}
          onRetry={() => void events.refetch()}
          retrying={events.isFetching}
        >
          {(data) => (
            <Table<HookEvent>
              rowKey={(ev) => `${ev.delivery}:${ev.time}`}
              size="small"
              pagination={{ pageSize: 50 }}
              dataSource={data.events}
              scroll={{ x: 1100 }}
              columns={[
                { title: t("deliveries.time"), dataIndex: "time", width: 190 },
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
                  width: 110,
                  render: (_: unknown, ev) => (
                    <Button
                      size="small"
                      icon={<PlayCircleOutlined />}
                      disabled={!canOperator || !ev.project || !ev.domain || !ev.number}
                      loading={replay.isPending}
                      onClick={() => replay.mutate(ev)}
                    >
                      {t("deliveries.replay")}
                    </Button>
                  ),
                },
              ]}
            />
          )}
        </AsyncView>
      </Card>
    </div>
  );
}
