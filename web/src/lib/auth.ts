const storageKey = "forgeagent.sessionToken";

/** Returns the current bearer session token, if the operator is logged in. */
export function getToken(): string | null {
  return sessionStorage.getItem(storageKey);
}

/** Stores the bearer session token for the current browser tab session. */
export function setToken(token: string): void {
  sessionStorage.setItem(storageKey, token);
}

/** Clears the stored session token. */
export function clearToken(): void {
  sessionStorage.removeItem(storageKey);
}

/** Reports whether a session token is present in this tab. */
export function hasToken(): boolean {
  return getToken() !== null;
}
