/**
 * Reading the link a device was opened with. Pure, no imports, so it runs
 * under `node --test` as it is; entry.ts applies it to the real address.
 *
 * The computer shows one link (also as a QR code):
 *
 *   http://<lan-ip>:<port>/join#k=<secret>
 *
 * The secret travels in the fragment, so it never reaches a server log.
 * Links of earlier builds (`/remote#code=123456`, `/join#code=ABCDEF`) no
 * longer open anything: they are recognised only to say so, and their code is
 * never read.
 */

export interface OpenedLink {
  /** The secret to join with; "" when the address carries none. */
  key: string;
  /** True for a join address without a usable secret: an old link, a cut-off one, or `/join` typed by hand. */
  stale: boolean;
  /**
   * The address to put in place of the opened one (path and query, no
   * fragment), or null when the address is left alone. Set whenever the
   * fragment could hold a secret or a code.
   */
  replaceWith: string | null;
}

/** The secret is base64url; the engine sends 43 characters. Anything else is not one. */
const KEY = /^[A-Za-z0-9_-]{32,128}$/;

/** `/join` and `/remote` are served the same bundle as `/`; they are not places to stay at. */
function entryPath(pathname: string): { base: string; joinPage: boolean } {
  const parts = pathname.split('/');
  while (parts.length > 1 && parts[parts.length - 1] === '') parts.pop();
  const last = parts[parts.length - 1] ?? '';
  if (last !== 'join' && last !== 'remote') return { base: pathname || '/', joinPage: false };
  parts.pop();
  return { base: `${parts.join('/')}/`, joinPage: true };
}

/**
 * @param pathname `location.pathname`
 * @param search   `location.search`, kept as it is (it never holds a secret)
 * @param hash     `location.hash`, with or without the leading "#"
 */
export function readLink(pathname: string, search: string, hash: string): OpenedLink {
  const { base, joinPage } = entryPath(pathname);
  const fragment = hash.replace(/^#/, '');
  // A fragment that starts with "/" is a route of the app (see router.tsx), never a link's payload.
  const payload = fragment.startsWith('/') ? '' : fragment;
  const params = new URLSearchParams(payload);
  const given = params.get('k') ?? '';
  const key = KEY.test(given) ? given : '';
  const stale = key === '' && (joinPage || params.has('k') || params.has('code'));
  const replaceWith = payload !== '' || joinPage ? `${base}${search}` : null;
  return { key, stale, replaceWith };
}
