import { EyeOutlined, SearchOutlined } from "@ant-design/icons";
import { Button, Card, Descriptions, Drawer, Input, Space, Table, Typography } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { replyClient } from "../lib/clients";
import { matchesQuery } from "../lib/filter";
import { POLL_MEDIUM_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { Reply } from "../gen/forgeagent/v1/runtime_pb";

export function RepliesPage() {
  const { t } = useTranslation();
  const [query, setQuery] = useState("");
  const [detail, setDetail] = useState<Reply | null>(null);
  const replies = useQuery({
    queryKey: ["replies"],
    queryFn: () => replyClient.listReplies({ limit: 100 }),
    ...pollQuery(POLL_MEDIUM_MS),
  });

  const rows = replies.data?.replies ?? [];
  const filtered = useMemo(
    () =>
      rows.filter((r) =>
        matchesQuery(query, r.project, r.key, r.delivery, r.sessionId, r.workerId, r.domain, r.number, r.excerpt),
      ),
    [query, rows],
  );
  const hasFilters = Boolean(query.trim());

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("replies.title")}</h2>
          <p className="page-subtitle">{t("replies.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_MEDIUM_MS}
          updatedAt={replies.dataUpdatedAt}
          loading={replies.isFetching}
          onRefresh={() => replies.refetch()}
        />
      </div>
      <Card>
        <AsyncView
          query={replies}
          isEmpty={(d) => d.replies.length === 0}
          emptyTitle={t("replies.empty")}
          onRetry={() => void replies.refetch()}
          retrying={replies.isFetching}
        >
          {() => (
            <>
              <Space wrap className="table-toolbar" size={12}>
                <Input
                  allowClear
                  prefix={<SearchOutlined />}
                  placeholder={t("replies.searchPlaceholder")}
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
                <Button onClick={() => setQuery("")} disabled={!hasFilters}>
                  {t("common.clearFilters")}
                </Button>
                <Typography.Text type="secondary">
                  {t("common.totalItems", { total: filtered.length })}
                </Typography.Text>
              </Space>
              <Table<Reply>
                rowKey={(r) => `${r.time}:${r.delivery}:${r.key}`}
                size="small"
                pagination={{
                  pageSize: 20,
                  showSizeChanger: true,
                  showTotal: (total) => t("common.totalItems", { total }),
                }}
                locale={{ emptyText: hasFilters ? t("replies.emptyFiltered") : t("common.empty") }}
                dataSource={filtered}
                scroll={{ x: 1200 }}
                columns={[
                  { title: t("replies.time"), dataIndex: "time", width: 190, render: (v) => formatDateTime(v) },
                  { title: t("replies.project"), dataIndex: "project", width: 110 },
                  {
                    title: t("replies.key"),
                    dataIndex: "key",
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                  {
                    title: t("replies.comment"),
                    dataIndex: "commentId",
                    width: 100,
                    render: (v: bigint) => (v ? `#${v.toString()}` : "-"),
                  },
                  {
                    title: t("replies.delivery"),
                    dataIndex: "delivery",
                    render: (v: string) => <span className="mono">{v}</span>,
                  },
                  {
                    title: t("replies.session"),
                    dataIndex: "sessionId",
                    render: (v: string) => <span className="mono">{v || "-"}</span>,
                  },
                  { title: t("replies.bytes"), dataIndex: "bytes", width: 90 },
                  { title: t("replies.excerpt"), dataIndex: "excerpt", ellipsis: true, render: (v) => v || "-" },
                  {
                    title: t("common.actions"),
                    fixed: "right",
                    width: 90,
                    render: (_: unknown, r) => (
                      <Button size="small" icon={<EyeOutlined />} onClick={() => setDetail(r)}>
                        {t("common.details")}
                      </Button>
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
        title={t("replies.detailTitle")}
        width="min(600px, 100vw)"
      >
        {detail ? (
          <Descriptions size="small" column={1} bordered>
            <Descriptions.Item label={t("replies.time")}>{formatDateTime(detail.time)}</Descriptions.Item>
            <Descriptions.Item label={t("replies.project")}>{detail.project || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("replies.workerId")}>{detail.workerId || "-"}</Descriptions.Item>
            <Descriptions.Item label={t("replies.key")}>
              <Typography.Text className="mono" copyable>
                {detail.key || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("replies.domain")}>
              {detail.domain ? `${detail.domain}${detail.number ? ` #${detail.number}` : ""}` : "-"}
            </Descriptions.Item>
            <Descriptions.Item label={t("replies.delivery")}>
              <Typography.Text className="mono" copyable>
                {detail.delivery || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("replies.comment")}>
              {detail.commentId ? `#${detail.commentId.toString()}` : "-"}
            </Descriptions.Item>
            <Descriptions.Item label={t("replies.replayOf")}>
              <Typography.Text className="mono" copyable>
                {detail.replayOf || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("replies.session")}>
              <Typography.Text className="mono" copyable>
                {detail.sessionId || "-"}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label={t("replies.bytes")}>{detail.bytes}</Descriptions.Item>
            <Descriptions.Item label={t("replies.excerpt")}>
              <div style={{ whiteSpace: "pre-wrap", wordBreak: "break-word" }}>{detail.excerpt || "-"}</div>
            </Descriptions.Item>
          </Descriptions>
        ) : null}
      </Drawer>
    </div>
  );
}
