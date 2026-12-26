import {
  AppstoreOutlined,
  BugOutlined,
  CommentOutlined,
  InboxOutlined,
  LogoutOutlined,
  ProjectOutlined,
  ReloadOutlined,
  RobotOutlined,
  TeamOutlined,
  ThunderboltOutlined,
} from "@ant-design/icons";
import { Button, Layout, Menu, Space, Tag, Typography } from "antd";
import { useIsFetching, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Outlet, useLocation, useNavigate } from "react-router";

import { useLogout, useMe } from "../features/auth/hooks";

const { Header, Sider, Content } = Layout;

export function AppLayout() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const me = useMe();
  const logout = useLogout();
  const fetching = useIsFetching();
  const user = me.data?.user;

  const items = [
    { key: "/", icon: <AppstoreOutlined />, label: t("nav.overview") },
    { key: "/projects", icon: <ProjectOutlined />, label: t("nav.projects") },
    { key: "/deliveries", icon: <ThunderboltOutlined />, label: t("nav.deliveries") },
    { key: "/sessions", icon: <InboxOutlined />, label: t("nav.sessions") },
    { key: "/replies", icon: <CommentOutlined />, label: t("nav.replies") },
    { key: "/dlq", icon: <BugOutlined />, label: t("nav.dlq") },
    ...(user?.role === "owner" || user?.role === "admin"
      ? [{ key: "/agents", icon: <RobotOutlined />, label: t("nav.agents") }]
      : []),
    ...(user?.role === "owner"
      ? [{ key: "/users", icon: <TeamOutlined />, label: t("nav.users") }]
      : []),
  ];

  const selectedKey =
    items
      .map((item) => item.key)
      .filter((key) => key !== "/" && (location.pathname === key || location.pathname.startsWith(`${key}/`)))
      .sort((a, b) => b.length - a.length)[0] ?? "/";

  const handleLogout = async () => {
    await logout.mutateAsync();
    navigate("/login", { replace: true });
  };

  return (
    <Layout className="app-shell">
      <Header className="app-header">
        <Typography.Title level={4} className="app-brand">
          {t("app.title")} <span style={{ fontWeight: 400, opacity: 0.75 }}>· {t("app.subtitle")}</span>
        </Typography.Title>
        <Space>
          {user ? (
            <Space size={6}>
              <span style={{ color: "#fff" }}>{user.displayName || user.username}</span>
              <Tag color="blue">{t(`roles.${user.role}`, { defaultValue: user.role })}</Tag>
            </Space>
          ) : null}
          <Button
            icon={<ReloadOutlined />}
            loading={fetching > 0}
            onClick={() => void queryClient.invalidateQueries()}
          >
            {t("nav.refresh")}
          </Button>
          <Button
            icon={<LogoutOutlined />}
            loading={logout.isPending}
            onClick={() => void handleLogout()}
          >
            {t("nav.logout")}
          </Button>
        </Space>
      </Header>
      <Layout>
        <Sider width={220} theme="light" breakpoint="lg" collapsedWidth="0">
          <Menu
            mode="inline"
            selectedKeys={[selectedKey]}
            items={items}
            onClick={({ key }) => navigate(key)}
            style={{ height: "100%", borderInlineEnd: 0 }}
          />
        </Sider>
        <Content className="app-content">
          <Outlet />
        </Content>
      </Layout>
    </Layout>
  );
}
