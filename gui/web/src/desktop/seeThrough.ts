/**
 * Transparent mode of the desktop window: the solid ground and the sheets' fill fade out, so the
 * desktop shows through; the giant backdrop letters stay in translucent white over translucent
 * gradients of the cover's colours, and text, covers, icons and controls stay as they are.
 *
 * Where it is offered, the window is created able to show through (corelib/desktop_main.go; Windows
 * only takes that when the window is made) but keeps an opaque ground of its own. The switch has two
 * halves: the window's ground, cleared while the mode is on (the `onWindow` hook, which the desktop
 * shell turns into a window event), and the page's backgrounds: `<html data-see-through="on">`
 * and `--see-through` (0 to 1, how much of the background is left) drive styles/desktop.css.
 *
 * Remembered in localStorage, like the other choices of this window. No imports, so it runs under
 * `node --test` as it is.
 */

export const SEE_THROUGH_KEY = 'opendeezer.window.seeThrough';

/** What is left of the background when the mode is first turned on, in percent. */
export const SEE_THROUGH_DEFAULT_OPACITY = 30;

export interface SeeThrough {
  on: boolean;
  /** How much of the ground and the sheets' fill stays, 0 (fully clear) to 100. */
  opacity: number;
}

export const SEE_THROUGH_OFF: SeeThrough = { on: false, opacity: SEE_THROUGH_DEFAULT_OPACITY };

/** The part of Web Storage this module needs. */
export interface SeeThroughStore {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export function clampOpacity(value: unknown): number {
  const n = typeof value === 'number' ? value : Number.NaN;
  if (!Number.isFinite(n)) return SEE_THROUGH_DEFAULT_OPACITY;
  return Math.min(100, Math.max(0, Math.round(n)));
}

/** Reads a stored value; anything unreadable is the mode off. */
export function parseSeeThrough(raw: string | null): SeeThrough {
  if (!raw) return SEE_THROUGH_OFF;
  try {
    const value = JSON.parse(raw) as Partial<SeeThrough> | null;
    if (!value || typeof value !== 'object') return SEE_THROUGH_OFF;
    return { on: value.on === true, opacity: clampOpacity(value.opacity) };
  } catch {
    return SEE_THROUGH_OFF;
  }
}

function browserStore(): SeeThroughStore | null {
  try {
    return typeof window === 'undefined' ? null : window.localStorage;
  } catch {
    // Storage is blocked: the choice lasts as long as the page.
    return null;
  }
}

let storage: SeeThroughStore | null = browserStore();
let state: SeeThrough = SEE_THROUGH_OFF;
let page: { dataset: DOMStringMap; style: CSSStyleDeclaration } | null = null;
let windowGround: ((clear: boolean) => void) | null = null;
let groundClear: boolean | null = null;
const listeners = new Set<() => void>();

function apply(): void {
  if (!page) return;
  if (state.on) page.dataset.seeThrough = 'on';
  else delete page.dataset.seeThrough;
  page.style.setProperty('--see-through', String(state.opacity / 100));
  // Told only when it changes: the slider moves the page's backgrounds, not the window's.
  if (windowGround && groundClear !== state.on) {
    groundClear = state.on;
    windowGround(state.on);
  }
}

/**
 * Takes the remembered choice and applies it to `root` (the page's <html>), and to the window
 * through `onWindow` (true: clear the window's own ground, false: make it opaque again). Called by
 * the desktop shell only, where the window can show through, before the app is drawn: a browser,
 * the Android app, the demo data and a window that cannot show through never get it.
 */
export function startSeeThrough(root: HTMLElement, onWindow?: (clear: boolean) => void): void {
  page = root;
  windowGround = onWindow ?? null;
  groundClear = null;
  try {
    state = parseSeeThrough(storage?.getItem(SEE_THROUGH_KEY) ?? null);
  } catch {
    state = SEE_THROUGH_OFF;
  }
  apply();
}

/** False until the desktop shell has started it: Settings and the window buttons offer it only then. */
export const seeThroughAvailable = (): boolean => page !== null;

export const getSeeThrough = (): SeeThrough => state;

export function setSeeThrough(next: Partial<SeeThrough>): void {
  const merged: SeeThrough = {
    on: next.on ?? state.on,
    opacity: next.opacity === undefined ? state.opacity : clampOpacity(next.opacity),
  };
  if (merged.on === state.on && merged.opacity === state.opacity) return;
  state = merged;
  try {
    storage?.setItem(SEE_THROUGH_KEY, JSON.stringify(state));
  } catch {
    // Kept for this page only.
  }
  apply();
  listeners.forEach((listener) => listener());
}

export function subscribeSeeThrough(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Tests only: swap the storage and start over. */
export function useSeeThroughStore(next: SeeThroughStore | null): void {
  storage = next;
  state = SEE_THROUGH_OFF;
  page = null;
  windowGround = null;
  groundClear = null;
}
