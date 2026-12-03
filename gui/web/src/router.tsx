/** Tiny hash router: `#/album/low-tide-sessions?q=x`. No dependency needed for a dozen routes. */
import { useMemo, useSyncExternalStore } from 'react';
import type { AnchorHTMLAttributes } from 'react';

export interface Route {
  /** Path without the query, always starting with "/". */
  path: string;
  segments: string[];
  query: URLSearchParams;
}

/**
 * What each history entry remembers. `depth` counts the in-app steps behind
 * it, so "back" knows whether there is anything of ours to go back to (the
 * desktop window has no browser button to fall back on). `panel` marks the
 * entry of an open now-playing panel on narrow layouts, which makes the
 * browser's and the phone's back button close it.
 */
interface EntryState {
  depth: number;
  panel?: boolean;
}

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((listener) => listener());
window.addEventListener('hashchange', notify);
// Entries that share a hash (the panel one) only announce themselves with popstate.
window.addEventListener('popstate', notify);

function currentHash(): string {
  const hash = window.location.hash.replace(/^#/, '');
  return hash.startsWith('/') ? hash : '/';
}

function entryState(): EntryState {
  const state: unknown = window.history.state;
  if (state && typeof state === 'object' && typeof (state as EntryState).depth === 'number') return state as EntryState;
  return { depth: 0 };
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function navigate(to: string, options: { replace?: boolean } = {}): void {
  const { depth, panel } = entryState();
  // Leaving from an open panel takes the panel's entry, so "back" does not reopen it.
  if (options.replace || panel) window.history.replaceState({ depth }, '', `#${to}`);
  else window.history.pushState({ depth: depth + 1 }, '', `#${to}`);
  // Neither call fires hashchange. Notify now so controlled inputs bound to the route never lag a keystroke behind.
  notify();
}

/** One step back inside the app; with nothing of ours behind, go to `fallback` instead of leaving. */
export function goBack(fallback = '/home'): void {
  if (entryState().depth > 0) window.history.back();
  else if (currentHash() !== fallback) navigate(fallback, { replace: true });
}

/** True when "back" stays inside the app. */
export function useCanGoBack(): boolean {
  return useSyncExternalStore(subscribe, () => entryState().depth > 0);
}

/* The now-playing panel that covers the main sheet on narrow layouts is a history entry of its own. */

export function openPanelEntry(): void {
  const { depth, panel } = entryState();
  if (panel) return;
  window.history.pushState({ depth: depth + 1, panel: true }, '', window.location.href);
  notify();
}

export function closePanelEntry(): void {
  if (entryState().panel) window.history.back();
}

export function usePanelEntry(): boolean {
  return useSyncExternalStore(subscribe, () => entryState().panel === true);
}

export function useRoute(): Route {
  const hash = useSyncExternalStore(subscribe, currentHash);
  return useMemo(() => {
    const [path, search = ''] = hash.split('?');
    return {
      path,
      segments: path.split('/').filter(Boolean).map(decodeURIComponent),
      query: new URLSearchParams(search),
    };
  }, [hash]);
}

interface LinkProps extends Omit<AnchorHTMLAttributes<HTMLAnchorElement>, 'href'> {
  to: string;
}

export function Link({ to, onClick, ...rest }: LinkProps) {
  return (
    <a
      href={`#${to}`}
      onClick={(event) => {
        onClick?.(event);
        // Plain clicks go through navigate() so the entry carries its depth; anything else is the browser's.
        if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || rest.target) return;
        event.preventDefault();
        if (currentHash() !== to) navigate(to);
        // The place you are already at: the only thing left to do is close the panel over it.
        else closePanelEntry();
      }}
      {...rest}
    />
  );
}
