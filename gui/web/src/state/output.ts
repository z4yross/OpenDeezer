/**
 * Where the music comes out, per browser:
 *
 * - engine: the computer's player (the default; this browser is its remote)
 * - local:  this browser plays the audio itself (state/playerLocal.ts)
 *
 * The choice is remembered in localStorage. No imports, so it runs under
 * `node --test` as it is.
 */

export type OutputMode = 'engine' | 'local';

export const OUTPUT_KEY = 'opendeezer.output';

/** The part of Web Storage this module needs. */
export interface OutputStore {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

function browserStore(): OutputStore | null {
  try {
    return typeof window === 'undefined' ? null : window.localStorage;
  } catch {
    // Storage is blocked: the choice lasts as long as the page.
    return null;
  }
}

let storage: OutputStore | null = browserStore();
let mode: OutputMode = 'engine';
const listeners = new Set<() => void>();

/** The mode this browser was left in. */
export function rememberedOutput(): OutputMode {
  try {
    return storage?.getItem(OUTPUT_KEY) === 'local' ? 'local' : 'engine';
  } catch {
    return 'engine';
  }
}

export const getOutputMode = (): OutputMode => mode;

export function setOutputMode(next: OutputMode): void {
  try {
    storage?.setItem(OUTPUT_KEY, next);
  } catch {
    // Kept for this page only.
  }
  if (next === mode) return;
  mode = next;
  listeners.forEach((listener) => listener());
}

/**
 * What the browser player has to say besides "playing": a wait, or why it
 * stopped. "" when there is nothing to say.
 */
let note = '';

export const getOutputNote = (): string => note;

export function setOutputNote(next: string): void {
  if (next === note) return;
  note = next;
  listeners.forEach((listener) => listener());
}

export function subscribeOutput(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Tests only: swap the storage and start over. */
export function useOutputStore(next: OutputStore | null): void {
  storage = next;
  mode = 'engine';
  note = '';
}
