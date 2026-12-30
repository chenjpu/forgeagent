import { describe, expect, it } from "vitest";

import { isSkippedHistoryHidden, matchesQuery, uniqueSorted } from "./filter";

describe("filter helpers", () => {
  it("matches case-insensitive text across fields", () => {
    expect(matchesQuery("  LGTM ", "comment", "LGTM")).toBe(true);
    expect(matchesQuery("", "anything")).toBe(true);
    expect(matchesQuery("missing", "comment", undefined)).toBe(false);
  });

  it("returns sorted unique non-empty values", () => {
    expect(uniqueSorted(["b", "a", "b", "", undefined, null, " c "])).toEqual(["a", "b", "c"]);
  });

  it("hides skipped history rows unless toggled or explicitly filtered", () => {
    expect(isSkippedHistoryHidden("skipped", false)).toBe(true);
    expect(isSkippedHistoryHidden("skipped", true)).toBe(false);
    expect(isSkippedHistoryHidden("skipped", false, "skipped")).toBe(false);
    expect(isSkippedHistoryHidden("success", false)).toBe(false);
  });
});
