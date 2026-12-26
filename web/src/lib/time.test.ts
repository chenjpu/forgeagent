import { describe, expect, it } from "vitest";

import { formatDateTime, formatDuration } from "./time";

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

describe("formatDuration", () => {
  it("formats milliseconds and seconds", () => {
    expect(formatDuration(0)).toBe("0 ms");
    expect(formatDuration(850)).toBe("850 ms");
    expect(formatDuration(1500)).toBe("1.5 s");
    expect(formatDuration(60000n)).toBe("1m 0s");
  });

  it("formats minutes and hours", () => {
    expect(formatDuration(172937)).toBe("2m 53s");
    expect(formatDuration(3661000)).toBe("1h 1m 1s");
  });

  it("handles missing or invalid values", () => {
    expect(formatDuration(undefined)).toBe("-");
    expect(formatDuration(-1)).toBe("-");
    expect(formatDuration(Number.NaN)).toBe("-");
  });
});
