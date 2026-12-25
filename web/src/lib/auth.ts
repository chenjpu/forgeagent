const storageKey = "forgeagent.basicAuth";

function encodeBasic(username: string, password: string): string {
  const bytes = new TextEncoder().encode(`${username}:${password}`);
  let binary = "";
  for (const b of bytes) {
    binary += String.fromCharCode(b);
  }
  return `Basic ${btoa(binary)}`;
}

/** Returns the current Basic Auth header value, if the operator is logged in. */
export function getBasicAuth(): string | null {
  return sessionStorage.getItem(storageKey);
}

/** Stores HTTP Basic credentials for the current browser tab session. */
export function setBasicAuth(username: string, password: string): void {
  sessionStorage.setItem(storageKey, encodeBasic(username, password));
}

/** Clears stored credentials. */
export function clearBasicAuth(): void {
  sessionStorage.removeItem(storageKey);
}

/** Reports whether credentials have been configured in this tab. */
export function hasBasicAuth(): boolean {
  return getBasicAuth() !== null;
}
