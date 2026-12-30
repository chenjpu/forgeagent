import { ExportOutlined, SearchOutlined } from "@ant-design/icons";
import { Alert, Input, Space, Table, Tag, Typography } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { deliveryClient, projectClient } from "../lib/clients";
import { matchesQuery } from "../lib/filter";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import type { IssuePRLink } from "../gen/forgeagent/v1/delivery_pb";

export function IssuePRLinksTab() {
  const { t } = useTranslation();
  const [query, setQuery] = useState("");
  const links = useQuery({
    queryKey: ["issue-pr-links"],
    queryFn: () => deliveryClient.listIssuePRLinks({ limit: 200 }),
    ...pollQuery(POLL_FAST_MS),
  });
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => projectClient.listProjects({}),
    staleTime: 60_000,
  });
  const projectById = useMemo(
    () => new Map((projects.data?.projects ?? []).map((p) => [p.id, p])),
    [projects.data],
  );
  const repoBase = (projectId: string) => {
    const project = projectById.get(projectId);
    if (!project?.giteaUrl || !project.repo) return "";
    return `${project.giteaUrl.replace(/\/+$/, "")}/${project.repo}`;
  };
  const rows = links.data?.links ?? [];
  const available = links.data?.available ?? false;
  const filtered = useMemo(
    () =>
      rows.filter((link) =>
        matchesQuery(
          query,
          link.project,
          link.issueNumber ? `#${link.issueNumber}` : "",
          link.prNumber ? `#${link.prNumber}` : "",
          link.prUrl,
          link.relation,
          link.prState,
          link.source,
          link.delivery,
        ),
      ),
    [query, rows],
  );
  const relationLabel = (relation: string) =>
    relation === "closes" ? t("deliveries.relationCloses") : t("deliveries.relationRefs");
  const prStateLabel = (state: string) => {
    switch (state) {
      case "open":
        return t("deliveries.prStateOpen");
      case "merged":
        return t("deliveries.prStateMerged");
      case "closed":
        return t("deliveries.prStateClosed");
      default:
        return state || "-";
    }
  };
  const sourceLabel = (source: string) =>
    source === "implementation"
      ? t("deliveries.sourceImplementation")
      : source === "pr_body"
        ? t("deliveries.sourcePRBody")
        : source || "-";

  return (
    <div>
      <div className="table-toolbar" style={{ marginBottom: 12 }}>
        <Typography.Text type="secondary">{t("deliveries.issuePRSubtitle")}</Typography.Text>
      </div>
      {links.data && !available ? (
        <Alert type="info" showIcon message={t("deliveries.issuePRUnavailable")} />
      ) : (
        <AsyncView
          query={links}
          isEmpty={(d) => d.available && (d.links?.length ?? 0) === 0}
          emptyTitle={t("deliveries.issuePREmpty")}
          onRetry={() => void links.refetch()}
          retrying={links.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12} style={{ marginBottom: 12 }}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("deliveries.issuePRSearchPlaceholder")}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  style={{ width: 320 }}
                />
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filtered.length })}
                </Typography.Text>
              </Space>
              <Table<IssuePRLink>
                rowKey={(link) => `${link.project}:${link.issueNumber}:${link.prNumber}`}
                size="small"
                pagination={{
                  pageSize: 50,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{ emptyText: t("deliveries.issuePREmpty") }}
                dataSource={filtered}
                scroll={{ x: 900 }}
                columns={[
                  { title: t("deliveries.issuePRProject"), dataIndex: "project", width: 120 },
                  {
                    title: t("deliveries.issuePRNumber"),
                    dataIndex: "issueNumber",
                    width: 110,
                    render: (v: number, link) => {
                      const base = repoBase(link.project);
                      if (base && v) {
                        return (
                          <a
                            href={`${base}/issues/${v}`}
                            target="_blank"
                            rel="noreferrer"
                            title={`${base}/issues/${v}`}
                          >
                            #{v}
                            <ExportOutlined style={{ marginLeft: 4, fontSize: 11 }} />
                          </a>
                        );
                      }
                      return v ? `#${v}` : "-";
                    },
                  },
                  {
                    title: t("deliveries.prNumber"),
                    dataIndex: "prNumber",
                    width: 110,
                    render: (v: number, link) => {
                      const base = repoBase(link.project);
                      const href = link.prUrl || (base && v ? `${base}/pulls/${v}` : "");
                      if (href && v) {
                        return (
                          <a href={href} target="_blank" rel="noreferrer" title={href}>
                            #{v}
                            <ExportOutlined style={{ marginLeft: 4, fontSize: 11 }} />
                          </a>
                        );
                      }
                      return v ? `#${v}` : "-";
                    },
                  },
                  {
                    title: t("deliveries.relation"),
                    dataIndex: "relation",
                    width: 90,
                    render: (v: string) => <Tag color={v === "closes" ? "blue" : "default"}>{relationLabel(v)}</Tag>,
                  },
                  {
                    title: t("deliveries.prState"),
                    dataIndex: "prState",
                    width: 100,
                    render: (v: string) => {
                      const color = v === "merged" ? "purple" : v === "open" ? "success" : "default";
                      return <Tag color={color}>{prStateLabel(v)}</Tag>;
                    },
                  },
                  {
                    title: t("deliveries.source"),
                    dataIndex: "source",
                    width: 110,
                    render: (v: string) => sourceLabel(v),
                  },
                  {
                    title: t("deliveries.delivery"),
                    dataIndex: "delivery",
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                ]}
              />
            </>
          )}
        </AsyncView>
      )}
    </div>
  );
}
