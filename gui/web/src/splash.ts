/**
 * The start-up splash: the poster index.html draws before the app's scripts
 * run. It stays until the engine has answered (the screens then draw their
 * own loading skeletons) and goes with a short fade. In the Android app the
 * system splash hands over to it; in the desktop window the start page shows
 * the same poster first (see index.html).
 */
import type { AuthStatus } from './api/types';
import type { Phase } from './state/session';

/** Past this, the splash goes even if the engine has not answered: the "Connecting" screen says what is going on. */
export const SPLASH_MAX_MS = 12_000;
/** The splash shows at least this long after the page starts, so a fast start does not just blink it. */
export const SPLASH_MIN_MS = 1_500;
/** Longest the fade may take before the splash is removed anyway. */
const FADE_MS = 280;

/**
 * Whether the app has something of its own to show: not while the engine is
 * still being reached, and not while it is still signing in on its own (the
 * start-up auto-login), or the sign-in screen would flash before the app.
 */
export function splashCanLeave(phase: Phase, auth?: Pick<AuthStatus, 'loggedIn' | 'loggingIn'> | null): boolean {
  if (phase === 'connecting' || phase === 'joining') return false;
  if (phase === 'ready' && auth && !auth.loggedIn && auth.loggingIn) return false;
  return true;
}

let gone = false;

/** How much longer the splash must stay to have been up SPLASH_MIN_MS, given the time since the page started. */
export function splashWait(elapsedMs: number): number {
  return Math.max(0, SPLASH_MIN_MS - elapsedMs);
}

/** Take the splash away, once, but not before it has been up SPLASH_MIN_MS. Safe to call again and where there is none. */
export function hideSplash(): void {
  if (gone || typeof document === 'undefined') return;
  gone = true;
  const wait = splashWait(performance.now());
  if (wait > 0) window.setTimeout(removeSplash, wait);
  else removeSplash();
}

function removeSplash(): void {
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
