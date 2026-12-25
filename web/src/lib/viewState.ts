export type ViewState = "loading" | "error" | "empty" | "ready";

/** Minimal structural shape shared by TanStack Query results and test fakes. */
export interface QueryStateLike<T> {
  isPending: boolean;
  isError: boolean;
  error?: unknown;
  data: T | undefined;
}

/** Resolves the single UI state for a query so all pages render consistently. */
export function resolveQueryViewState<T>(
  query: QueryStateLike<T>,
  isEmpty: (data: T) => boolean = (data) => Array.isArray(data) && data.length === 0,
): ViewState {
  if (query.isPending) {
    return "loading";
  }
  if (query.isError) {
    return "error";
  }
  if (query.data === undefined || query.data === null || isEmpty(query.data)) {
    return "empty";
  }
  return "ready";
}
