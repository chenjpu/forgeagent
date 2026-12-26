import { describe, expect, it } from "vitest";

import { formatDateTime } from "./time";

describe("formatDateTime", () => {
  it("returns a placeholder for empty values", () => {
    expect(formatDateTime()).toBe("-");
    expect(formatDateTime("")).toBe("-");
    expect(formatDateTime("   ")).toBe("-");
  });

  it("keeps unparseable values unchanged", () => {
    expect(formatDateTime("not-a-date")).toBe("not-a-date");
  });

  it("formats UTC timestamps in local time", () => {
    const iso = "2026-12-26T11:25:34Z";
    const d = new Date(iso);
    const pad = (n: number) => String(n).padStart(2, "0");
    const expected = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
    expect(formatDateTime(iso)).toBe(expected);
  });
});
