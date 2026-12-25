import type { ReactNode } from "react";

import { resolveQueryViewState, type QueryStateLike } from "../lib/viewState";
import { EmptyState } from "./EmptyState";
import { PageError } from "./PageError";
import { PageLoading } from "./PageLoading";

export interface AsyncViewProps<T> {
  query: QueryStateLike<T>;
  isEmpty?: (data: T) => boolean;
  emptyTitle?: string;
  emptyDescription?: string;
  emptyAction?: ReactNode;
  onRetry?: () => void;
  retrying?: boolean;
  children: (data: T) => ReactNode;
}

/** Renders loading/error/empty/ready consistently through the shared components. */
export function AsyncView<T>(props: AsyncViewProps<T>) {
  const { query, isEmpty, emptyTitle, emptyDescription, emptyAction, onRetry, retrying, children } =
    props;
  const state = resolveQueryViewState(query, isEmpty);
  if (state === "loading") return <PageLoading />;
  if (state === "error") return <PageError error={query.error} onRetry={onRetry} retrying={retrying} />;
  if (state === "empty") {
    return <EmptyState title={emptyTitle} description={emptyDescription} action={emptyAction} />;
  }
  return <>{children(query.data as T)}</>;
}
