import { ReloadOutlined } from "@ant-design/icons";
import { Button, Space, Tooltip, Typography } from "antd";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

/** Keep the spinning state visible long enough even for very fast responses. */
const MIN_REFRESH_VISIBLE_MS = 600;

export interface AutoRefreshProps {
  intervalMs: number;
  updatedAt?: number;
  loading?: boolean;
  onRefresh: () => void | Promise<unknown>;
}

/**
 * Shows a live countdown until the next automatic poll and lets users trigger
 * an immediate refresh. The countdown resets whenever a poll updates data
 * (updatedAt changes) or the user clicks refresh.
 */
export function AutoRefresh({ intervalMs, updatedAt = 0, loading = false, onRefresh }: AutoRefreshProps) {
  const { t } = useTranslation();
  const [deadline, setDeadline] = useState(() => Date.now() + intervalMs);
  const [now, setNow] = useState(() => Date.now());
  const [manualRefreshing, setManualRefreshing] = useState(false);
  const rawRefreshing = loading || manualRefreshing;
  const [visibleRefreshing, setVisibleRefreshing] = useState(rawRefreshing);
  const wasRawRefreshing = useRef(false);
  const refreshStartedAt = useRef(0);
  const refreshing = visibleRefreshing;

  useEffect(() => {
    if (rawRefreshing) {
      if (!wasRawRefreshing.current) {
        wasRawRefreshing.current = true;
        refreshStartedAt.current = Date.now();
        setVisibleRefreshing(true);
      }
      return;
    }
    if (!wasRawRefreshing.current) return;
    wasRawRefreshing.current = false;
    const elapsed = Date.now() - refreshStartedAt.current;
    const delay = Math.max(0, MIN_REFRESH_VISIBLE_MS - elapsed);
    if (delay === 0) {
      setVisibleRefreshing(false);
      return;
    }
    const timer = window.setTimeout(() => setVisibleRefreshing(false), delay);
    return () => window.clearTimeout(timer);
  }, [rawRefreshing]);

  // Only start a new countdown after the visible update finishes (or on
  // mount/data change while idle). While refreshing, the countdown text stays
  // hidden.
  useEffect(() => {
    if (!refreshing) {
      setDeadline(Date.now() + intervalMs);
      setNow(Date.now());
    }
  }, [intervalMs, updatedAt, refreshing]);

  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 250);
    return () => window.clearInterval(id);
  }, []);

  const remaining = Math.max(0, Math.ceil((deadline - now) / 1000));

  const handleRefresh = async () => {
    if (refreshing) return;
    setManualRefreshing(true);
    try {
      await onRefresh();
    } finally {
      setManualRefreshing(false);
    }
  };

  return (
    <Space size={4} className="auto-refresh">
      <Typography.Text
        type="secondary"
        className="auto-refresh-text"
        style={{ visibility: refreshing ? "hidden" : "visible" }}
      >
        {remaining > 0
          ? t("common.autoRefreshIn", { seconds: remaining })
          : t("common.autoRefreshSoon")}
      </Typography.Text>
      <Tooltip title={t("common.refreshNow")}>
        <Button
          type="text"
          size="small"
          aria-label={t("common.refreshNow")}
          disabled={refreshing}
          icon={<ReloadOutlined spin={refreshing} style={{ color: "#52c41a" }} />}
          onClick={() => void handleRefresh()}
        />
      </Tooltip>
    </Space>
  );
}
