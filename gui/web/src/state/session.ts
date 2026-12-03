/**
 * Connection and sign-in. Decides what the app shows before any screen:
 * connecting, engine not reachable, the login screen, or the app itself.
 */
import { useSyncExternalStore } from 'react';
import { ApiError, api, setErrorListener } from '../api/client';
import { isMock } from '../api/config';
import { followEngine } from '../api/events';
import { clearToken, getToken, saveToken } from '../api/token';
import { spendLinkCode } from '../entry';
import type { Link } from '../api/events';
import type { AuthStatus, LoginErrorKind } from '../api/types';
import { restoreOutput } from './player';
import { applyQueue, applyState, clearAccountData, loadAccountData } from './playerLive';

/**
 * - mock:        demo data, no engine involved
 * - connecting:  first contact, nothing known yet
 * - unreachable: the engine does not answer
 * - unpaired:    the engine answers, but this browser is not the desktop UI
 *                and has no session with it (a phone that is not paired yet,
 *                or whose pairing was revoked)
 * - ready:       connected; `auth` says whether there is a session
 */
export type Phase = 'mock' | 'connecting' | 'unreachable' | 'unpaired' | 'ready';

export interface Session {
  phase: Phase;
  auth: AuthStatus | null;
  /** How live state arrives once connected. */
  link: Link | null;
  /** True when this browser is a paired device (it holds a session token), false for the desktop UI. */
  paired: boolean;
}

/** While unreachable, try again this often without being asked. */
const RETRY_MS = 5000;

let state: Session = { phase: isMock ? 'mock' : 'connecting', auth: null, link: null, paired: false };
const listeners = new Set<() => void>();
let stopEvents: (() => void) | null = null;
let retryTimer = 0;
let attempt = 0;

function set(patch: Partial<Session>): void {
  state = { ...state, ...patch };
  listeners.forEach((listener) => listener());
}

function applyAuth(auth: AuthStatus): void {
  const was = state.auth?.loggedIn ? (state.auth.account?.userId ?? '') : null;
  const is = auth.loggedIn ? (auth.account?.userId ?? '') : null;
  set({ auth });
  if (is !== null && is !== was) void loadAccountData(auth.account);
  if (is === null && was !== null) clearAccountData();
}

/** No session with the engine (any more): forget the token and show the pairing screen. */
function unpaired(): void {
  attempt += 1;
  window.clearTimeout(retryTimer);
  stopEvents?.();
  stopEvents = null;
  clearToken();
  clearAccountData();
  set({ phase: 'unpaired', link: null, auth: null, paired: false });
}

function lost(): void {
  stopEvents?.();
  stopEvents = null;
  set({ phase: 'unreachable', link: null });
  window.clearTimeout(retryTimer);
  retryTimer = window.setTimeout(() => void connect(true), RETRY_MS);
}

/**
 * Reach the engine. A quiet attempt (the automatic retry) keeps the
 * "not reachable" screen up instead of flashing "connecting".
 */
async function connect(quiet = false): Promise<void> {
  if (isMock) return;
  const mine = ++attempt;
  window.clearTimeout(retryTimer);
  stopEvents?.();
  stopEvents = null;
  if (!quiet) set({ phase: 'connecting' });
  try {
    const snapshot = await api.snapshot();
    if (mine !== attempt) return;
    applyQueue(snapshot.queue, true);
    applyState(snapshot.state);
    applyAuth(snapshot.auth);
    set({ phase: 'ready', paired: getToken() !== '' });
    // A browser left on "play here" goes back to it (paused: sound needs a tap).
    restoreOutput();
    // A code from the link that was opened has served its purpose (or was never needed).
    spendLinkCode();
    stopEvents = followEngine({
      onAuth: applyAuth,
      onQueue: applyQueue,
      onState: applyState,
      onLink: (link) => (link === 'down' ? lost() : set({ link })),
    });
  } catch (error) {
    if (mine !== attempt) return;
    if (error instanceof ApiError && error.sessionLost) unpaired();
    else lost();
  }
}

setErrorListener((error: ApiError) => {
  // The pairing was revoked, expired, or LAN access was switched off and on again.
  if (error.sessionLost) {
    if (state.phase === 'ready') unpaired();
    return;
  }
  // The engine says there is no session while the app believes there is one: ask it again.
  if (error.unauthorized && state.phase === 'ready' && state.auth?.loggedIn) {
    api.snapshot().then((snapshot) => applyAuth(snapshot.auth), () => {});
  }
});

export const session = {
  getState: (): Session => state,

  start(): void {
    void connect();
  },

  retry(): void {
    void connect();
  },

  /**
   * Pair this browser with the engine using the code shown on the computer.
   * The token is kept in localStorage (see api/token.ts) and sent with every call.
   * Rejects with the ApiError of a refused code.
   */
  async pair(code: string, name = ''): Promise<void> {
    const answer = await api.pair(code, name.trim() || undefined);
    saveToken('host', answer.token);
    await connect();
  },

  /** End this device's own session and forget its token. */
  async unpair(): Promise<void> {
    try {
      await api.endSession();
    } catch {
      // Already gone on the engine's side, or unreachable: the token is dropped either way.
    }
    unpaired();
  },

  /**
   * Sign in with an ARL cookie. The value is passed straight to the request
   * body: it is not kept, logged or put on screen by this app.
   * @returns "" on success, else what went wrong.
   */
  async login(arl: string): Promise<LoginErrorKind | 'unreachable' | ''> {
    try {
      applyAuth(await api.login(arl));
      return '';
    } catch (error) {
      if (error instanceof ApiError && error.unreachable) return 'unreachable';
      return error instanceof ApiError && error.kind ? error.kind : 'other';
    }
  },

  async logout(): Promise<void> {
    try {
      applyAuth(await api.logout());
    } catch {
      // The event stream reports the real status either way.
    }
  },
};

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useSession<T>(selector: (s: Session) => T): T {
  return useSyncExternalStore(subscribe, () => selector(state));
}
