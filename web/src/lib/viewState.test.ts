import { describe, expect, it } from "vitest";

import { resolveQueryViewState } from "./viewState";

describe("resolveQueryViewState", () => {
  it("resolves loading/error/empty/ready", () => {
    expect(resolveQueryViewState({ isPending: true, isError: false, data: undefined })).toBe("loading");
    expect(
      resolveQueryViewState({ isPending: false, isError: true, error: new Error("x"), data: undefined }),
    ).toBe("error");
    expect(resolveQueryViewState({ isPending: false, isError: false, data: [] })).toBe("empty");
    expect(resolveQueryViewState({ isPending: false, isError: false, data: [1] })).toBe("ready");
    expect(resolveQueryViewState({ isPending: false, isError: false, data: null })).toBe("empty");
  });
});
