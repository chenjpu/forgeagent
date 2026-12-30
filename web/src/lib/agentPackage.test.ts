import { describe, expect, it } from "vitest";

import { agentPackageFileName, buildAgentPackageFiles, buildAgentPackageZip } from "./agentPackage";

const decoder = new TextDecoder();

function readStoredZip(bytes: Uint8Array): Map<string, string> {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const entries = new Map<string, string>();
  let offset = 0;
  while (offset + 30 <= bytes.length && view.getUint32(offset, true) === 0x04034b50) {
    expect(view.getUint16(offset + 8, true)).toBe(0);
    const size = view.getUint32(offset + 18, true);
    const nameLen = view.getUint16(offset + 26, true);
    const extraLen = view.getUint16(offset + 28, true);
    const name = decoder.decode(bytes.subarray(offset + 30, offset + 30 + nameLen));
    const dataStart = offset + 30 + nameLen + extraLen;
    entries.set(name, decoder.decode(bytes.subarray(dataStart, dataStart + size)));
    offset = dataStart + size;
  }
  const eocd = bytes.length - 22;
  expect(view.getUint32(eocd, true)).toBe(0x06054b50);
  expect(view.getUint16(eocd + 8, true)).toBe(entries.size);
  expect(view.getUint16(eocd + 10, true)).toBe(entries.size);
  return entries;
}

describe("agentPackage", () => {
  it("builds a runnable package with task file, config, env and README", () => {
    const files = buildAgentPackageFiles({
      workerId: "0001",
      tokenEnv: "FORGEAGENT_WORKER_TOKEN_0001",
      controlUrl: "http://127.0.0.1:18788",
      token: "secret-agent-token",
    });
    const byName = new Map(files.map((f) => [f.name, f.content]));
    expect([...byName.keys()].sort()).toEqual(
      [".env", ".gitignore", "README.md", "Taskfile.yml", "worker.0001.json"].sort(),
    );
    expect(byName.get(".env")).toContain("FORGEAGENT_WORKER_TOKEN_0001=secret-agent-token\nFORGEAGENT_NATS_PASSWORD=\n");
    expect(byName.get(".env")).toContain("WORKER_GO_VERSION=latest");
    expect(byName.get(".gitignore")).toContain(".env");

    const config = JSON.parse(byName.get("worker.0001.json") ?? "{}") as Record<string, unknown>;
    expect(config.control_url).toBe("http://127.0.0.1:18788");
    expect(config.worker_token_env).toBe("FORGEAGENT_WORKER_TOKEN_0001");
    expect(config).not.toHaveProperty("worker_token");

    const taskfile = byName.get("Taskfile.yml") ?? "";
    expect(taskfile).toContain("dotenv: ['.env']");
    expect(taskfile).toContain("CFG: 'worker.0001.json'");
    expect(taskfile).toContain("forgeagent-worker -config {{.CFG}}");
    expect(taskfile).toContain("STATUS_URL: 'http://127.0.0.1:18787/api/workers'");
    expect(taskfile).toContain("install-worker:");
    expect(taskfile).not.toContain("install-worker-go:");
    expect(taskfile).toContain("go install");
    expect(taskfile).toContain("WORKER_GO_VERSION");
    expect(taskfile).toContain("WORKER_INSTALL_PATH");
    expect(taskfile).not.toContain("/assets/forgeagent-worker");
    expect(taskfile).not.toContain("WORKER_DOWNLOAD_URL");
    expect(taskfile).toContain('{{if eq .OS "Windows_NT"}}');
    expect(taskfile).toContain("nohup forgeagent-worker");
    expect(taskfile).toContain("kill \"$(cat {{.PID}})\"");
    expect(taskfile).toContain("tail -n 50 -f {{.LOG}}");
    expect(taskfile).not.toContain("C:\\");
    expect(taskfile).not.toContain("secret-agent-token");
    expect(byName.get("README.md")).toContain("请妥善保管");
    expect(byName.get("README.md")).toContain("Windows、Linux 与 macOS");
    expect(byName.get("README.md")).toContain("虚拟员工");
  });

  it("falls back to .env.example when no one-time token is available", () => {
    const files = buildAgentPackageFiles({
      workerId: "worker-2",
      tokenEnv: "TOKEN_ENV",
      controlUrl: "https://control.example",
    });
    const names = files.map((f) => f.name);
    expect(names).toContain(".env.example");
    expect(names).not.toContain(".env");
    expect(files.find((f) => f.name === ".env.example")?.content).toContain("TOKEN_ENV=\nFORGEAGENT_NATS_PASSWORD=\n");
    expect(files.find((f) => f.name === ".env.example")?.content).toContain("WORKER_GO_VERSION=latest");
    expect(files.find((f) => f.name === "README.md")?.content).toContain("运行前请把 token 写入");
  });

  it("writes a valid ZIP containing all package files", () => {
    const zip = buildAgentPackageZip({
      workerId: "0001",
      tokenEnv: "FORGEAGENT_WORKER_TOKEN_0001",
      controlUrl: "http://127.0.0.1:18788",
      token: "secret-agent-token",
    });
    const entries = readStoredZip(zip);
    expect(entries.size).toBe(5);
    expect(entries.get("worker.0001.json")).toContain('"worker_id": "0001"');
    expect(entries.get(".env")).toContain("FORGEAGENT_WORKER_TOKEN_0001=secret-agent-token\nFORGEAGENT_NATS_PASSWORD=\n");
    expect(entries.get(".env")).toContain("WORKER_GO_VERSION=latest");
    expect(entries.get("Taskfile.yml")).toContain("forgeagent-worker -config {{.CFG}}");
  });

  it("sanitizes package file names", () => {
    expect(agentPackageFileName("0001")).toBe("forgeagent-worker-0001.zip");
    expect(agentPackageFileName("team/worker:1")).toBe("forgeagent-worker-team_worker_1.zip");
    expect(agentPackageFileName("///")).toBe("forgeagent-worker-worker.zip");
  });
});
