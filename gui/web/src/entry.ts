/**
 * How this page was opened. The engine serves the same bundle for `/` and for
 * `/join`, the address behind the QR code on the computer:
 *
 *   <lan url>/join#k=<secret>
 *
 * This module runs once, before anything is drawn or sent. It reads the
 * secret, takes it out of the address bar and the history at once, and keeps
 * it in memory until the session has used it (state/session.ts). The secret
 * is never logged, never stored and never put on screen.
 */
import { loadToken } from './api/token';
import { readLink } from './link';

const opened = readLink(window.location.pathname, window.location.search, window.location.hash);

// Before anything else can look at the address: no fragment, no `/join`.
if (opened.replaceWith !== null) window.history.replaceState(null, '', opened.replaceWith);

let key: string = opened.key;
let stale: boolean = opened.stale;

/** The secret from the link that was opened; "" when there was none or it has been spent. */
export const linkKey = (): string => key;

/** True when the page was opened with a link that no longer opens anything (an old one, or one cut short). */
export const linkWasStale = (): boolean => stale;

/** The link has served its purpose, or was refused for good: never offer it again. */
export function spendLink(): void {
  key = '';
  stale = false;
}

loadToken();
