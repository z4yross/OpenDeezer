/**
 * Which page was opened. The engine serves the same bundle for `/`, `/remote`
 * and `/join`; the last two are the links behind the QR codes:
 *
 *   <lan url>/remote#code=123456   pair this phone as a remote control
 *   <lan url>/join#code=ABCDEF     join the party as a guest
 *
 * The code travels in the fragment, so it never reaches a server log. It is
 * read once here and taken out of the address, so it does not stay in the
 * history or get mistaken for a route by the hash router.
 */
import { loadToken } from './api/token';

export type EntryPage = 'app' | 'remote' | 'join';

function readPage(): EntryPage {
  const last = window.location.pathname.replace(/\/+$/, '').split('/').pop() ?? '';
  return last === 'join' ? 'join' : last === 'remote' ? 'remote' : 'app';
}

function takeCode(): string {
  const hash = window.location.hash.replace(/^#/, '');
  if (hash.startsWith('/')) return '';
  const code = new URLSearchParams(hash).get('code') ?? '';
  if (hash) window.history.replaceState(null, '', window.location.pathname + window.location.search);
  // Codes are short and alphanumeric; anything else is not one.
  return /^[A-Za-z0-9-]{1,32}$/.test(code) ? code : '';
}

export const entryPage: EntryPage = readPage();

let code: string = entryPage === 'app' ? '' : takeCode();

/** The code from the link that was opened; "" when there was none or it has been used. */
export const linkCode = (): string => code;

/** The link's code has been used, or is no longer wanted: never offer it again. */
export function spendLinkCode(): void {
  code = '';
}

// The guest page works with the guest token; everything else with the paired-device token.
loadToken(entryPage === 'join' ? 'guest' : 'host');
