/**
 * The ambient lights switch as the screens see it: the engine's status (pushed
 * on the event stream, the "ambient" event) and whether Home Assistant is
 * running to drive the lights (an integration token with an open event
 * stream, read from the token list every half minute while someone looks).
 *
 * The computer's own window only: a joined device may not read or change it,
 * and the demo keeps a switch in memory.
 */
import { useSyncExternalStore } from 'react';
import { api } from '../api/client';
import { isMock } from '../api/config';
import type { ApiAmbient } from '../api/types';
import { integrationConnected } from '../data/ambient';
import type { AmbientView } from '../data/ambient';
import { errorText } from '../data/useResource';
import { notify } from './notice';
import { isDevice } from './role';

const CONNECTED_EVERY_MS = 30_000;

let view: AmbientView & { saving: boolean } = isMock
  ? { status: { enabled: false, trackId: '', inks: [] }, connected: true, saving: false }
  : { status: null, connected: false, saving: false };
const listeners = new Set<() => void>();
let timer: number | undefined;

function set(next: Partial<typeof view>): void {
  view = { ...view, ...next };
  listeners.forEach((l) => l());
}

/** The engine's status, from the event stream or a poll. */
export function applyAmbientStatus(status: ApiAmbient): void {
  if (isDevice()) return;
  const same =
    view.status &&
    view.status.enabled === status.enabled &&
    view.status.trackId === status.trackId &&
    view.status.inks.join() === status.inks.join();
  if (!same) set({ status: { ...status, inks: status.inks ?? [] } });
}

async function refreshConnected(): Promise<void> {
  if (isMock || isDevice()) return;
  try {
    const connected = integrationConnected(await api.remoteTokens());
    if (connected !== view.connected) set({ connected });
  } catch {
    // Keep what was known; the next round tries again.
  }
}

/** Switch the lights on or off. Shown at once; the engine's answer settles it. */
export function setAmbient(enabled: boolean): void {
  const before = view.status;
  if (!before || view.saving) return;
  set({ status: { ...before, enabled } });
  if (isMock) return;
  set({ saving: true });
  api.setAmbient(enabled).then(
    (status) => set({ status, saving: false }),
    (error: unknown) => {
      set({ status: before, saving: false });
      notify(`Ambient lights: ${errorText(error)}`);
    },
  );
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (listeners.size === 1 && !isMock && !isDevice()) {
    void refreshConnected();
    timer = window.setInterval(() => void refreshConnected(), CONNECTED_EVERY_MS);
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      window.clearInterval(timer);
      timer = undefined;
    }
  };
}

export function useAmbient<T>(selector: (v: typeof view) => T): T {
  return useSyncExternalStore(subscribe, () => selector(view));
}
