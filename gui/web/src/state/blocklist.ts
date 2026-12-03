/**
 * The "Not for me" list as the screens use it: one store, the same actions
 * with the engine behind them or, in the demo, a list kept in memory.
 *
 * The engine applies the list itself (it filters Flow and the mixes, and
 * takes blocked rows out of its queue). Two things are left to this side:
 * a browser that plays the music itself has a queue of its own to clean up,
 * and the demo has no engine at all.
 */
import { useEffect, useSyncExternalStore } from 'react';
import { api } from '../api/client';
import { isMock } from '../api/config';
import { getTrack } from '../data/catalog';
import { addedNotice, blocks, isBlocked, withAllEnabled, withEnabled, withEntry, withoutEntry } from '../data/blocklist';
import type { BlockArt, BlockChange, BlockEntry, BlockGenre, BlockKind, BlockOptions } from '../data/blocklist';
import { mockBlockEntries, mockBlockGenres, mockGenresOf } from '../data/mock';
import { setBlocklistVersionListener } from './blocklistVersion';
import { notify } from './notice';
import { getOutputMode } from './output';
import { pruneLocal } from './playerLocal';
import { isDevice } from './role';
import { store as playerStore } from './store';

export interface BlocklistState {
  entries: BlockEntry[];
  /** "idle" until something asks for the list. */
  status: 'idle' | 'loading' | 'ready' | 'error';
}

let state: BlocklistState = { entries: [], status: 'idle' };
const listeners = new Set<() => void>();

function set(patch: Partial<BlocklistState>): void {
  state = { ...state, ...patch };
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/* ---------- the two backends ---------- */

interface Backend {
  list(): Promise<BlockChange>;
  add(kind: BlockKind, id: string, name: string, skip: boolean, art: BlockArt): Promise<BlockChange>;
  remove(kind: BlockKind, id: string): Promise<BlockChange>;
  setEnabled(kind: BlockKind, id: string, enabled: boolean): Promise<BlockChange>;
  setAllEnabled(kind: BlockKind | '', enabled: boolean): Promise<BlockChange>;
  options(trackId: string, signal?: AbortSignal): Promise<BlockOptions>;
  genres(): Promise<BlockGenre[]>;
}

const live: Backend = {
  list: () => api.blocklist(),
  add: (kind, id, name, skip, art) => api.blockAdd(kind, id, name, skip, art),
  remove: (kind, id) => api.blockRemove(kind, id),
  setEnabled: (kind, id, enabled) => api.blockSetEnabled(kind, id, enabled),
  setAllEnabled: (kind, enabled) => api.blockSetAllEnabled(kind, enabled),
  options: (trackId, signal) => api.blockOptions(trackId, signal),
  genres: () => api.blockGenres(),
};

/* The demo: a list in memory, sample genres per artist, and the demo queue cleaned by hand. */

let demoEntries: BlockEntry[] = mockBlockEntries;
let demoVersion = 1;

const demoFacts = (trackId: string) => {
  const track = getTrack(trackId);
  return { id: trackId, artistIds: [track.artistId], genreIds: mockGenresOf(track.artistId).map((g) => g.id) };
};

/** True when the demo list blocks the track. The demo player asks before it queues more Flow. */
export const demoBlocks = (trackId: string): boolean => blocks(demoEntries, demoFacts(trackId));

/** Take what the demo list blocks out of the demo queue: the rows after the playing one and, with `skip`, the playing one. */
function demoApply(skip: boolean): Pick<BlockChange, 'skipped' | 'removed'> {
  const player = playerStore.get();
  if (!player.endless || player.index < 0) return { skipped: false, removed: 0 };
  const head = player.queue.slice(0, player.index + 1);
  const rest = player.queue.slice(player.index + 1);
  const kept = rest.filter((id) => !demoBlocks(id));
  const skipped = skip && kept.length > 0 && demoBlocks(player.queue[player.index]);
  const queue = [...head, ...kept];
  const index = skipped ? player.index + 1 : player.index;
  playerStore.set({ queue, index, currentId: queue[index] ?? '', ...(skipped ? { position: 0 } : {}) });
  return { skipped, removed: rest.length - kept.length };
}

function demoChange(entries: BlockEntry[], effect: Pick<BlockChange, 'skipped' | 'removed'> = { skipped: false, removed: 0 }): Promise<BlockChange> {
  demoEntries = entries;
  demoVersion += 1;
  return Promise.resolve({ version: demoVersion, entries, ...effect });
}

const demo: Backend = {
  list: () => Promise.resolve({ version: demoVersion, entries: demoEntries, skipped: false, removed: 0 }),
  add(kind, id, name, skip, art) {
    demoEntries = withEntry(demoEntries, kind, id, name, new Date().toISOString(), art);
    return demoChange(demoEntries, demoApply(skip));
  },
  remove: (kind, id) => demoChange(withoutEntry(demoEntries, kind, id)),
  setEnabled(kind, id, enabled) {
    demoEntries = withEnabled(demoEntries, kind, id, enabled);
    return demoChange(demoEntries, enabled ? demoApply(false) : undefined);
  },
  setAllEnabled(kind, enabled) {
    demoEntries = withAllEnabled(demoEntries, kind, enabled);
    return demoChange(demoEntries, enabled ? demoApply(false) : undefined);
  },
  options: (trackId) =>
    // Genres take a moment with the engine (a lookup per album); the demo shows that wait too.
    new Promise((done) => {
      window.setTimeout(() => {
        const track = getTrack(trackId);
        done({
          track: { id: trackId, name: track.title, blocked: isBlocked(demoEntries, 'track', trackId) },
          artists: track.artistId
            ? [{ id: track.artistId, name: track.artistName, blocked: isBlocked(demoEntries, 'artist', track.artistId) }]
            : [],
          genres: mockGenresOf(track.artistId).map((g) => ({ ...g, blocked: isBlocked(demoEntries, 'genre', g.id) })),
          genresKnown: true,
        });
      }, 450);
    }),
  genres: () => new Promise((done) => window.setTimeout(() => done(mockBlockGenres), 250)),
};

const backend = (): Backend => (isMock ? demo : live);

/* ---------- loading ---------- */

let version = -1;
let loading: Promise<void> | null = null;

function commit(change: BlockChange): void {
  version = change.version;
  set({ entries: change.entries ?? [], status: 'ready' });
}

function load(): Promise<void> {
  loading ??= backend()
    .list()
    .then(commit, () => {
      if (state.status !== 'ready') set({ status: 'error' });
    })
    .finally(() => {
      loading = null;
    });
  return loading;
}

/*
 * The engine reports the version of its list with every player state. A
 * number other than the one held means another window or device changed the
 * list. Nothing is fetched before a screen has asked for the list.
 */
setBlocklistVersionListener((reported) => {
  if (reported === version || state.status === 'idle') return;
  if (reported === 0) {
    // Signed out: there is no list.
    version = 0;
    set({ entries: [], status: 'idle' });
    return;
  }
  void load();
});

/* ---------- actions ---------- */

const FAILED = 'That did not go through. The list is unchanged.';

/** True while the music comes out of this browser, which keeps a queue of its own. */
const playsHere = (): boolean => !isMock && getOutputMode() === 'local';

async function run(change: Promise<BlockChange>): Promise<BlockChange | null> {
  try {
    const done = await change;
    commit(done);
    return done;
  } catch {
    notify(FAILED);
    return null;
  }
}

/** The browser's own queue: drop what the engine now says is blocked. */
async function cleanLocalQueue(skip: boolean): Promise<Pick<BlockChange, 'skipped' | 'removed'>> {
  const player = playerStore.get();
  const ids = player.queue.slice(Math.max(0, player.index));
  if (ids.length === 0) return { skipped: false, removed: 0 };
  try {
    return pruneLocal(new Set(await api.blockCheck(ids.slice(0, 500))), skip);
  } catch {
    return { skipped: false, removed: 0 };
  }
}

export const blocklist = {
  /** Fetch the list unless it is here already. */
  ensure(): void {
    // A joined device has no say in the list and is not shown it.
    if (isDevice()) return;
    if (state.status === 'idle' || state.status === 'error') {
      set({ status: 'loading' });
      void load();
    }
  },

  /**
   * Block something, say so, and offer to take it back. Whatever was skipped
   * or taken out of the queue stays that way: undo only lifts the block.
   */
  async add(kind: BlockKind, id: string, name: string, art: BlockArt = {}): Promise<void> {
    const here = playsHere();
    const known = state.entries.find((e) => e.kind === kind && e.id === id);
    const done = await run(backend().add(kind, id, name, !here, art));
    if (!done) return;
    const effect = here ? await cleanLocalQueue(true) : done;
    const recommended = here ? effect.skipped || effect.removed > 0 || playerStore.get().endless : playerStore.get().endless;
    notify(addedNotice(kind, name, effect, recommended), {
      label: 'Undo',
      run: () => {
        // What was only switched off before goes back to that; a new entry goes away.
        void run(known ? backend().setEnabled(kind, id, known.enabled) : backend().remove(kind, id));
      },
    });
  },

  async remove(kind: BlockKind, id: string): Promise<void> {
    await run(backend().remove(kind, id));
  },

  async setEnabled(kind: BlockKind, id: string, enabled: boolean): Promise<void> {
    const done = await run(backend().setEnabled(kind, id, enabled));
    if (done && enabled && playsHere()) await cleanLocalQueue(false);
  },

  async setAllEnabled(kind: BlockKind | '', enabled: boolean): Promise<void> {
    const done = await run(backend().setAllEnabled(kind, enabled));
    if (done && enabled && playsHere()) await cleanLocalQueue(false);
  },

  /**
   * The one switch the screens show: on keeps the thing out (adding it when
   * it is not listed yet), off sets it aside without losing it.
   */
  async toggle(kind: BlockKind, id: string, name: string, on: boolean, art: BlockArt = {}): Promise<void> {
    const known = state.entries.find((e) => e.kind === kind && e.id === id);
    if (on && !known) await blocklist.add(kind, id, name, art);
    else if (known) await blocklist.setEnabled(kind, id, on);
  },

  /** What could be blocked for a track. Rejects when the engine cannot be asked. */
  options: (trackId: string, signal?: AbortSignal): Promise<BlockOptions> => backend().options(trackId, signal),
};

/** The list. It loads the first time a screen that shows it is on screen. */
export function useBlocklist(): BlocklistState {
  useEffect(() => blocklist.ensure(), []);
  return useSyncExternalStore(subscribe, () => state);
}

/* ---------- Deezer's genres, to pick from ---------- */

export interface BlockGenresState {
  genres: BlockGenre[];
  status: 'idle' | 'loading' | 'ready' | 'error';
}

let genresState: BlockGenresState = { genres: [], status: 'idle' };
const genreListeners = new Set<() => void>();

function setGenres(next: BlockGenresState): void {
  genresState = next;
  genreListeners.forEach((listener) => listener());
}

function subscribeGenres(listener: () => void): () => void {
  genreListeners.add(listener);
  return () => genreListeners.delete(listener);
}

/** Fetch the genre list once (the engine caches it too); again after a failure. */
export function ensureBlockGenres(): void {
  if (isDevice() || genresState.status === 'loading' || genresState.status === 'ready') return;
  setGenres({ ...genresState, status: 'loading' });
  backend()
    .genres()
    .then(
      (genres) => setGenres({ genres, status: 'ready' }),
      () => setGenres({ ...genresState, status: 'error' }),
    );
}

/** The genre picture for an id, when the list is here. */
export const genreImage = (id: string): string => genresState.genres.find((g) => g.id === id)?.image ?? '';

/** Deezer's genres. They load the first time a screen that shows them is on screen. */
export function useBlockGenres(): BlockGenresState {
  useEffect(() => ensureBlockGenres(), []);
  return useSyncExternalStore(subscribeGenres, () => genresState);
}
