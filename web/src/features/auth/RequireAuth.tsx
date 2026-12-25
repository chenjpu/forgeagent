import { Navigate, Outlet, useLocation } from "react-router";

import { PageError } from "../../components/PageError";
import { PageLoading } from "../../components/PageLoading";
import { hasToken } from "../../lib/auth";
import { isUnauthenticated } from "../../lib/errors";
import { useMe } from "./hooks";

/**
 * Route guard: requires a session token and resolves the current user via
 * AuthService.Me. Invalid sessions clear the local token and redirect to /login.
 */
export function RequireAuth() {
  const location = useLocation();
  const me = useMe();

  if (!hasToken()) {
    const from = `${location.pathname}${location.search}${location.hash}`;
    return <Navigate to="/login" replace state={{ from }} />;
  }

  if (me.isPending) {
    return <PageLoading />;
  }

  if (me.isError) {
    if (isUnauthenticated(me.error)) {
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

  if (!me.data?.user) {
    const from = `${location.pathname}${location.search}${location.hash}`;
    return <Navigate to="/login" replace state={{ from }} />;
  }

  return <Outlet />;
}
