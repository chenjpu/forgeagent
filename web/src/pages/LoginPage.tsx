import { LockOutlined, UserOutlined } from "@ant-design/icons";
import { Alert, Button, Card, Form, Input, Typography } from "antd";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Navigate, useLocation, useNavigate } from "react-router";

import { PageLoading } from "../components/PageLoading";
import { useLogin, useOverview } from "../features/auth/hooks";
import { hasBasicAuth } from "../lib/auth";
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
  const [initialCreds] = useState(() => hasBasicAuth());
  const me = useOverview({ enabled: initialCreds });
  const login = useLogin();
  const [errorKey, setErrorKey] = useState<string | null>(null);
  const target = safeRedirectPath(location.state);

  if (initialCreds && me.isPending) {
    return <PageLoading />;
  }

  if (initialCreds && me.data) {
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
        <Typography.Title level={3} style={{ marginTop: 0 }}>
          {t("app.title")}
        </Typography.Title>
        <Typography.Paragraph type="secondary">{t("login.description")}</Typography.Paragraph>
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
