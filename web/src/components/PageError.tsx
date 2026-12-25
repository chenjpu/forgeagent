import { Button, Result } from "antd";
import { useTranslation } from "react-i18next";

import { errorMessageKey } from "../lib/errors";

export interface PageErrorProps {
  error?: unknown;
  title?: string;
  description?: string;
  onRetry?: () => void;
  retrying?: boolean;
}

/** Unified error state; Connect errors become zh-CN text without raw server messages. */
export function PageError({ error, title, description, onRetry, retrying }: PageErrorProps) {
  const { t } = useTranslation();
  return (
    <div className="page-center">
      <Result
        status="error"
        title={title ?? t(errorMessageKey(error))}
        subTitle={description}
        extra={
          onRetry ? (
            <Button type="primary" loading={retrying} onClick={onRetry}>
              {t("common.retry")}
            </Button>
          ) : undefined
        }
      />
    </div>
  );
}
