import { Navigate, Outlet, useLocation } from "react-router";

import { PageError } from "../../components/PageError";
import { PageLoading } from "../../components/PageLoading";
import { clearBasicAuth, hasBasicAuth } from "../../lib/auth";
import { isUnauthenticated } from "../../lib/errors";
import { useOverview } from "./hooks";

/**
 * Route guard: requires stored Basic Auth credentials and validates them by
 * calling SystemService.GetOverview. Unauthenticated users are redirected to
 * /login while preserving the internal return path.
 */
export function RequireAuth() {
  const location = useLocation();
  const me = useOverview({ enabled: hasBasicAuth() });

  if (!hasBasicAuth()) {
    const from = `${location.pathname}${location.search}${location.hash}`;
    return <Navigate to="/login" replace state={{ from }} />;
  }

  if (me.isPending) {
    return <PageLoading />;
  }

  if (me.isError) {
    if (isUnauthenticated(me.error)) {
      clearBasicAuth();
      const from = `${location.pathname}${location.search}${location.hash}`;
      return <Navigate to="/login" replace state={{ from }} />;
    }
    return (
      <PageError
        error={me.error}
        onRetry={() => void me.refetch()}
        retrying={me.isFetching}
      />
    );
  }

  return <Outlet />;
}
