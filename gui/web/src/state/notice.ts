/** One short message at a time: a command that failed, a download that finished. */
import { useSyncExternalStore } from 'react';

const SHOW_MS = 6000;

let message = '';
let timer = 0;
const listeners = new Set<() => void>();

function set(next: string): void {
  message = next;
  listeners.forEach((listener) => listener());
}

export function notify(text: string): void {
  window.clearTimeout(timer);
  set(text);
  timer = window.setTimeout(() => set(''), SHOW_MS);
}

export function dismissNotice(): void {
  window.clearTimeout(timer);
  set('');
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useNotice(): string {
  return useSyncExternalStore(subscribe, () => message);
}
