/**
 * Connection and sign-in. Decides what the app shows before any screen:
 * connecting, joining, engine not reachable, "scan the code", the login
 * screen, or the app itself.
 */
import { useSyncExternalStore } from 'react';
import { ApiError, api, setErrorListener } from '../api/client';
import { isMock } from '../api/config';
import { followEngine } from '../api/events';
import { DEVICE_DOWN_AFTER_MS, backoffDelay } from '../api/sse';
import { clearToken, getToken, saveToken } from '../api/token';
import { linkKey, linkWasStale, spendLink } from '../entry';
import type { Link } from '../api/events';
import type { AuthStatus, LoginErrorKind, SessionInfo } from '../api/types';
import { applyAmbientStatus } from './ambient';
import { restoreOutput } from './player';
import { applyConnectStatus } from './connect';
import { applyQueue, applyState, clearAccountData, loadAccountData } from './playerLive';
import { setDevice } from './role';
import { createSingleFlight } from './singleFlight';
import type { SingleFlight } from './singleFlight';

/**
 * - mock:        demo data, no engine involved
 * - connecting:  first contact, nothing known yet
 * - joining:     the link from the computer was opened; its key is being exchanged for a session
 * - unreachable: the engine does not answer
 * - outside:     the engine answers, but this browser is not the desktop UI
 *                and has no session with it; `outside` says why
 * - ready:       connected; `auth` says whether there is a Deezer session
 */
export type Phase = 'mock' | 'connecting' | 'joining' | 'unreachable' | 'outside' | 'ready';

/**
 * Why a browser is outside:
 * - none:  it never joined (the address was opened without the link)
 * - link:  the link no longer works (regenerated, switched off, an old or cut-off one)
 * - wait:  too many attempts from this address; `retryAt` says when to try again
 * - full:  as many devices as the computer takes are connected
 * - ended: it was connected, and the computer ended that
 * - left:  it disconnected itself
 */
export type Outside = 'none' | 'link' | 'wait' | 'full' | 'ended' | 'left';

export interface Session {
  phase: Phase;
  auth: AuthStatus | null;
  /** How live state arrives once connected. */
  link: Link | null;
  /** True when this browser joined through the link, false for the computer's own window. */
  device: boolean;
  /** Devices only: the name the computer lists this one under. */
  label: string;
  outside: Outside;
  /** `outside === 'wait'`: the time (ms) from which another try makes sense; 0 when the engine named none. */
  retryAt: number;
}

/** While unreachable, try again this often without being asked; the first tries come sooner (1 s, 2 s, 4 s). */
const RETRY_MS = 5000;
/** Tries made since the engine stopped answering. */
let retries = 0;

/** `?mock=1&as=device`: the demo as a joined device sees it. */
const mockDevice = isMock && new URLSearchParams(window.location.search).get('as') === 'device';
setDevice(mockDevice);

let state: Session = {
  phase: isMock ? 'mock' : 'connecting',
  auth: null,
  link: null,
  device: mockDevice,
  label: mockDevice ? 'Chrome on Android' : '',
  outside: 'none',
  retryAt: 0,
};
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
  if (was && is && was !== is) {
    // Another account or Family profile took over under a running app: start over, so that
    // nothing loaded for the previous one (library, Flow, kept tracks) stays on screen.
    window.location.reload();
    return;
  }
  set({ auth });
  if (is !== null && is !== was) void loadAccountData(auth.account);
  if (is === null && was !== null) clearAccountData();
}

/** No session with the engine (any more): forget the token and say what to do. */
function outside(why: Outside, retryAfter = 0): void {
  attempt += 1;
  disarmRetry();
  stopEvents?.();
  stopEvents = null;
  clearToken();
  clearAccountData();
  setDevice(false);
  set({ phase: 'outside', outside: why, retryAt: retryAfter > 0 ? Date.now() + retryAfter * 1000 : 0, link: null, auth: null, device: false, label: '' });
}

function lost(): void {
  stopEvents?.();
  stopEvents = null;
  set({ phase: 'unreachable', link: null });
  disarmRetry();
  retries += 1;
  armRetry();
}

/** Arm the automatic retry; `retryTimer` is 0 whenever none is armed. */
function armRetry(): void {
  window.clearTimeout(retryTimer);
  retryTimer = window.setTimeout(() => {
    retryTimer = 0;
    autoRetry.start();
  }, backoffDelay(Math.max(1, retries), 1000, RETRY_MS));
}

function disarmRetry(): void {
  window.clearTimeout(retryTimer);
  retryTimer = 0;
}

/**
 * The automatic retry, one try at a time. The timer, the page coming back on screen and the network coming back
 * often arrive together; two tries at once would each exchange the link's key for a session, and the one that
 * lost the race would leave a session nobody uses, counting towards the limit of devices.
 *
 * A try by hand supersedes the one under way (see `connect`), so a request that hangs cannot hold later tries
 * back. And after every try, whoever won: still unreachable with no retry armed means nothing would try again,
 * so one is armed.
 */
const autoRetry: SingleFlight = createSingleFlight(
  () => connect(true, true),
  () => {
    if (state.phase === 'unreachable' && retryTimer === 0 && !autoRetry.busy) armRetry();
  },
);

/**
 * The page is on screen again, or the browser has its network back: the moment a retry is most likely to work
 * (a phone that was locked, a Wi-Fi that dropped). Not waiting for the timer keeps the "not reachable" screen
 * as short as the outage.
 */
function backOnScreen(): void {
  if (state.phase === 'unreachable' && document.visibilityState !== 'hidden') autoRetry.start();
}
if (!isMock && typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', backOnScreen);
  window.addEventListener('online', backOnScreen);
}

/**
 * Exchange the key of the opened link for a session. Resolves true when this
 * browser now holds a token; false when the answer settled what to show.
 * An engine that does not answer rejects, like any other call.
 */
async function join(mine: number): Promise<boolean> {
  try {
    const answer = await api.join(linkKey());
    if (mine !== attempt) return false;
    saveToken(answer.token);
    spendLink();
    return true;
  } catch (error) {
    if (mine !== attempt) return false;
    if (!(error instanceof ApiError) || error.unreachable) throw error;
    // Worth another try with the same link: it stays in memory (and nowhere else) for the button.
    if (error.status === 429) outside('wait', error.retryAfter);
    else if (error.message === 'too_many_sessions') outside('full');
    else {
      // Wrong key, a link that was replaced, or joining is switched off: the engine does not say which.
      spendLink();
      outside('link');
    }
    return false;
  }
}

/** Who the engine says this browser is. Null when it cannot be asked; the token then decides. */
async function whoAmI(): Promise<SessionInfo | null> {
  try {
    return await api.session();
  } catch (error) {
    if (error instanceof ApiError && (error.sessionLost || error.unreachable)) throw error;
    return null;
  }
}

/**
 * Reach the engine. A quiet attempt (the automatic retry) keeps the
 * "not reachable" screen up instead of flashing "connecting".
 */
async function connect(quiet = false, auto = false): Promise<void> {
  if (isMock) return;
  // Asked for by hand (or the first contact): this is the try that counts now.
  if (!auto) autoRetry.supersede();
  const mine = ++attempt;
  disarmRetry();
  stopEvents?.();
  stopEvents = null;
  // A browser that already holds a token uses it; the key of a link is only for one that does not.
  const joining = getToken() === '' && linkKey() !== '';
  if (!quiet) set({ phase: joining ? 'joining' : 'connecting' });
  try {
    if (joining && !(await join(mine))) return;
    const [snapshot, who] = await Promise.all([api.snapshot(), whoAmI()]);
    if (mine !== attempt) return;
    const device = who ? who.role === 'device' : getToken() !== '';
    // Before the account data is asked for: a device does not ask for what it may not have.
    setDevice(device);
    set({ device, label: who?.label ?? '' });
    applyQueue(snapshot.queue, true);
    applyState(snapshot.state);
    applyAuth(snapshot.auth);
    if (snapshot.ambient) applyAmbientStatus(snapshot.ambient);
    set({ phase: 'ready', outside: 'none', retryAt: 0 });
    retries = 0;
    // A browser left on "play here" goes back to it (paused: sound needs a tap).
    restoreOutput();
    // The link that was opened has served its purpose (or was never needed).
    spendLink();
    stopEvents = followEngine(
      {
        onAuth: applyAuth,
        onQueue: applyQueue,
        onState: applyState,
        onConnect: applyConnectStatus,
        onAmbient: applyAmbientStatus,
        onLink: (link) => (link === 'down' ? lost() : set({ link })),
      },
      // A phone on Wi-Fi loses the computer for a few seconds all the time (locked, in a pocket, between access
      // points): it keeps the app on screen through that. The computer's own window reports a lost engine at once.
      device ? DEVICE_DOWN_AFTER_MS : 0,
    );
  } catch (error) {
    if (mine !== attempt) return;
    if (!(error instanceof ApiError && error.sessionLost)) return lost();
    if (getToken() !== '' && linkKey() !== '') {
      // The token this browser held is over, and a fresh link was opened: join with that.
      clearToken();
      return connect(quiet, auto);
    }
    const hadToken = getToken() !== '';
    const stale = linkWasStale();
    spendLink();
    outside(stale ? 'link' : hadToken ? 'ended' : 'none');
  }
}

setErrorListener((error: ApiError) => {
  // This device was removed on the computer, its session ran out, or joining was switched off.
  if (error.sessionLost) {
    if (state.phase === 'ready') outside('ended');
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

  /** End this device's own session and forget its token. */
  async leave(): Promise<void> {
    if (isMock) return set({ phase: 'outside', outside: 'left' });
    try {
      await api.endSession();
    } catch {
      // Already gone on the engine's side, or unreachable: the token is dropped either way.
    }
    outside('left');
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

/** True on a device that joined through the link: the app without the computer's own matters. */
export const useIsDevice = (): boolean => useSession((s) => s.device);
