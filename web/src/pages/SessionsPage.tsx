import { SearchOutlined, UndoOutlined } from "@ant-design/icons";
import { App, Button, Card, Input, Space, Table, Tabs, Tag, Tooltip, Typography } from "antd";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { AsyncView } from "../components/AsyncView";
import { AutoRefresh } from "../components/AutoRefresh";
import { overviewQueryKey, useMe } from "../features/auth/hooks";
import { stateClient } from "../lib/clients";
import { errorMessageKey } from "../lib/errors";
import { matchesQuery } from "../lib/filter";
import { POLL_FAST_MS, pollQuery } from "../lib/polling";
import { formatDateTime } from "../lib/time";
import type { Pending, Resource } from "../gen/forgeagent/v1/runtime_pb";

export function SessionsPage() {
  const { t } = useTranslation();
  const { message, modal } = App.useApp();
  const queryClient = useQueryClient();
  const me = useMe();
  const role = me.data?.user?.role ?? "viewer";
  const canOperator = role === "owner" || role === "admin" || role === "operator";
  const [query, setQuery] = useState("");
  const [activeTab, setActiveTab] = useState("resources");
  const state = useQuery({
    queryKey: ["state"],
    queryFn: () => stateClient.getState({}),
    ...pollQuery(POLL_FAST_MS),
  });
  const resetSession = useMutation({
    mutationFn: (key: string) => stateClient.resetSession({ key }),
    onSuccess: async (res) => {
      message.success(t("sessions.resetDone", { key: res.key }));
      await queryClient.invalidateQueries({ queryKey: ["state"] });
      await queryClient.invalidateQueries({ queryKey: overviewQueryKey });
    },
    onError: (err) => message.error(t(errorMessageKey(err))),
  });

  const confirmReset = (key: string) => {
    modal.confirm({
      title: t("sessions.reset"),
      content: t("sessions.resetConfirm", { key }),
      onOk: () => resetSession.mutateAsync(key),
    });
  };

  const data = state.data;
  const resources = data?.resources ?? [];
  const pending = data?.pending ?? [];
  const filteredResources = useMemo(
    () =>
      resources.filter((r) =>
        matchesQuery(
          query,
          r.key,
          r.sessionId,
          r.title,
          r.branch,
          r.pullRequestUrl,
          r.project,
          r.domain,
          r.number,
          r.contextStage,
          r.lastRotationReason,
          r.checkpoint?.goal,
          r.checkpoint?.lastReplyExcerpt,
        ),
      ),
    [query, resources],
  );
  const filteredPending = useMemo(
    () => pending.filter((p) => matchesQuery(query, p.key, p.delivery, p.kind, p.action, p.actor)),
    [pending, query],
  );
  const hasFilters = Boolean(query.trim());
  const activeCount = activeTab === "pending" ? filteredPending.length : filteredResources.length;

  return (
    <div>
      <div className="page-header">
        <div>
          <h2>{t("sessions.title")}</h2>
          <p className="page-subtitle">{t("sessions.subtitle")}</p>
        </div>
        <AutoRefresh
          intervalMs={POLL_FAST_MS}
          updatedAt={state.dataUpdatedAt}
          loading={state.isFetching}
          onRefresh={() => state.refetch()}
        />
      </div>

      <AsyncView query={state} isEmpty={() => false} onRetry={() => void state.refetch()} retrying={state.isFetching}>
        {() => (
          <>
            <Space wrap className="table-toolbar" size={12}>
              <Input
                allowClear
                prefix={<SearchOutlined />}
                placeholder={t("sessions.searchPlaceholder")}
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
              <Button onClick={() => setQuery("")} disabled={!hasFilters}>
                {t("common.clearFilters")}
              </Button>
              <Typography.Text type="secondary">
                {t("common.totalItems", { total: activeCount })}
              </Typography.Text>
            </Space>
            <Tabs
              activeKey={activeTab}
              onChange={setActiveTab}
              items={[
                {
                  key: "resources",
                  label: t("sessions.resourcesTab", { count: resources.length }),
                  children: (
                    <Card>
                      {resources.length === 0 ? (
                        <div className="page-subtitle">{t("sessions.emptyResources")}</div>
                      ) : (
                        <Table<Resource>
                  rowKey="key"
                  size="small"
                  pagination={{
                    pageSize: 20,
                    showSizeChanger: true,
                    showTotal: (total) => t("common.totalItems", { total }),
                  }}
                  locale={{ emptyText: hasFilters ? t("sessions.emptyFilteredResources") : t("common.empty") }}
                  dataSource={filteredResources}
                  scroll={{ x: 1580 }}
                  columns={[
                    {
                      title: t("sessions.key"),
                      dataIndex: "key",
                      render: (v: string) => <span className="mono">{v}</span>,
                    },
                    {
                      title: t("sessions.session"),
                      dataIndex: "sessionId",
                      render: (v: string) =>
                        v ? <span className="mono">{v}</span> : <Tag>{t("common.empty")}</Tag>,
                    },
                    { title: t("sessions.titleCol"), dataIndex: "title", render: (v) => v || "-" },
                    { title: t("sessions.deliveries"), dataIndex: "deliveries" },
                    { title: t("sessions.lastComment"), dataIndex: "lastCommentId" },
                    {
                      title: t("sessions.context"),
                      key: "context",
                      width: 190,
                      render: (_: unknown, r) => {
                        const hasContext = r.contextTurns > 0 || Boolean(r.contextStage) || Boolean(r.lastRotationReason);
                        if (!hasContext) return "-";
                        const tip = [
                          r.contextStartedAt ? `started: ${formatDateTime(r.contextStartedAt)}` : "",
                          r.contextStage ? `stage: ${r.contextStage}` : "",
                          r.contextRotatedAt ? `rotated: ${formatDateTime(r.contextRotatedAt)}` : "",
                        ]
                          .filter(Boolean)
                          .join("\n");
                        return (
                          <Tooltip title={tip || undefined}>
                            <Space size={[4, 4]} wrap>
                              {r.contextTurns > 0 ? <Tag>{t("sessions.contextTurns", { turns: r.contextTurns })}</Tag> : null}
                              {r.lastRotationReason ? <Tag color="warning">{r.lastRotationReason}</Tag> : null}
                            </Space>
                          </Tooltip>
                        );
                      },
                    },
                    {
                      title: t("sessions.checkpoint"),
                      key: "checkpoint",
                      width: 260,
                      render: (_: unknown, r) => {
                        const cp = r.checkpoint;
                        if (!cp || (!cp.goal && !cp.lastReplyExcerpt)) return "-";
                        const detail = [
                          cp.goal ? `goal: ${cp.goal}` : "",
                          cp.stage ? `stage: ${cp.stage}` : "",
                          cp.confirmed.length ? `confirmed: ${cp.confirmed.join("; ")}` : "",
                          cp.openQuestions.length ? `open questions: ${cp.openQuestions.join("; ")}` : "",
                          cp.lastReplyExcerpt ? `reply #${cp.lastReplyId}: ${cp.lastReplyExcerpt}` : "",
                          cp.updatedAt ? `updated: ${formatDateTime(cp.updatedAt)} (${cp.updatedByDelivery || cp.source || "-"})` : "",
                        ]
                          .filter(Boolean)
                          .join("\n");
                        return (
                          <Tooltip title={<div style={{ whiteSpace: "pre-wrap" }}>{detail}</div>}>
                            <Typography.Text ellipsis style={{ maxWidth: 230 }}>
                              {cp.goal || cp.lastReplyExcerpt}
                            </Typography.Text>
                          </Tooltip>
                        );
                      },
                    },
                    {
                      title: t("sessions.branch"),
                      dataIndex: "branch",
                      render: (v: string) => (v ? <span className="mono">{v}</span> : "-"),
                    },
                    {
                      title: t("sessions.pullRequest"),
                      dataIndex: "pullRequestUrl",
                      render: (v: string) =>
                        v ? (
                          <a href={v} target="_blank" rel="noreferrer">
                            {v}
                          </a>
                        ) : (
                          "-"
                        ),
                    },
                    { title: t("sessions.updated"), dataIndex: "updatedAt", render: (v) => formatDateTime(v) },
                    {
                      title: t("common.actions"),
                      render: (_: unknown, r) => (
                        <Button
                          size="small"
                          icon={<UndoOutlined />}
                          disabled={!canOperator || !r.sessionId}
                          loading={resetSession.isPending}
                          onClick={() => confirmReset(r.key)}
                        >
                          {t("sessions.reset")}
                        </Button>
                      ),
                    },
                          ]}
                        />
                      )}
                    </Card>
                  ),
                },
                {
                  key: "pending",
                  label: t("sessions.pendingTab", { count: pending.length }),
                  children: (
                    <Card>
                      {pending.length === 0 ? (
                        <div className="page-subtitle">{t("sessions.emptyPending")}</div>
                      ) : (
                        <Table<Pending>
                          rowKey={(p) => `${p.key}:${p.delivery}:${p.seq}`}
                          size="small"
                          pagination={{
                            pageSize: 20,
                            showSizeChanger: true,
                            showTotal: (total) => t("common.totalItems", { total }),
                          }}
                          locale={{ emptyText: hasFilters ? t("sessions.emptyFilteredPending") : t("common.empty") }}
                          dataSource={filteredPending}
                          scroll={{ x: 1000 }}
                          columns={[
                            {
                              title: t("sessions.key"),
                              dataIndex: "key",
                              render: (v: string) => <span className="mono">{v}</span>,
                            },
                            {
                              title: t("sessions.delivery"),
                              dataIndex: "delivery",
                              render: (v: string) => <span className="mono">{v}</span>,
                            },
                            { title: t("sessions.kind"), dataIndex: "kind" },
                            { title: t("sessions.action"), dataIndex: "action" },
                            { title: t("sessions.actor"), dataIndex: "actor", render: (v) => v || "-" },
                            { title: t("sessions.received"), dataIndex: "receivedAt", render: (v) => formatDateTime(v) },
                            { title: t("sessions.seq"), dataIndex: "seq" },
                          ]}
                        />
                      )}
                    </Card>
                  ),
                },
              ]}
            />
          </>
        )}
      </AsyncView>
    </div>
  );
}
