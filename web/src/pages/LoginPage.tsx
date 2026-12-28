import { LockOutlined, ThunderboltOutlined, UserOutlined } from "@ant-design/icons";
import { Alert, Button, Card, Form, Input, Typography } from "antd";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Navigate, useLocation, useNavigate } from "react-router";

import { PageLoading } from "../components/PageLoading";
import { useLogin, useMe } from "../features/auth/hooks";
import { hasToken } from "../lib/auth";
import { errorMessageKey } from "../lib/errors";
import { safeRedirectPath } from "../lib/redirect";

interface LoginFormValues {
  username: string;
  password: string;
}

export function LoginPage() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const [initialToken] = useState(() => hasToken());
  const me = useMe({ enabled: initialToken });
  const login = useLogin();
  const [errorKey, setErrorKey] = useState<string | null>(null);
  const target = safeRedirectPath(location.state);

  if (initialToken && me.isPending) {
    return <PageLoading />;
  }

  if (initialToken && me.data?.user) {
    return <Navigate to={target} replace />;
  }

  const handleFinish = async (values: LoginFormValues) => {
    setErrorKey(null);
    try {
      await login.mutateAsync(values);
      navigate(target, { replace: true });
    } catch (error) {
      setErrorKey(errorMessageKey(error, "login"));
    }
  };

  return (
    <main className="login-page">
      <Card className="login-card" variant="borderless">
        <div className="login-brand">
          <span className="login-logo" aria-hidden="true">
            <ThunderboltOutlined />
          </span>
          <div>
            <Typography.Title level={3} style={{ margin: 0 }}>
              {t("app.title")}
            </Typography.Title>
            <Typography.Text type="secondary">{t("app.subtitle")}</Typography.Text>
          </div>
        </div>
        <Typography.Paragraph type="secondary" className="login-description">
          {t("login.description")}
        </Typography.Paragraph>
        {errorKey ? <Alert type="error" showIcon title={t(errorKey)} style={{ marginBottom: 16 }} /> : null}
        <Form<LoginFormValues>
          layout="vertical"
          requiredMark={false}
          autoComplete="on"
          onFinish={handleFinish}
          onValuesChange={() => setErrorKey(null)}
        >
          <Form.Item
            label={t("login.username")}
            name="username"
            rules={[{ required: true, whitespace: true, message: t("login.usernameRequired") }]}
          >
            <Input
              prefix={<UserOutlined />}
              placeholder={t("login.usernamePlaceholder")}
              autoComplete="username"
              size="large"
            />
          </Form.Item>
          <Form.Item
            label={t("login.password")}
            name="password"
            rules={[{ required: true, message: t("login.passwordRequired") }]}
          >
            <Input.Password
              prefix={<LockOutlined />}
              placeholder={t("login.passwordPlaceholder")}
              autoComplete="current-password"
              size="large"
            />
          </Form.Item>
          <Form.Item>
            <Button type="primary" htmlType="submit" block size="large" loading={login.isPending}>
              {login.isPending ? t("login.submitting") : t("login.submit")}
            </Button>
          </Form.Item>
        </Form>
        <Typography.Paragraph type="secondary" style={{ marginBottom: 0, fontSize: 12 }}>
          {t("login.note")}
        </Typography.Paragraph>
      </Card>
    </main>
  );
}
