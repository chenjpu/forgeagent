import { Code } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";

import { errorMessageKeys } from "./errors";
import i18n from "./i18n";

describe("i18n", () => {
  it("has translations for every Connect error code", () => {
    for (const key of Object.values(errorMessageKeys)) {
      expect(i18n.exists(key)).toBe(true);
    }
    expect(i18n.exists("errors.invalidCredentials")).toBe(true);
    expect(Code.Unauthenticated).toBeTruthy();
  });
});
