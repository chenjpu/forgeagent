import {
  AppstoreOutlined,
  AuditOutlined,
  BarChartOutlined,
  BugOutlined,
  CommentOutlined,
  GithubOutlined,
  HistoryOutlined,
  InboxOutlined,
  LogoutOutlined,
  MenuOutlined,
  ProjectOutlined,
  RobotOutlined,
  StarOutlined,
  TeamOutlined,
  ThunderboltOutlined,
} from "@ant-design/icons";
import { Button, Drawer, Layout, Menu, Space, Tag, Typography } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Outlet, useLocation, useNavigate } from "react-router";

import { useLogout, useMe } from "../features/auth/hooks";
import { systemClient } from "../lib/clients";

const REPO_URL = "https://github.com/chenjpu/forgeagent";

const { Header, Sider, Content } = Layout;

export function AppLayout() {
  const { t } = useTranslation();
  const location = useLocation();
  const navigate = useNavigate();
  const me = useMe();
  const logout = useLogout();
  const [navOpen, setNavOpen] = useState(false);
  const [isDesktop, setIsDesktop] = useState(() => window.matchMedia("(min-width: 992px)").matches);
  const user = me.data?.user;
  const health = useQuery({
    queryKey: ["system", "health"],
    queryFn: () => systemClient.health({}),
    staleTime: 5 * 60_000,
    retry: false,
  });

  useEffect(() => {
    const media = window.matchMedia("(min-width: 992px)");
    const handleChange = () => setIsDesktop(media.matches);
    handleChange();
    media.addEventListener("change", handleChange);
    return () => media.removeEventListener("change", handleChange);
  }, []);

  useEffect(() => {
    setNavOpen(false);
  }, [location.pathname]);

  const items = [
    { key: "/", icon: <AppstoreOutlined />, label: t("nav.overview") },
    { key: "/projects", icon: <ProjectOutlined />, label: t("nav.projects") },
    { key: "/deliveries", icon: <ThunderboltOutlined />, label: t("nav.deliveries") },
    { key: "/sessions", icon: <InboxOutlined />, label: t("nav.sessions") },
    { key: "/replies", icon: <CommentOutlined />, label: t("nav.replies") },
    { key: "/usage", icon: <BarChartOutlined />, label: t("nav.usage") },
    { key: "/dlq", icon: <BugOutlined />, label: t("nav.dlq") },
    ...(user?.role === "owner" || user?.role === "admin"
      ? [
          { key: "/agents", icon: <RobotOutlined />, label: t("nav.agents") },
          { key: "/audit", icon: <AuditOutlined />, label: t("nav.audit") },
          { key: "/revisions", icon: <HistoryOutlined />, label: t("nav.revisions") },
        ]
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

  const handleNavigate = (key: string) => {
    setNavOpen(false);
    navigate(key);
  };

  const aboutFooter = (
    <div className="app-sider-about">
      <Space size={8} wrap>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {t("about.version")} <span className="mono">{health.data?.version || "-"}</span>
        </Typography.Text>
        <Button
          size="small"
          type="primary"
          ghost
          icon={<StarOutlined />}
          href={REPO_URL}
          target="_blank"
          rel="noreferrer"
          title={t("about.starHint")}
        >
          {t("about.star")}
        </Button>
      </Space>
      <Typography.Link
        href={REPO_URL}
        target="_blank"
        rel="noreferrer"
        className="mono app-sider-repo"
        title={REPO_URL}
      >
        <GithubOutlined /> github.com/chenjpu/forgeagent
      </Typography.Link>
    </div>
  );

  return (
    <Layout className="app-shell">
      <a className="skip-link" href="#main-content">
        {t("nav.skipToContent")}
      </a>
      <Header className="app-header">
        <Space size={8} className="app-header-left">
          {!isDesktop ? (
            <Button
              type="text"
              className="nav-toggle"
              aria-label={t("nav.openMenu")}
              icon={<MenuOutlined />}
              onClick={() => setNavOpen(true)}
            />
          ) : null}
          <Typography.Title level={4} className="app-brand">
            <ThunderboltOutlined className="app-brand-icon" />
            <span>{t("app.title")}</span>
            {isDesktop ? <span className="app-brand-subtitle">· {t("app.subtitle")}</span> : null}
          </Typography.Title>
        </Space>
        <Space size={8}>
          {user ? (
            <Space size={6}>
              <span style={{ color: "#fff" }}>{user.displayName || user.username}</span>
              <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                {t(`roles.${user.role}`, { defaultValue: user.role })}
              </Tag>
            </Space>
          ) : null}
          <Button
            className="logout-button"
            icon={<LogoutOutlined />}
            aria-label={t("nav.logout")}
            loading={logout.isPending}
            onClick={() => void handleLogout()}
          >
            {isDesktop ? t("nav.logout") : null}
          </Button>
        </Space>
      </Header>
      <Layout>
        {isDesktop ? (
          <Sider width={220} theme="light" className="app-sider">
            <div className="app-sider-inner">
              <Menu
                mode="inline"
                selectedKeys={[selectedKey]}
                items={items}
                onClick={({ key }) => handleNavigate(key)}
                style={{ flex: 1, borderInlineEnd: 0 }}
              />
              {aboutFooter}
            </div>
          </Sider>
        ) : (
          <Drawer
            open={navOpen}
            onClose={() => setNavOpen(false)}
            placement="left"
            width={260}
            title={t("app.title")}
            styles={{ body: { padding: 0 } }}
          >
            <div className="app-sider-inner app-sider-inner-drawer">
              <Menu
                mode="inline"
                selectedKeys={[selectedKey]}
                items={items}
                onClick={({ key }) => handleNavigate(key)}
                style={{ flex: 1, borderInlineEnd: 0 }}
              />
              {aboutFooter}
            </div>
          </Drawer>
        )}
        <Content id="main-content" className="app-content" tabIndex={-1}>
          <Outlet />
        </Content>
      </Layout>
    </Layout>
  );
}
