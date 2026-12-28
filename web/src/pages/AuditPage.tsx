import { Button, Card, Empty, Input, Space, Table } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import type { AuditRecord } from "../gen/forgeagent/v1/audit_pb";
import { auditClient } from "../lib/clients";
import { POLL_MEDIUM_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";

export function AuditPage() {
  const { t } = useTranslation();
  const [actorDraft, setActorDraft] = useState("");
  const [actionDraft, setActionDraft] = useState("");
  const [actorFilter, setActorFilter] = useState("");
  const [actionFilter, setActionFilter] = useState("");
  const audit = useQuery({
    queryKey: ["audit", actorFilter, actionFilter],
    queryFn: () =>
      auditClient.listAudit({
        limit: 200,
        actor: actorFilter,
        action: actionFilter,
      }),
    ...pollQuery(POLL_MEDIUM_MS),
  });

  const applyFilter = () => {
    const nextActor = actorDraft.trim();
    const nextAction = actionDraft.trim();
    if (nextActor === actorFilter && nextAction === actionFilter) {
      void audit.refetch();
      return;
    }
    setActorFilter(nextActor);
    setActionFilter(nextAction);
  };

  const resetFilter = () => {
    setActorDraft("");
    setActionDraft("");
    setActorFilter("");
    setActionFilter("");
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("audit.title")}</h2>
          <p className="page-subtitle">{t("audit.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_MEDIUM_MS}
          updatedAt={audit.dataUpdatedAt}
          loading={audit.isFetching}
          onRefresh={() => audit.refetch()}
        />
      </div>
      <Card>
        <Space wrap style={{ marginBottom: 16 }}>
          <Input
            allowClear
            placeholder={t("audit.filterActor")}
            value={actorDraft}
            onChange={(e) => setActorDraft(e.target.value)}
            onPressEnter={applyFilter}
            style={{ width: 200 }}
          />
          <Input
            allowClear
            placeholder={t("audit.filterAction")}
            value={actionDraft}
            onChange={(e) => setActionDraft(e.target.value)}
            onPressEnter={applyFilter}
            style={{ width: 220 }}
          />
          <Button type="primary" onClick={applyFilter}>
            {t("audit.applyFilter")}
          </Button>
          <Button onClick={resetFilter}>{t("audit.resetFilter")}</Button>
        </Space>
        <AsyncView
          query={audit}
          isEmpty={(d) => !d.available}
          emptyTitle={t("audit.unavailable")}
          emptyDescription={t("audit.unavailableHint")}
          onRetry={() => void audit.refetch()}
          retrying={audit.isFetching}
        >
          {(data) =>
            data.records.length === 0 ? (
              <Empty description={t("audit.empty")} />
            ) : (
              <Table<AuditRecord>
                rowKey={(r) => `${r.time}:${r.actor}:${r.action}:${r.resource}`}
                size="small"
                pagination={{
                  pageSize: 20,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                dataSource={data.records}
                scroll={{ x: 1000 }}
                columns={[
                  { title: t("audit.time"), dataIndex: "time", width: 190, render: (v) => formatDateTime(v) },
                  {
                    title: t("audit.actor"),
                    dataIndex: "actor",
                    width: 120,
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                  {
                    title: t("audit.action"),
                    dataIndex: "action",
                    width: 160,
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                  {
                    title: t("audit.resource"),
                    dataIndex: "resource",
                    width: 180,
                    render: (v: string) => <span className="mono">{v || "-"}</span>,
                  },
                  { title: t("audit.detail"), dataIndex: "detail", render: (v: string) => v || "-" },
                ]}
              />
            )
          }
        </AsyncView>
      </Card>
    </div>
  );
}
