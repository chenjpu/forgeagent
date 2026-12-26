import { ReloadOutlined } from "@ant-design/icons";
import { Button, Card, Table } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { replyClient } from "../lib/clients";
import { POLL_MEDIUM_MS, pollQuery } from "../lib/polling";
import type { Reply } from "../gen/forgeagent/v1/runtime_pb";

export function RepliesPage() {
  const { t } = useTranslation();
  const replies = useQuery({
    queryKey: ["replies"],
    queryFn: () => replyClient.listReplies({ limit: 100 }),
    ...pollQuery(POLL_MEDIUM_MS),
  });

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("replies.title")}</h2>
          <p className="page-subtitle">{t("replies.subtitle")}</p>
        </div>
        <Button
          icon={<ReloadOutlined />}
          loading={replies.isFetching}
          onClick={() => void replies.refetch()}
        >
          {t("common.refresh")}
        </Button>
      </div>
      <Card>
        <AsyncView
          query={replies}
          isEmpty={(d) => d.replies.length === 0}
          emptyTitle={t("replies.empty")}
          onRetry={() => void replies.refetch()}
          retrying={replies.isFetching}
        >
          {(data) => (
            <Table<Reply>
              rowKey={(r) => `${r.time}:${r.delivery}:${r.key}`}
              size="small"
              pagination={{ pageSize: 20 }}
              dataSource={data.replies}
              scroll={{ x: 1100 }}
              columns={[
                { title: t("replies.time"), dataIndex: "time", width: 190 },
                { title: t("replies.project"), dataIndex: "project", width: 110 },
                {
                  title: t("replies.key"),
                  dataIndex: "key",
                  render: (v: string) => <span className="mono">{v}</span>,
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
                { title: t("replies.excerpt"), dataIndex: "excerpt", render: (v) => v || "-" },
              ]}
            />
          )}
        </AsyncView>
      </Card>
    </div>
  );
}
