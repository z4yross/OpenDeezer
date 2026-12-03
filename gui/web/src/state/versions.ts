/**
 * The versions preferences as the screens use them: one store, the same
 * actions with the engine behind them or, in the demo, a list kept in memory.
 * The engine applies them itself (to Flow, the mixes and its endless queue).
 *
 * Set from the menu of the playing track, a preference that names another
 * recording of the song also swaps the playing track for it, wherever it
 * plays: the engine does it itself (`replace`), this browser's own player and
 * a controlled device are told here. The rest of the queue stays.
 */
import { useEffect, useState, useSyncExternalStore } from 'react';
import { api } from '../api/client';
import { isMock } from '../api/config';
import { getTrack } from '../data/catalog';
import { toTrack } from '../data/map';
import { mockTrackVersions, mockVersionEntries } from '../data/mock';
import { changeNotice, withVersion } from '../data/versions';
import type { TrackVersions, VersionEntry, VersionMode, VersionReplace, VersionsChange, VersionTrack } from '../data/versions';
import { notify } from './notice';
import { getOutputMode } from './output';
import { replaceLocalCurrent } from './playerLocal';
import { remoteActive, replaceRemoteCurrent } from './playerRemote';
import { store as playerStore } from './store';
import { isDevice } from './role';

export interface VersionsState {
  entries: VersionEntry[];
  /** "idle" until something asks for the list. */
  status: 'idle' | 'loading' | 'ready' | 'error';
}

let state: VersionsState = { entries: [], status: 'idle' };
const listeners = new Set<() => void>();

function set(patch: Partial<VersionsState>): void {
  state = { ...state, ...patch };
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/* ---------- the two backends ---------- */

interface Backend {
  list(): Promise<VersionsChange>;
  add(trackId: string, mode: VersionMode, preferId?: string, replace?: VersionReplace): Promise<VersionsChange>;
  setEnabled(id: string, enabled: boolean): Promise<VersionsChange>;
  remove(id: string): Promise<VersionsChange>;
  report(trackId: string, candidates: boolean, signal?: AbortSignal): Promise<TrackVersions>;
}

const live: Backend = {
  list: () => api.versions(),
  add: (trackId, mode, preferId, replace) => api.versionsAdd(trackId, mode, preferId, replace),
  setEnabled: (id, enabled) => api.versionsSetEnabled(id, enabled),
  remove: (id) => api.versionsRemove(id),
  report: (trackId, candidates, signal) => api.trackVersions(trackId, candidates, signal),
};

/* The demo: a list in memory and made-up reports (data/mock.ts). Nothing is swapped in its queue. */

let demoEntries: VersionEntry[] = mockVersionEntries;
let demoVersion = 1;

const demoChange = (entries: VersionEntry[]): Promise<VersionsChange> => {
  demoEntries = entries;
  demoVersion += 1;
  return Promise.resolve({ version: demoVersion, entries, swapped: 0, removed: 0 });
};

const demoRule = (report: TrackVersions): VersionEntry | null => demoEntries.find((e) => e.songKey === report.songKey) ?? null;

const demo: Backend = {
  list: () => Promise.resolve({ version: demoVersion, entries: demoEntries, swapped: 0, removed: 0 }),
  add(trackId, mode, preferId) {
    const report = mockTrackVersions(trackId);
    const chosen = report.candidates?.find((c) => c.id === preferId) ?? report.track;
    const shown = mode === 'prefer' ? chosen : report.track;
    return demoChange(
      withVersion(demoEntries, {
        id: `v-${Date.now()}`,
        songKey: report.songKey,
        title: getTrack(trackId).title,
        mode,
        ...(mode === 'prefer' ? { preferId: chosen.id } : {}),
        composers: report.track.composers.map((c) => c.toLowerCase()),
        enabled: true,
        addedAt: new Date().toISOString(),
        subtitle: shown.artist,
        image: shown.image,
      }),
    );
  },
  setEnabled: (id, enabled) => demoChange(demoEntries.map((e) => (e.id === id ? { ...e, enabled } : e))),
  remove: (id) => demoChange(demoEntries.filter((e) => e.id !== id)),
  report: (trackId, candidates) =>
    // A search takes a moment with the engine; the demo shows that wait too.
    new Promise((done) =>
      window.setTimeout(
        () => {
          const report = mockTrackVersions(trackId);
          done({ ...report, rule: demoRule(report), candidates: candidates ? report.candidates : null });
        },
        candidates ? 600 : 150,
      ),
    ),
};

const backend = (): Backend => (isMock ? demo : live);

/* ---------- loading and actions ---------- */

/* ---------- swapping the playing track ---------- */

/** Where the music this window shows comes out. */
type Where = 'engine' | 'local' | 'remote';

const playsWhere = (): Where => (remoteActive() ? 'remote' : !isMock && getOutputMode() === 'local' ? 'local' : 'engine');

/** The recording, known to the screens (its title, artist and artwork). */
function register(t: VersionTrack): void {
  toTrack({
    id: t.id,
    name: t.title,
    durationMs: t.durationMs,
    artists: t.artistId ? [{ id: t.artistId, name: t.artist }] : null,
    artistLine: t.artist,
    artistId: t.artistId,
    albumName: t.album,
    artworkUrl: t.image,
    explicit: false,
  });
}

/**
 * Swap the playing `from` for the recording the engine named, where the
 * engine does not play it itself. Returns the artist now playing, or "".
 */
function swapElsewhere(where: Where, from: string, change: VersionsChange): string {
  const to = change.replacement;
  if (!to) return '';
  register(to);
  if (where === 'engine') return change.replaced ? to.artist : '';
  if (playerStore.get().currentId !== from) return '';
  const done = where === 'local' ? replaceLocalCurrent(from, to.id) : replaceRemoteCurrent(from, to.id);
  return done ? to.artist : '';
}

/** Bumped by every change, so a report on screen asks again. */
let changes = 0;

function commit(change: VersionsChange): void {
  changes += 1;
  set({ entries: change.entries ?? [], status: 'ready' });
}

function load(): void {
  backend()
    .list()
    .then(commit, () => {
      if (state.status !== 'ready') set({ status: 'error' });
    });
}

async function run(change: Promise<VersionsChange>): Promise<VersionsChange | null> {
  try {
    const done = await change;
    commit(done);
    return done;
  } catch {
    notify('That did not go through. Nothing was changed.');
    return null;
  }
}

export const versions = {
  /** Fetch the list unless it is here already. A joined device is shown none of it. */
  ensure(): void {
    if (isDevice()) return;
    if (state.status === 'idle' || state.status === 'error') {
      set({ status: 'loading' });
      load();
    }
  },

  /**
   * Set the preference for the song of `trackId`, say so, and offer to take
   * it back: `previous` (the song's preference before) is put back, or the
   * new entry goes. With `replace` (the menu of the playing track) the
   * playing track gives way to the recording the preference plays instead;
   * undo puts the preference back, not the track.
   */
  async set(trackId: string, title: string, mode: VersionMode, preferId?: string, previous?: VersionEntry | null, replace = false): Promise<void> {
    const before = new Set(state.entries.map((e) => e.id));
    const where = playsWhere();
    const asked = replace && !isMock;
    const done = await run(backend().add(trackId, mode, preferId, asked ? (where === 'engine' ? 'engine' : 'answer') : undefined));
    if (!done) return;
    // The track still has to be the one playing: the engine checks that itself.
    const now = asked ? swapElsewhere(where, trackId, done) : '';
    const made = previous ? undefined : done.entries.find((e) => !before.has(e.id));
    notify(changeNotice(mode, title, done, now), {
      label: 'Undo',
      run: () => {
        if (previous) void run(backend().add(trackId, previous.mode, previous.mode === 'prefer' ? previous.preferId : undefined));
        else if (made) void run(backend().remove(made.id));
      },
    });
  },

  /** Any version again: the song's preference goes. */
  async clear(entry: VersionEntry): Promise<void> {
    const done = await run(backend().remove(entry.id));
    if (done) notify(changeNotice('any', entry.title, done));
  },

  async setEnabled(id: string, enabled: boolean): Promise<void> {
    await run(backend().setEnabled(id, enabled));
  },

  async remove(id: string): Promise<void> {
    await run(backend().remove(id));
  },
};

/** The list. It loads the first time a screen that shows it is on screen. */
export function useVersions(): VersionsState {
  useEffect(() => versions.ensure(), []);
  return useSyncExternalStore(subscribe, () => state);
}

export type ReportLookup = { status: 'idle' | 'loading' | 'ready' | 'failed'; data?: TrackVersions };

/**
 * What the engine makes of a track, asked for while `enabled`, again after
 * every change of the list. Without `candidates` it is cheap (cached by the
 * engine): the Flow screen asks for it on every track.
 */
export function useTrackVersions(trackId: string, candidates: boolean, enabled: boolean): ReportLookup {
  const [lookup, setLookup] = useState<ReportLookup & { key: string }>({ key: '', status: 'idle' });
  const key = `${trackId}|${candidates}`;
  const changed = useSyncExternalStore(subscribe, () => changes);
  useEffect(() => {
    if (!enabled || !trackId || isDevice()) return;
    const abort = new AbortController();
    setLookup((prev) => (prev.key === key && prev.data ? prev : { key, status: 'loading' }));
    backend()
      .report(trackId, candidates, abort.signal)
      .then(
        (data) => {
          if (!abort.signal.aborted) setLookup({ key, status: 'ready', data });
        },
        () => {
          if (!abort.signal.aborted) setLookup((prev) => ({ key, status: 'failed', data: prev.key === key ? prev.data : undefined }));
        },
      );
    return () => abort.abort();
  }, [key, enabled, changed]);
  if (!enabled || !trackId) return { status: 'idle' };
  return lookup.key === key ? lookup : { status: 'loading' };
}
