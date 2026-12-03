/** One short message at a time: a command that failed, a download that finished. */
import { useSyncExternalStore } from 'react';

const SHOW_MS = 6000;
/** A message that offers a way back stays long enough to read it and reach the button. */
const SHOW_WITH_ACTION_MS = 9000;

/** One thing the listener can do about the message, for example "Undo". */
export interface NoticeAction {
  label: string;
  run(): void;
}

let message = '';
let action: NoticeAction | null = null;
let timer = 0;
const listeners = new Set<() => void>();

function set(next: string, nextAction: NoticeAction | null = null): void {
  message = next;
  action = nextAction;
  listeners.forEach((listener) => listener());
}

export function notify(text: string, withAction?: NoticeAction): void {
  window.clearTimeout(timer);
  set(text, withAction ?? null);
  timer = window.setTimeout(() => set(''), withAction ? SHOW_WITH_ACTION_MS : SHOW_MS);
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

/** The action of the message on screen, or null. */
export function useNoticeAction(): NoticeAction | null {
  return useSyncExternalStore(subscribe, () => action);
}
