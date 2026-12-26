// Helpers for exporting a registered worker's minimal worker.json config.
// The exported config intentionally accepts no token material: the one-time
// token is shown separately and referenced through worker_token_env so it is
// not written into config files or committed to repositories.

export interface WorkerRegistrationConfigInput {
  workerId: string;
  tokenEnv: string;
  controlUrl: string;
  workspaceRoot?: string;
  opencodeUrl?: string;
}

export function buildWorkerRegistrationConfig(input: WorkerRegistrationConfigInput): string {
  const config = {
    control_url: input.controlUrl.trim().replace(/\/+$/, ""),
    worker_token_env: input.tokenEnv.trim(),
    worker_id: input.workerId.trim(),
    heartbeat_interval: "15s",
    state_store: "jetstream",
    reconcile_interval: "5m",
    reconcile_lookback: "24h",
    reconcile_on_start: false,
    workspace_root: input.workspaceRoot ?? "./var/workspaces",
    opencode: {
      url: input.opencodeUrl ?? "http://127.0.0.1:28894",
      agent: "general",
      wait_timeout: "10m",
    },
    retry: {
      max_attempts: 3,
      backoff: "2s",
    },
    projects: [],
  };
  return `${JSON.stringify(config, null, 2)}\n`;
}

/** Returns a filesystem-safe worker config file name for an agent id. */
export function workerConfigFileName(workerId: string): string {
  const safe =
    workerId
      .trim()
      .replace(/[^A-Za-z0-9._-]+/g, "_")
      .replace(/^_+|_+$/g, "") || "worker";
  return `worker.${safe}.json`;
}
