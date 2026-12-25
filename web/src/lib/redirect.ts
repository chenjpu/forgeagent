/** Extracts a safe internal redirect path from router state; prevents open redirects. */
export function safeRedirectPath(state: unknown): string {
  if (state && typeof state === "object" && "from" in state) {
    const from = (state as { from?: unknown }).from;
    if (
      typeof from === "string" &&
      from.startsWith("/") &&
      !from.startsWith("//") &&
      !from.startsWith("/\\") &&
      !from.startsWith("/login")
    ) {
      return from;
    }
  }
  return "/";
}
