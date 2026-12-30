/** Case-insensitive substring match across one or more display fields. */
export function matchesQuery(query: string, ...values: Array<string | number | undefined | null>): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return values.some((value) => String(value ?? "").toLowerCase().includes(needle));
}

/** Returns whether a skipped history row should be hidden by the default noise filter. */
export function isSkippedHistoryHidden(
  status: string,
  showSkipped: boolean,
  statusFilter?: string,
): boolean {
  if (status !== "skipped") return false;
  if (statusFilter === "skipped") return false;
  return !showSkipped;
}

/** Returns sorted, unique non-empty strings (useful for filter option lists). */
export function uniqueSorted(values: Array<string | undefined | null>): string[] {
  const set = new Set<string>();
  for (const value of values) {
    const text = String(value ?? "").trim();
    if (text) set.add(text);
  }
  return [...set].sort((a, b) => a.localeCompare(b));
}
