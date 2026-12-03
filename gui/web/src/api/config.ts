/**
 * Where the data comes from.
 *
 * - Engine (default): the local API under `${VITE_API_BASE}/api`. An empty
 *   base means same origin; the Vite dev server proxies `/api` to the engine.
 * - Demo data: when asked for, with `?mock=1` in the address or `VITE_MOCK=1`
 *   at build time.
 *
 * A build never falls back to the demo data on its own: an unreachable engine
 * gets the "engine not reachable" screen. The dev server is the one exception
 * (see main.tsx): there the demo data stands in when no engine answers at
 * start-up, so a design session always has something to look at. `?mock=0`
 * switches that off.
 */

import { mockDelayFrom } from '../data/mockDelay';

const search = typeof window === 'undefined' ? '' : window.location.search;
const param = new URLSearchParams(search).get('mock');

/** `?mock=0`: the engine and nothing else, also on the dev server. */
export const engineOnly: boolean = param === '0';

/**
 * True when the app runs on the demo data. Settled before the app module is
 * loaded and never changed after that.
 */
export let isMock: boolean = !engineOnly && (param === '1' || import.meta.env.VITE_MOCK === '1');

/**
 * `?mock=1&mockDelay=MS`: how long the demo data takes to answer (see data/mockDelay.ts). 0 for at once,
 * and always 0 without an explicit `mock=1`, so the dev server's stand-in demo data is never slowed down.
 */
export const mockDelay: number = mockDelayFrom(search);

/** True when the demo data was not asked for but stands in for an engine that did not answer (dev server only). */
export let isFallback = false;

export function fallBackToMock(): void {
  isMock = true;
  isFallback = true;
}

/** Base URL without a trailing slash; "" for same origin. */
export const apiBase: string = String(import.meta.env.VITE_API_BASE ?? '').replace(/\/+$/, '');

/** Address of this app with the demo data switched on or off. */
export function modeUrl(mock: boolean): string {
  const url = new URL(window.location.href);
  url.searchParams.set('mock', mock ? '1' : '0');
  return url.toString();
}
