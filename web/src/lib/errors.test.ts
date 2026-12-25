import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";

import { errorMessageKey, isRetryable, isUnauthenticated } from "./errors";

describe("errors", () => {
  it("maps Connect codes to i18n keys without echoing raw messages", () => {
    expect(errorMessageKey(new ConnectError("secret db detail", Code.NotFound))).toBe("errors.notFound");
    expect(errorMessageKey(new ConnectError("bad password", Code.Unauthenticated), "login")).toBe(
      "errors.invalidCredentials",
    );
    expect(errorMessageKey(new ConnectError("expired", Code.Unauthenticated))).toBe(
      "errors.unauthenticated",
    );
    expect(errorMessageKey(new Error("raw"))).toBe("errors.unknown");
  });

  it("marks retryable and unauthenticated codes", () => {
    expect(isRetryable(new ConnectError("timeout", Code.DeadlineExceeded))).toBe(true);
    expect(isRetryable(new ConnectError("bad", Code.InvalidArgument))).toBe(false);
    expect(isUnauthenticated(new ConnectError("auth", Code.Unauthenticated))).toBe(true);
  });
});
