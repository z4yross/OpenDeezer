/** The active data source, and the hook screens load through. */
import { useEffect, useMemo, useState } from 'react';
import { ApiError, isAbort } from '../api/client';
import { isMock, mockDelay } from '../api/config';
import { waitFor } from './mockDelay';
import { liveSource } from './liveSource';
import { mockSource } from './mockSource';
import type { DataSource, Load } from './source';

export const source: DataSource = isMock ? mockSource : liveSource;

export interface Resource<T> {
  status: 'loading' | 'ready' | 'error';
  /** Present when ready; also while a newer copy is being fetched. */
  data?: T;
  /** Present on error: a sentence that can be shown as it is. */
  error?: string;
  reload: () => void;
}

type Loader<T> = (signal: AbortSignal) => Load<T>;

export function errorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.unreachable) return 'The engine is not answering.';
    if (error.unauthorized) return 'Sign in to see this.';
    if (error.status >= 500) return 'The engine could not load this.';
    const text = error.message.trim();
    return text ? `${text.charAt(0).toUpperCase()}${text.slice(1)}${/[.!?]$/.test(text) ? '' : '.'}` : 'That did not work.';
  }
  return 'That did not work.';
}

const never = new AbortController().signal;
const noop = () => {};

/** Demo data: the answer is there on the first render, so nothing ever shows a loading state. */
function useSyncResource<T>(key: string | null, load: Loader<T>): Resource<T> {
  const data = useMemo(() => (key === null ? undefined : (load(never) as T)), [key]);
  return key === null ? { status: 'loading', reload: noop } : { status: 'ready', data, reload: noop };
}

/** What was loaded last under each key: going back to a screen shows it at once while it refreshes. */
const cache = new Map<string, unknown>();
const CACHE_LIMIT = 60;

function useAsyncResource<T>(key: string | null, load: Loader<T>): Resource<T> {
  const [nonce, setNonce] = useState(0);
  const [result, setResult] = useState<{ key: string | null; data?: T; error?: string }>({ key: null });

  useEffect(() => {
    if (key === null) return;
    const control = new AbortController();
    Promise.resolve()
      .then(() => load(control.signal))
      .then(
        (data) => {
          if (control.signal.aborted) return;
          if (cache.size >= CACHE_LIMIT) cache.delete(cache.keys().next().value as string);
          cache.set(key, data);
          setResult({ key, data });
        },
        (error: unknown) => {
          if (control.signal.aborted || isAbort(error)) return;
          setResult({ key, error: errorText(error) });
        },
      );
    return () => control.abort();
    // `load` is a fresh closure on every render; the key says when it means something else.
  }, [key, nonce]);

  const reload = () => {
    if (key !== null) cache.delete(key);
    setResult({ key: null });
    setNonce((n) => n + 1);
  };

  if (key === null) return { status: 'loading', reload };
  if (result.key === key) {
    if (result.error !== undefined) return { status: 'error', error: result.error, reload };
    return { status: 'ready', data: result.data, reload };
  }
  if (cache.has(key)) return { status: 'ready', data: cache.get(key) as T, reload };
  return { status: 'loading', reload };
}

/** Demo data that takes `?mockDelay` ms to answer, so the loading states can be seen. */
function useDelayedResource<T>(key: string | null, load: Loader<T>): Resource<T> {
  return useAsyncResource(key, (signal) => waitFor(mockDelay, signal).then(() => load(signal)));
}

/**
 * Load something for a screen.
 * @param key  identifies what is loaded; a change loads again. `null` loads nothing.
 * @param load gets an AbortSignal that fires when the result is no longer wanted.
 */
export const useResource: <T>(key: string | null, load: Loader<T>) => Resource<T> = isMock
  ? mockDelay > 0
    ? useDelayedResource
    : useSyncResource
  : useAsyncResource;
