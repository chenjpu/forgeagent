import { Button, Card, Col, Empty, Input, Row, Space, Statistic, Table } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import type { UsageRecord } from "../gen/forgeagent/v1/usage_pb";
import { usageClient } from "../lib/clients";
import { POLL_MEDIUM_MS, pollQuery } from "../lib/polling";
import { formatDateTime, formatDuration } from "../lib/time";

function toNumber(value: bigint | undefined): number {
  return Number(value ?? 0n);
}

export function UsagePage() {
  const { t } = useTranslation();
  const [projectDraft, setProjectDraft] = useState("");
  const [workerDraft, setWorkerDraft] = useState("");
  const [projectFilter, setProjectFilter] = useState("");
  const [workerFilter, setWorkerFilter] = useState("");
  const usage = useQuery({
    queryKey: ["usage", projectFilter, workerFilter],
    queryFn: () =>
      usageClient.listUsage({
        limit: 200,
        project: projectFilter,
        workerId: workerFilter,
      }),
    ...pollQuery(POLL_MEDIUM_MS),
  });

  const applyFilter = () => {
    const nextProject = projectDraft.trim();
    const nextWorker = workerDraft.trim();
    if (nextProject === projectFilter && nextWorker === workerFilter) {
      void usage.refetch();
      return;
    }
    setProjectFilter(nextProject);
    setWorkerFilter(nextWorker);
  };

  const resetFilter = () => {
    setProjectDraft("");
    setWorkerDraft("");
    setProjectFilter("");
    setWorkerFilter("");
  };

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("usage.title")}</h2>
          <p className="page-subtitle">{t("usage.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_MEDIUM_MS}
          updatedAt={usage.dataUpdatedAt}
          loading={usage.isFetching}
          onRefresh={() => usage.refetch()}
        />
      </div>
      <Card>
        <Space wrap style={{ marginBottom: 16 }}>
          <Input
            allowClear
            placeholder={t("usage.filterProject")}
            value={projectDraft}
            onChange={(e) => setProjectDraft(e.target.value)}
            onPressEnter={applyFilter}
            style={{ width: 200 }}
          />
          <Input
            allowClear
            placeholder={t("usage.filterWorker")}
            value={workerDraft}
            onChange={(e) => setWorkerDraft(e.target.value)}
            onPressEnter={applyFilter}
            style={{ width: 200 }}
          />
          <Button type="primary" onClick={applyFilter}>
            {t("usage.applyFilter")}
          </Button>
          <Button onClick={resetFilter}>{t("usage.resetFilter")}</Button>
        </Space>
        <AsyncView
          query={usage}
          isEmpty={(d) => !d.available}
          emptyTitle={t("usage.unavailable")}
          emptyDescription={t("usage.unavailableHint")}
          onRetry={() => void usage.refetch()}
          retrying={usage.isFetching}
        >
          {(data) => (
            <>
              <Row gutter={[16, 16]} style={{ marginBottom: 16 }}>
                <Col xs={24} sm={12} lg={6}>
                  <Card size="small">
                    <Statistic title={t("usage.records")} value={toNumber(data.totals?.records)} />
                  </Card>
                </Col>
                <Col xs={24} sm={12} lg={6}>
                  <Card size="small">
                    <Statistic
                      title={t("usage.inputTokens")}
                      value={toNumber(data.totals?.inputTokens)}
                    />
                  </Card>
                </Col>
                <Col xs={24} sm={12} lg={6}>
                  <Card size="small">
                    <Statistic
                      title={t("usage.outputTokens")}
                      value={toNumber(data.totals?.outputTokens)}
                    />
                  </Card>
                </Col>
                <Col xs={24} sm={12} lg={6}>
                  <Card size="small">
                    <Statistic
                      title={t("usage.duration")}
                      value={formatDuration(toNumber(data.totals?.durationMs))}
                    />
                  </Card>
                </Col>
              </Row>
              {data.records.length === 0 ? (
                <Empty description={t("usage.empty")} />
              ) : (
                <Table<UsageRecord>
                  rowKey={(r) => `${r.workerId}:${r.delivery}:${r.time}`}
                  size="small"
                  pagination={{
                    pageSize: 20,
                    showSizeChanger: true,
                    showTotal: (total) => t("common.totalItems", { total }),
                  }}
                  dataSource={data.records}
                  scroll={{ x: 1100 }}
                  columns={[
                    { title: t("usage.time"), dataIndex: "time", width: 190, render: (v) => formatDateTime(v) },
                    { title: t("usage.project"), dataIndex: "project", width: 110 },
                    {
                      title: t("usage.workerId"),
                      dataIndex: "workerId",
                      width: 100,
                      render: (v: string) => <span className="mono">{v}</span>,
                    },
                    {
                      title: t("usage.delivery"),
                      dataIndex: "delivery",
                      render: (v: string) => <span className="mono">{v}</span>,
                    },
                    {
                      title: t("usage.session"),
                      dataIndex: "sessionId",
                      render: (v: string) => <span className="mono">{v || "-"}</span>,
                    },
                    { title: t("usage.model"), dataIndex: "model", render: (v: string) => v || "-" },
                    {
                      title: t("usage.inputTokensCol"),
                      dataIndex: "inputTokens",
                      width: 120,
                      render: (v: bigint) => v.toString(),
                    },
                    {
                      title: t("usage.outputTokensCol"),
                      dataIndex: "outputTokens",
                      width: 120,
                      render: (v: bigint) => v.toString(),
                    },
                    {
                      title: t("usage.durationCol"),
                      dataIndex: "durationMs",
                      width: 120,
                      render: (v: bigint) => (
                        <span className="mono" title={`${v.toString()} ms`}>
                          {formatDuration(v)}
                        </span>
                      ),
                    },
                  ]}
                />
              )}
            </>
          )}
        </AsyncView>
      </Card>
    </div>
  );
}
