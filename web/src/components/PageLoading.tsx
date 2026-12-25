import { Spin } from "antd";
import { useTranslation } from "react-i18next";

export interface PageLoadingProps {
  description?: string;
}

/** Full-page loading state with visible zh-CN text and accessibility status. */
export function PageLoading({ description }: PageLoadingProps) {
  const { t } = useTranslation();
  return (
    <div className="page-center" role="status" aria-live="polite" aria-busy="true">
      <div className="page-feedback">
        <Spin size="large" />
        <span className="page-feedback-text">{description ?? t("common.loading")}</span>
      </div>
    </div>
  );
}
