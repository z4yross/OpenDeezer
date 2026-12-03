/**
 * The web session token of this browser, when it has one. No imports, so it
 * runs under `node --test` as it is.
 *
 * - host:  a paired phone. Kept in localStorage, so the phone stays paired
 *          across tabs and restarts until it is revoked or disconnects.
 * - guest: a party guest. Kept in sessionStorage: it survives a reload, and
 *          is gone when the tab is closed, like the guest's place at the party.
 *
 * The desktop UI on loopback has no token and is recognised by its client
 * header alone. Only one kind is active per page: the guest page loads the
 * guest token, every other page the host token.
 */

export type TokenKind = 'host' | 'guest';

/** The part of Web Storage this module needs. */
export interface TokenStore {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export const TOKEN_KEYS: Record<TokenKind, string> = {
  host: 'opendeezer.remote.session',
  guest: 'opendeezer.party.session',
};

type Stores = Record<TokenKind, TokenStore | null>;

function browserStores(): Stores {
  const pick = (name: 'localStorage' | 'sessionStorage'): TokenStore | null => {
    try {
      return typeof window === 'undefined' ? null : window[name];
    } catch {
      // Storage is blocked (private mode, a strict policy): the token lives in memory only.
      return null;
    }
  };
  return { host: pick('localStorage'), guest: pick('sessionStorage') };
}

let stores: Stores = browserStores();
let active: TokenKind = 'host';
let token = '';

/** Tests only: swap the two stores. */
export function useTokenStores(next: Stores): void {
  stores = next;
  token = '';
  active = 'host';
}

/** Choose which token this page works with and read it from its store. */
export function loadToken(kind: TokenKind): string {
  active = kind;
  token = '';
  try {
    token = stores[kind]?.getItem(TOKEN_KEYS[kind]) ?? '';
  } catch {
    // Unreadable storage is the same as no token.
  }
  return token;
}

/** Keep a token the engine just handed out (`/api/pair`, `/api/party/join`). */
export function saveToken(kind: TokenKind, value: string): void {
  active = kind;
  token = value;
  try {
    stores[kind]?.setItem(TOKEN_KEYS[kind], value);
  } catch {
    // Kept in memory for this page.
  }
}

/** Forget the active token, in memory and in its store. */
export function clearToken(): void {
  token = '';
  try {
    stores[active]?.removeItem(TOKEN_KEYS[active]);
  } catch {
    // Nothing to remove.
  }
}

/** "" when this browser has no session. */
export function getToken(): string {
  return token;
}
