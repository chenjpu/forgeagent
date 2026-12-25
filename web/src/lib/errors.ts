import { Code, ConnectError } from "@connectrpc/connect";

export type ErrorMessageContext = "default" | "login";

// Centralized mapping from Connect error codes to zh-CN i18n keys so pages do
// not echo raw server/driver messages.
export const errorMessageKeys: Record<Code, string> = {
  [Code.Canceled]: "errors.canceled",
  [Code.Unknown]: "errors.unknown",
  [Code.InvalidArgument]: "errors.invalidArgument",
  [Code.DeadlineExceeded]: "errors.deadlineExceeded",
  [Code.NotFound]: "errors.notFound",
  [Code.AlreadyExists]: "errors.alreadyExists",
  [Code.PermissionDenied]: "errors.permissionDenied",
  [Code.ResourceExhausted]: "errors.resourceExhausted",
  [Code.FailedPrecondition]: "errors.failedPrecondition",
  [Code.Aborted]: "errors.aborted",
  [Code.OutOfRange]: "errors.outOfRange",
  [Code.Unimplemented]: "errors.unimplemented",
  [Code.Internal]: "errors.internal",
  [Code.Unavailable]: "errors.unavailable",
  [Code.DataLoss]: "errors.dataLoss",
  [Code.Unauthenticated]: "errors.unauthenticated",
};

const retryableCodes = new Set<Code>([
  Code.DeadlineExceeded,
  Code.ResourceExhausted,
  Code.Aborted,
  Code.Unavailable,
]);

/** Returns the i18n key describing error, hiding raw backend text. */
export function errorMessageKey(
  error: unknown,
  context: ErrorMessageContext = "default",
): string {
  if (error instanceof ConnectError) {
    if (context === "login" && error.code === Code.Unauthenticated) {
      return "errors.invalidCredentials";
    }
    return errorMessageKeys[error.code] ?? "errors.unknown";
  }
  return "errors.unknown";
}

/** Reports whether error is a Connect error with the given code. */
export function isConnectCode(error: unknown, code: Code): boolean {
  return error instanceof ConnectError && error.code === code;
}

/** Reports whether error is a Connect unauthenticated failure. */
export function isUnauthenticated(error: unknown): boolean {
  return isConnectCode(error, Code.Unauthenticated);
}

/** Reports whether retrying the operation may succeed without user changes. */
export function isRetryable(error: unknown): boolean {
  return error instanceof ConnectError && retryableCodes.has(error.code);
}
