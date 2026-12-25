import { createConnectTransport } from "@connectrpc/connect-web";

import { getToken } from "./auth";

const baseUrl = (import.meta.env.VITE_API_BASE_URL ?? "").trim() || "/";

// Same-origin by default: in production the control binary serves the SPA and
// Connect endpoints; in dev Vite proxies /forgeagent.v1.* to the control plane.
export const transport = createConnectTransport({
  baseUrl,
  fetch: (input, init) => {
    const headers = new Headers(init?.headers);
    const token = getToken();
    if (token) {
      headers.set("Authorization", `Bearer ${token}`);
    }
    return globalThis.fetch(input, {
      ...init,
      headers,
      credentials: "same-origin",
    });
  },
});
