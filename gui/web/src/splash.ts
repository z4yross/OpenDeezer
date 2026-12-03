/**
 * The start-up splash: the poster index.html draws before the app's scripts
 * run. It stays until the engine has answered (the screens then draw their
 * own loading skeletons) and goes with a short fade. In the Android app the
 * system splash hands over to it; in the desktop window the start page shows
 * the same poster first (see index.html).
 */
import type { Phase } from './state/session';

/** Past this, the splash goes even if the engine has not answered: the "Connecting" screen says what is going on. */
export const SPLASH_MAX_MS = 12_000;
/** Longest the fade may take before the splash is removed anyway. */
const FADE_MS = 280;

/** Whether the app has something of its own to show: anything but still reaching the engine. */
export function splashCanLeave(phase: Phase): boolean {
  return phase !== 'connecting' && phase !== 'joining';
}

let gone = false;

/** Take the splash away, once. Safe to call again and where there is none. */
export function hideSplash(): void {
  if (gone || typeof document === 'undefined') return;
  gone = true;
  const splash = document.getElementById('splash');
  if (!splash) return;
  const remove = () => splash.remove();
  if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
    remove();
    return;
  }
  splash.classList.add('is-leaving');
  splash.addEventListener('transitionend', remove, { once: true });
  window.setTimeout(remove, FADE_MS + 120);
}
