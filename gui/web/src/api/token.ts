/**
 * The web session token of this browser, when it has one. No imports, so it
 * runs under `node --test` as it is.
 *
 * A device that joined through the link on the computer gets a token. It is
 * kept in localStorage, so the device stays connected across tabs and
 * restarts until it is removed on the computer or disconnects itself.
 *
 * The desktop UI on loopback has no token and is recognised by its client
 * header alone.
 */

/** The part of Web Storage this module needs. */
export interface TokenStore {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export const TOKEN_KEY = 'opendeezer.remote.session';

function browserStore(): TokenStore | null {
  try {
    return typeof window === 'undefined' ? null : window.localStorage;
  } catch {
    // Storage is blocked (private mode, a strict policy): the token lives in memory only.
    return null;
  }
}

let store: TokenStore | null = browserStore();
let token = '';

/** Tests only: swap the store. */
export function useTokenStore(next: TokenStore | null): void {
  store = next;
  token = '';
}

/** Read the token from its store. */
export function loadToken(): string {
  token = '';
  try {
    token = store?.getItem(TOKEN_KEY) ?? '';
  } catch {
    // Unreadable storage is the same as no token.
  }
  return token;
}

/** Keep the token the engine just handed out (`/api/sync/join`). */
export function saveToken(value: string): void {
  token = value;
  try {
    store?.setItem(TOKEN_KEY, value);
  } catch {
    // Kept in memory for this page.
  }
}

/** Forget the token, in memory and in its store. */
export function clearToken(): void {
  token = '';
  try {
    store?.removeItem(TOKEN_KEY);
  } catch {
    // Nothing to remove.
  }
}

/** "" when this browser has no session. */
export function getToken(): string {
  return token;
}
