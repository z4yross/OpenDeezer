/**
 * Whether the lyrics are already on screen in their own sheet or panel (the large layout's Lyrics sheet, the side
 * panel's Lyrics tab). The Flow poster then leaves its lyric strip out: the same lines twice is noise.
 */
import { useEffect, useSyncExternalStore } from 'react';

let shown = 0;
const listeners = new Set<() => void>();

function emit(): void {
  listeners.forEach((fn) => fn());
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

/** Called by a view that shows the lyrics: while it is mounted and `on`, the lyrics count as on screen. */
export function useShowsLyrics(on = true): void {
  useEffect(() => {
    if (!on) return;
    shown += 1;
    emit();
    return () => {
      shown -= 1;
      emit();
    };
  }, [on]);
}

/** True while some view shows the lyrics. */
export function useLyricsOnScreen(): boolean {
  return useSyncExternalStore(
    subscribe,
    () => shown > 0,
    () => false,
  );
}
