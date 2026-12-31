import { lazy, Suspense } from "react";
import { createBrowserRouter, Navigate } from "react-router";

import { PageLoading } from "./components/PageLoading";
import { RequireAuth } from "./features/auth/RequireAuth";
import { AppLayout } from "./pages/AppLayout";

const LoginPage = lazy(() =>
  import("./pages/LoginPage").then((module) => ({ default: module.LoginPage })),
);
const OverviewPage = lazy(() =>
  import("./pages/OverviewPage").then((module) => ({ default: module.OverviewPage })),
);
const ProjectsPage = lazy(() =>
  import("./pages/ProjectsPage").then((module) => ({ default: module.ProjectsPage })),
);
const DeliveriesPage = lazy(() =>
  import("./pages/DeliveriesPage").then((module) => ({ default: module.DeliveriesPage })),
);
const SessionsPage = lazy(() =>
  import("./pages/SessionsPage").then((module) => ({ default: module.SessionsPage })),
);
const RepliesPage = lazy(() =>
  import("./pages/RepliesPage").then((module) => ({ default: module.RepliesPage })),
);
const DLQPage = lazy(() =>
  import("./pages/DLQPage").then((module) => ({ default: module.DLQPage })),
);
const UsagePage = lazy(() =>
  import("./pages/UsagePage").then((module) => ({ default: module.UsagePage })),
);
const AuditPage = lazy(() =>
  import("./pages/AuditPage").then((module) => ({ default: module.AuditPage })),
);
const ConfigRevisionsPage = lazy(() =>
  import("./pages/ConfigRevisionsPage").then((module) => ({
    default: module.ConfigRevisionsPage,
  })),
);
const UsersPage = lazy(() =>
  import("./pages/UsersPage").then((module) => ({ default: module.UsersPage })),
);
const PlatformSettingsPage = lazy(() =>
  import("./pages/PlatformSettingsPage").then((module) => ({
    default: module.PlatformSettingsPage,
  })),
);
const AgentsPage = lazy(() =>
  import("./pages/AgentsPage").then((module) => ({ default: module.AgentsPage })),
);

function lazyNode(node: React.ReactNode) {
  return <Suspense fallback={<PageLoading />}>{node}</Suspense>;
}

export const router = createBrowserRouter([
  { path: "/login", element: lazyNode(<LoginPage />) },
  {
    element: <RequireAuth />,
    children: [
      {
        element: <AppLayout />,
        children: [
          { path: "/", element: lazyNode(<OverviewPage />) },
          { path: "/projects", element: lazyNode(<ProjectsPage />) },
          { path: "/deliveries", element: lazyNode(<DeliveriesPage />) },
          { path: "/sessions", element: lazyNode(<SessionsPage />) },
          { path: "/replies", element: lazyNode(<RepliesPage />) },
          { path: "/usage", element: lazyNode(<UsagePage />) },
          { path: "/audit", element: lazyNode(<AuditPage />) },
          { path: "/revisions", element: lazyNode(<ConfigRevisionsPage />) },
          { path: "/settings", element: lazyNode(<PlatformSettingsPage />) },
          { path: "/dlq", element: lazyNode(<DLQPage />) },
          { path: "/agents", element: lazyNode(<AgentsPage />) },
          { path: "/users", element: lazyNode(<UsersPage />) },
        ],
      },
    ],
  },
  { path: "*", element: <Navigate to="/" replace /> },
]);
