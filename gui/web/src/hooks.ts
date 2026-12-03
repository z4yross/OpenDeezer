import { useSyncExternalStore } from 'react';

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
 */
export type Breakpoint = 'mobile' | 'compact' | 'desktop' | 'large';

const queries: [Breakpoint, MediaQueryList][] = [
  ['mobile', window.matchMedia('(max-width: 700px), (max-width: 1000px) and (max-height: 500px)')],
  ['compact', window.matchMedia('(max-width: 1099px)')],
  ['desktop', window.matchMedia('(max-width: 1799px)')],
];

function read(): Breakpoint {
  for (const [name, query] of queries) if (query.matches) return name;
  return 'large';
}

function subscribe(listener: () => void): () => void {
  queries.forEach(([, query]) => query.addEventListener('change', listener));
  return () => queries.forEach(([, query]) => query.removeEventListener('change', listener));
}

export function useBreakpoint(): Breakpoint {
  return useSyncExternalStore(subscribe, read);
}

function readViewport(): string {
  return `${window.innerWidth}x${window.innerHeight}`;
}

function subscribeViewport(listener: () => void): () => void {
  window.addEventListener('resize', listener);
  return () => window.removeEventListener('resize', listener);
}

export function useViewport(): { width: number; height: number } {
  const [width, height] = useSyncExternalStore(subscribeViewport, readViewport).split('x').map(Number);
  return { width, height };
}
