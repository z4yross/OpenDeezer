import { useSyncExternalStore } from 'react';
import { layoutViewport, subscribeScale, uiScale } from './scale';

/**
 * Layout breakpoints. The shell reads this to decide which sheets exist, and
 * CSS reads the same value from `data-bp` on the app root.
 *
 * - large:   >= 1800px  adds the lyrics sheet and the sound mini-sheet
 * - desktop: 1100..1799 main sheet + right sheet, as in the 1440 sketches
 * - compact: 701..1099  one sheet; the queue opens in its place
 * - mobile:  <= 700px   five-item bar, mini player, full-screen Flow
 *
 * A phone held sideways is wider than 700px but far too short for the compact
 * chrome (top bar, mini bar and dock), so it stays on the mobile layout; the
 * bar then stands at the side (see "phone held sideways" in shell.css).
 *
 * On a big screen the UI is zoomed (see scale.ts) and the breakpoint is read
 * from the zoomed size, so a 3840px TV at 2× lays out like a 1920px window.
 */
export type Breakpoint = 'mobile' | 'compact' | 'desktop' | 'large';

const queries: [Breakpoint, MediaQueryList][] = [
  ['mobile', window.matchMedia('(max-width: 700px), (max-width: 1000px) and (max-height: 500px)')],
  ['compact', window.matchMedia('(max-width: 1099px)')],
  ['desktop', window.matchMedia('(max-width: 1799px)')],
];

function read(): Breakpoint {
  if (uiScale() !== 1) {
    // The same thresholds as the queries above, on the zoomed size (media queries see the real window).
    const { width, height } = layoutViewport();
    if (width <= 700 || (width <= 1000 && height <= 500)) return 'mobile';
    if (width < 1100) return 'compact';
    if (width < 1800) return 'desktop';
    return 'large';
  }
  for (const [name, query] of queries) if (query.matches) return name;
  return 'large';
}

function subscribe(listener: () => void): () => void {
  queries.forEach(([, query]) => query.addEventListener('change', listener));
  const unscale = subscribeScale(listener);
  return () => {
    queries.forEach(([, query]) => query.removeEventListener('change', listener));
    unscale();
  };
}

export function useBreakpoint(): Breakpoint {
  return useSyncExternalStore(subscribe, read);
}

function readViewport(): string {
  const { width, height } = layoutViewport();
  return `${width}x${height}`;
}

function subscribeViewport(listener: () => void): () => void {
  window.addEventListener('resize', listener);
  const unscale = subscribeScale(listener);
  return () => {
    window.removeEventListener('resize', listener);
    unscale();
  };
}

/** The window's size in layout pixels: the real size below the base, the zoomed size on a big screen (scale.ts). */
export function useViewport(): { width: number; height: number } {
  const [width, height] = useSyncExternalStore(subscribeViewport, readViewport).split('x').map(Number);
  return { width, height };
}
