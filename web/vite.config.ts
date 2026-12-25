import path from "node:path";
import { fileURLToPath } from "node:url";

import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

const webRoot = path.dirname(fileURLToPath(import.meta.url));
const apiTarget = process.env.VITE_DEV_API_TARGET ?? "http://127.0.0.1:18788";

// 开发/预览时把 Connect RPC 与健康检查同源代理到 Go 控制面。
const proxy = {
  "/forgeagent.v1.": { target: apiTarget, changeOrigin: false },
  "/healthz": { target: apiTarget, changeOrigin: false },
};

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@": path.resolve(webRoot, "src"),
    },
  },
  server: {
    port: 3000,
    proxy,
  },
  preview: {
    port: 4173,
    proxy,
  },
});
