import { Card, Empty, Table, Tag } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import type {
  ConfigRevision,
  ConfigRevisionProject,
  ConfigRevisionWorker,
} from "../gen/forgeagent/v1/config_pb";
import { configClient } from "../lib/clients";
import { POLL_SLOW_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";

function RevisionDetail({ revision }: { revision: ConfigRevision }) {
  const { t } = useTranslation();
  const flag = (set: boolean) => (
    <Tag color={set ? "blue" : "default"}>
      {set ? t("revisions.configured") : t("revisions.unconfigured")}
    </Tag>
  );
  return (
    <div>
      <h4>{t("revisions.projectsTitle")}</h4>
      {revision.projects.length === 0 ? (
        <Empty description={t("revisions.empty")} />
      ) : (
        <Table<ConfigRevisionProject>
          rowKey={(p) => p.id}
          size="small"
          pagination={false}
          dataSource={revision.projects}
          scroll={{ x: 1100 }}
          columns={[
            {
              title: t("revisions.projectId"),
              dataIndex: "id",
              width: 120,
              render: (v: string) => <span className="mono">{v}</span>,
            },
            { title: t("revisions.name"), dataIndex: "name", width: 140 },
            {
              title: t("revisions.repo"),
              dataIndex: "repo",
              width: 160,
              render: (v: string) => <span className="mono">{v || "-"}</span>,
            },
            { title: t("revisions.botUsername"), dataIndex: "botUsername", width: 120 },
            { title: t("revisions.agent"), dataIndex: "agent", width: 100 },
            { title: t("revisions.model"), dataIndex: "model", width: 160 },
            {
              title: t("revisions.status"),
              key: "status",
              width: 90,
              render: (_: unknown, p: ConfigRevisionProject) =>
                p.paused ? (
                  <Tag color="red">{t("revisions.paused")}</Tag>
                ) : (
                  <Tag color="green">{t("revisions.active")}</Tag>
                ),
            },
            {
              title: t("revisions.token"),
              key: "token",
              width: 110,
              render: (_: unknown, p: ConfigRevisionProject) => flag(p.tokenSet),
            },
            {
              title: t("revisions.botToken"),
              key: "botToken",
              width: 120,
              render: (_: unknown, p: ConfigRevisionProject) => flag(p.botTokenSet),
            },
            {
              title: t("revisions.webhookSecret"),
              key: "webhookSecret",
              width: 140,
              render: (_: unknown, p: ConfigRevisionProject) => flag(p.webhookSecretSet),
            },
          ]}
        />
      )}
      <h4>{t("revisions.workersTitle")}</h4>
      {revision.workers.length === 0 ? (
        <Empty description={t("revisions.empty")} />
      ) : (
        <Table<ConfigRevisionWorker>
          rowKey={(w) => w.workerId}
          size="small"
          pagination={false}
          dataSource={revision.workers}
          scroll={{ x: 720 }}
          columns={[
            {
              title: t("revisions.workerId"),
              dataIndex: "workerId",
              width: 140,
              render: (v: string) => <span className="mono">{v}</span>,
            },
            { title: t("revisions.model"), dataIndex: "model", width: 200 },
            { title: t("revisions.role"), dataIndex: "role", width: 140 },
            {
              title: t("revisions.projectsList"),
              dataIndex: "projects",
              render: (v: string[]) => v.join(", ") || "-",
            },
          ]}
        />
      )}
    </div>
  );
}

export function ConfigRevisionsPage() {
  const { t } = useTranslation();
  const revisions = useQuery({
    queryKey: ["config-revisions"],
    queryFn: () => configClient.listConfigRevisions({ limit: 100 }),
    ...pollQuery(POLL_SLOW_MS),
  });

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("revisions.title")}</h2>
          <p className="page-subtitle">{t("revisions.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_SLOW_MS}
          updatedAt={revisions.dataUpdatedAt}
          loading={revisions.isFetching}
          onRefresh={() => revisions.refetch()}
        />
      </div>
      <Card>
        <AsyncView
          query={revisions}
          isEmpty={(d) => !d.available}
          emptyTitle={t("revisions.unavailable")}
          emptyDescription={t("revisions.unavailableHint")}
          onRetry={() => void revisions.refetch()}
          retrying={revisions.isFetching}
        >
          {(data) =>
            data.revisions.length === 0 ? (
              <Empty description={t("revisions.empty")} />
            ) : (
              <Table<ConfigRevision>
                rowKey={(r) => String(r.revision)}
                size="small"
                pagination={{
                  pageSize: 10,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                dataSource={data.revisions}
                scroll={{ x: 760 }}
                expandable={{
                  expandedRowRender: (revision) => <RevisionDetail revision={revision} />,
                }}
                columns={[
                  {
                    title: t("revisions.revision"),
                    dataIndex: "revision",
                    width: 100,
                    render: (v: bigint) => <span className="mono">#{v.toString()}</span>,
                  },
                  { title: t("revisions.updatedAt"), dataIndex: "updatedAt", width: 200, render: (v) => formatDateTime(v) },
                  {
                    title: t("revisions.projectCount"),
                    key: "projectCount",
                    width: 100,
                    render: (_: unknown, r: ConfigRevision) => r.projects.length,
                  },
                  {
                    title: t("revisions.workerCount"),
                    key: "workerCount",
                    width: 120,
                    render: (_: unknown, r: ConfigRevision) => r.workers.length,
                  },
                  {
                    title: t("revisions.projectIds"),
                    key: "projectIds",
                    render: (_: unknown, r: ConfigRevision) =>
                      r.projects.map((p) => p.id).join(", ") || "-",
                  },
                ]}
              />
            )
          }
        </AsyncView>
      </Card>
    </div>
  );
}
