import { describe, expect, it } from "vitest";

import { buildWorkerRegistrationConfig, workerConfigFileName } from "./agentConfig";

describe("agentConfig", () => {
  it("builds a minimal registration config using an env token reference", () => {
    const raw = buildWorkerRegistrationConfig({
      workerId: "worker-1",
      tokenEnv: "FORGEAGENT_WORKER_TOKEN_WORKER_1",
      controlUrl: "https://control.example/",
    });
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    expect(parsed.control_url).toBe("https://control.example");
    expect(parsed.worker_id).toBe("worker-1");
    expect(parsed.worker_token_env).toBe("FORGEAGENT_WORKER_TOKEN_WORKER_1");
    expect(parsed).not.toHaveProperty("worker_token");
    expect(parsed).not.toHaveProperty("nats_url");
    expect(parsed).not.toHaveProperty("relay_url");
    expect(parsed).not.toHaveProperty("kv_prefix");
    expect(parsed.state_store).toBe("jetstream");
    expect(parsed.projects).toEqual([]);
    expect(raw.endsWith("\n")).toBe(true);
  });

  it("trims values and applies optional overrides", () => {
    const raw = buildWorkerRegistrationConfig({
      workerId: " worker-2 ",
      tokenEnv: " TOKEN_ENV ",
      controlUrl: " http://127.0.0.1:18788/ ",
      workspaceRoot: "/srv/workspaces",
      opencodeUrl: "http://127.0.0.1:28895",
    });
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    expect(parsed.control_url).toBe("http://127.0.0.1:18788");
    expect(parsed.worker_id).toBe("worker-2");
    expect(parsed.worker_token_env).toBe("TOKEN_ENV");
    expect(parsed.workspace_root).toBe("/srv/workspaces");
    expect((parsed.opencode as Record<string, unknown>).url).toBe("http://127.0.0.1:28895");
  });

  it("sanitizes download file names", () => {
    expect(workerConfigFileName("worker-1")).toBe("worker.worker-1.json");
    expect(workerConfigFileName("team/worker:1")).toBe("worker.team_worker_1.json");
    expect(workerConfigFileName("///")).toBe("worker.worker.json");
  });
});
