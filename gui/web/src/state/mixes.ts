/**
 * The varied Flow as the screens see it: the saved mixes, the Family profiles
 * that can be a lane, private mode and the Spotify import. Making and editing
 * mixes, the profiles, private mode and the import are the computer's own. A
 * joined device gets the list of saved mixes (names, modes and lane labels:
 * no profiles, seeds, suggestion or import) to start one, and may set Comfy
 * or Discover on the mix that plays; the engine refuses it the rest. The demo
 * data keeps a small in-memory copy.
 */
import { useSyncExternalStore } from 'react';
import { api, errorText } from '../api/client';
import { isMock } from '../api/config';
import type { ApiMix, ApiMixes, ApiPrivate, ApiSpotifyStatus, MixMode } from '../api/types';
import { ModeSender, mixMode } from '../data/mixes';
import { openExternal } from '../desktop/shell';
import { notify } from './notice';
import { isDevice } from './role';

/** The mode requests in flight, per mix (see ModeSender). */
const modeSenders = new Map<string, ModeSender>();

export interface MixesState {
  status: 'idle' | 'loading' | 'ready' | 'error';
  error: string;
  data: ApiMixes;
  private: ApiPrivate;
  spotify: ApiSpotifyStatus | null;
}

const EMPTY: ApiMixes = { version: 0, mixes: [], profiles: [], suggestion: null, import: null };
const OFF: ApiPrivate = { on: false, endsAt: 0, noLearn: false };

const demo: ApiMixes = {
  version: 1,
  mixes: [],
  profiles: [
    { id: '2', name: 'bot', picture: '', label: 'Techno', hidden: false },
    { id: '4', name: 'Mercurio', picture: '', label: 'Chill', hidden: false },
  ],
  suggestion: {
    id: '',
    name: 'Metal + Techno + Chill',
    learn: true,
    lanes: [
      { kind: 'flow', label: 'My Flow' },
      { kind: 'profile', profileId: '2', label: 'Techno' },
      { kind: 'profile', profileId: '4', label: 'Chill' },
    ],
  },
  import: null,
};

let state: MixesState = { status: 'idle', error: '', data: EMPTY, private: OFF, spotify: null };
const listeners = new Set<() => void>();

function set(patch: Partial<MixesState>): void {
  state = { ...state, ...patch };
  listeners.forEach((l) => l());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useMixes<T>(selector: (s: MixesState) => T): T {
  return useSyncExternalStore(subscribe, () => selector(state));
}

let lastVersion = -1;
let spotifyTimer = 0;
/** A screen shows the import: its status is asked for again while it runs. */
let spotifyWatching = false;

const fail = (what: string) => (error: unknown) => notify(`${what}: ${errorText(error)}`);

export const mixes = {
  /** Load the mixes once (and again after `reload`). */
  ensure(): void {
    if (state.status === 'loading' || state.status === 'ready') return;
    mixes.reload();
  },

  reload(): void {
    if (isMock) {
      set({ status: 'ready', data: state.data === EMPTY ? demo : state.data });
      return;
    }
    if (state.status !== 'ready') set({ status: 'loading' });
    api.mixes().then(
      (data) => {
        lastVersion = data.version;
        set({ status: 'ready', error: '', data: { ...data, mixes: data.mixes ?? [], profiles: data.profiles ?? [] } });
      },
      (error: unknown) => set({ status: 'error', error: errorText(error) }),
    );
  },

  /** Save a new mix (no id) or an edited one. Resolves to the saved mix, or null when it failed (already said). */
  async save(id: string, body: Omit<ApiMix, 'id'>): Promise<ApiMix | null> {
    if (isMock) {
      const saved = { ...body, id: id || `m${Date.now()}` };
      const list = (state.data.mixes ?? []).filter((m) => m.id !== saved.id);
      set({ data: { ...state.data, mixes: [...list, saved], suggestion: null } });
      return saved;
    }
    try {
      const saved = id ? await api.mixUpdate(id, body) : await api.mixCreate(body);
      mixes.reload();
      return saved;
    } catch (error) {
      fail('The mix was not saved')(error);
      return null;
    }
  },

  /**
   * Comfy or Discover for one saved mix (the Flow screen's switch). It shows at once; the engine saves it in the
   * mix and, when the mix plays, refills the queue in that mode. A failure puts the old mode back.
   */
  setMode(mix: ApiMix, mode: MixMode): void {
    const show = (to: MixMode) =>
      set({ data: { ...state.data, mixes: (state.data.mixes ?? []).map((m) => (m.id === mix.id ? { ...m, mode: to } : m)) } });
    if (isMock) {
      show(mode);
      return;
    }
    // One request at a time per mix, the latest click last; each sends the mode and nothing else of the mix.
    let sender = modeSenders.get(mix.id);
    if (!sender?.pending) {
      if (mixMode(mix) === mode) return;
      sender = new ModeSender(
        mixMode(mix),
        (to) => api.mixSetMode(mix.id, to),
        show,
        fail('The mode was not changed'),
      );
      modeSenders.set(mix.id, sender);
    }
    void sender.set(mode).then(() => {
      if (!modeSenders.get(mix.id)?.pending) mixes.reload();
    });
  },

  async remove(id: string): Promise<boolean> {
    if (isMock) {
      set({ data: { ...state.data, mixes: (state.data.mixes ?? []).filter((m) => m.id !== id) } });
      return true;
    }
    try {
      await api.mixDelete(id);
      mixes.reload();
      return true;
    } catch (error) {
      fail('The mix was not deleted')(error);
      return false;
    }
  },

  /** The listener's style label for a Family profile, or hiding it from the lanes. */
  setProfile(id: string, patch: { label?: string; hidden?: boolean }): void {
    const profiles = (state.data.profiles ?? []).map((p) => (p.id === id ? { ...p, ...patch } : p));
    set({ data: { ...state.data, profiles } });
    if (isMock) return;
    api.mixProfile(id, patch).then((data) => {
      lastVersion = data.version;
      set({ data: { ...data, mixes: data.mixes ?? [], profiles: data.profiles ?? [] } });
    }, fail('The profile was not changed'));
  },

  /**
   * Every player state carries the version of the mixes: one edited in another window (or the Spotify import
   * finishing) shows here without a reload. Nothing is asked for before the mixes were loaded once.
   */
  noteVersion(reported: number | undefined): void {
    if (reported === undefined || reported === lastVersion || state.status !== 'ready') return;
    lastVersion = reported;
    mixes.reload();
  },

  /* ---------- private mode ---------- */

  /** Every player state carries it; the store keeps the last one. */
  notePrivate(reported: ApiPrivate | undefined): void {
    if (!reported) return;
    const p = state.private;
    if (p.on === reported.on && p.endsAt === reported.endsAt && p.noLearn === reported.noLearn) return;
    set({ private: reported });
  },

  setPrivate(on: boolean): void {
    const before = state.private;
    set({ private: { ...before, on, endsAt: on ? Date.now() + 6 * 3600_000 : 0 } });
    if (isMock) return;
    api.setPrivateMode(on).then(
      (p) => set({ private: p }),
      (error: unknown) => {
        set({ private: before });
        fail('Private mode')(error);
      },
    );
  },

  /* ---------- Spotify import ---------- */

  /** Stop following the import (the screen that showed it closed). */
  spotifyStopWatching(): void {
    window.clearTimeout(spotifyTimer);
    spotifyTimer = 0;
    spotifyWatching = false;
  },

  spotifyCheck(): void {
    spotifyWatching = true;
    window.clearTimeout(spotifyTimer);
    if (isMock || isDevice()) {
      set({ spotify: { configured: true, state: 'idle', done: 0, total: 0, redirectUri: '' } });
      return;
    }
    api.spotifyStatus().then(
      (s) => {
        if (!spotifyWatching) return;
        const was = state.spotify?.state;
        set({ spotify: s });
        window.clearTimeout(spotifyTimer);
        if (spotifyWatching && (s.state === 'waiting' || s.state === 'running')) spotifyTimer = window.setTimeout(mixes.spotifyCheck, 1500);
        // The import just ended: its lanes are in the mixes now.
        if (s.state === 'done' && was !== 'done') mixes.reload();
      },
      () => undefined,
    );
  },

  /** Open Spotify's sign-in in the browser and follow the import. */
  spotifyStart(): void {
    if (isMock) return notify('The demo has no Spotify to import from.');
    api.spotifyStart().then((answer) => {
      openExternal(answer.authorizeUrl);
      mixes.spotifyCheck();
    }, fail('Spotify import'));
  },

  spotifyCancel(): void {
    window.clearTimeout(spotifyTimer);
    if (isMock) return;
    api.spotifyCancel().then((s) => set({ spotify: s }), () => undefined);
  },
};
