/**
 * Demo player. No audio and no engine: "playing" only advances a position
 * counter over the synthetic data. Used when the app runs with `?mock=1`.
 */
import { getTrack, putAlbum, putArtist, putPlaylist, putTrack } from '../data/catalog';
import {
  albums,
  artists,
  eqBands,
  eqPresets,
  flowQueue,
  initialKept,
  initialPosition,
  outputs,
  playlists,
  podcastEpisodes,
  podcastPositions,
  sleepTimer,
  stations,
  streamFormat,
  tracks,
} from '../data/mock';
import { isListened } from '../data/format';
import { oldestFirst, stepIndex } from '../data/nextUp';
import type { QueueRow, StepTo } from './videoSwitch';
import { mockDelay } from '../api/config';
import { demoBlocks } from './blocklist';
import type { PlayerActions, PlayerState } from './store';
import { moveItem, movedIndex } from './reorder';
import { shuffled, store } from './store';

/** Tracks one `loadMore` adds, and how many may be waiting before it adds none. */
const MORE_BATCH = 8;
const MORE_MAX_AHEAD = 300;

function set(patch: Partial<PlayerState>): void {
  const next = { ...store.get(), ...patch };
  store.set({ ...patch, currentId: next.queue[next.index] ?? '' });
}

function goTo(index: number): void {
  set({ index, position: 0 });
}

const eqOf = (presetId: string, enabled: boolean): PlayerState['eq'] => {
  const preset = eqPresets.find((p) => p.id === presetId) ?? eqPresets[0];
  const gains = enabled ? preset.gains : preset.gains.map(() => 0);
  return {
    presets: eqPresets.map(({ id, name }) => ({ id, name })),
    presetId: preset.id,
    bands: eqBands,
    gains,
    preampDb: -Math.max(0, ...gains) / 3,
    enabled,
  };
};

const sleepText = (minutes: number): string =>
  minutes <= 0 ? 'Off' : minutes % 60 === 0 ? `${minutes / 60} h` : `${minutes} min`;

/** Fill the catalog and the store with the demo data. Call once, before the first render. */
export function startMockPlayer(): void {
  artists.forEach(putArtist);
  albums.forEach(putAlbum);
  tracks.forEach(putTrack);
  playlists.forEach(putPlaylist);
  set({
    // With `?mockDelay` the queue starts with the playing track alone and fills up late, as an engine's Flow does.
    queue: mockDelay > 0 ? flowQueue.slice(0, 1) : flowQueue,
    index: 0,
    source: 'Flow',
    endless: true,
    status: 'playing',
    playing: true,
    position: initialPosition,
    kept: new Set(initialKept),
    volume: 0.7,
    outputs,
    outputId: outputs[0].id,
    eq: eqOf('warm', true),
    format: streamFormat,
    sleep: sleepTimer,
    settings: { quality: 2, qualities: [1, 2], gapless: true, replayGain: false, crossfade: 4, crossfadeMax: 10, downloadDir: 'D:\\Music\\OpenDeezer', lyricsFallback: true, automix: false, automixAvailable: true },
  });
}

/** The demo show of an episode, oldest first (just the episode when it has no show). */
function showQueue(episodeId: string): string[] {
  const showId = podcastEpisodes.find((e) => e.id === episodeId)?.showId;
  return showId ? oldestFirst(podcastEpisodes.filter((e) => e.showId === showId)).map((e) => e.id) : [episodeId];
}

/**
 * The demo's side of an episode that plays as its video: its show becomes
 * the queue, on it, and nothing plays (the video shows itself).
 */
export function mockQueueEpisode(episodeId: string): void {
  const { queue, index } = store.get();
  if (queue[index] === episodeId) return;
  const ids = showQueue(episodeId);
  store.set({ queue: ids, index: Math.max(0, ids.indexOf(episodeId)), endless: false });
}

/** The demo's POST /api/queue/step: the cursor moves, nothing plays. The row it lands on, or null. */
export function mockQueueStep(to: StepTo): QueueRow | null {
  const { queue, index } = store.get();
  const heard = queue.map((id) => {
    const at = podcastPositions[id];
    return !!at && (at.played || isListened(getTrack(id).duration * 1000, at.positionMs));
  });
  const next = stepIndex(heard, index, to);
  if (next < 0) return null;
  store.set({ index: next });
  const track = getTrack(queue[next]);
  return { id: track.id, episode: track.kind === 'episode', label: track.artistName, durationMs: track.duration * 1000 };
}

export const mockPlayer: PlayerActions = {
  tickMs: 1000,

  toggle(): void {
    const playing = !store.get().playing;
    set({ playing, status: playing ? 'playing' : 'paused' });
  },

  next(): void {
    const { queue, index, shuffle } = store.get();
    if (queue.length < 2) return goTo(index);
    if (shuffle) {
      let pick = index;
      while (pick === index) pick = Math.floor(Math.random() * queue.length);
      return goTo(pick);
    }
    goTo((index + 1) % queue.length);
  },

  prev(): void {
    const state = store.get();
    // Like most players: a late "previous" restarts the track.
    if (state.position > 5 || state.index === 0) return set({ position: 0 });
    goTo(state.index - 1);
  },

  seek(seconds: number): void {
    const state = store.get();
    const { duration } = getTrack(state.queue[state.index]);
    set({ position: Math.min(Math.max(0, seconds), duration) });
  },

  tick(): void {
    const state = store.get();
    if (!state.playing) return;
    const { duration } = getTrack(state.queue[state.index]);
    if (state.position + 1 >= duration) {
      if (state.repeat) set({ position: 0 });
      else mockPlayer.next();
      return;
    }
    set({ position: state.position + 1 });
  },

  playQueue(ids: string[], startIndex = 0, source = 'Flow'): void {
    if (ids.length === 0) return;
    set({ queue: ids, index: Math.min(startIndex, ids.length - 1), source, endless: false, position: 0, playing: true, status: 'playing' });
  },

  playTrack(id: string): void {
    const state = store.get();
    const at = state.queue.indexOf(id);
    if (at === state.index) return set({ playing: true, status: 'playing' });
    if (at >= 0) return set({ index: at, position: 0, playing: true, status: 'playing' });
    const queue = [...state.queue];
    queue.splice(state.index + 1, 0, id);
    set({ queue, index: state.index + 1, position: 0, playing: true, status: 'playing' });
  },

  play(ref): void {
    const byArtist = () => tracks.filter((t) => t.artistId === ref.id).map((t) => t.id);
    let ids: string[] = [];
    if (ref.kind === 'flow' || ref.kind === 'mix') ids = flowQueue;
    else if (ref.kind === 'station') ids = stations.find((s) => s.id === ref.id)?.trackIds ?? playlists.find((p) => p.id === ref.id)?.trackIds ?? [];
    else if (ref.kind === 'album') ids = albums.find((a) => a.id === ref.id)?.trackIds ?? [];
    else if (ref.kind === 'playlist') ids = playlists.find((p) => p.id === ref.id)?.trackIds ?? [];
    else if (ref.kind === 'artist') ids = ref.shuffle ? shuffled(byArtist()) : byArtist();
    else if (ref.kind === 'artistMix') ids = byArtist().reverse();
    else if (ref.kind === 'trackMix') ids = [ref.id, ...flowQueue.filter((id) => id !== ref.id)];
    let start = ref.index ?? 0;
    if (ref.kind === 'episode') {
      // Like the engine: the show becomes the queue, oldest first, on the episode played.
      ids = showQueue(ref.id);
      start = Math.max(0, ids.indexOf(ref.id));
    }
    mockPlayer.playQueue(ids, start, ref.label);
    if (ids.length > 0) set({ endless: ref.kind === 'flow' || ref.kind === 'station' || ref.kind === 'mix' || ref.kind === 'artistMix' || ref.kind === 'trackMix' });
  },

  clearUpNext(): void {
    const state = store.get();
    set({ queue: state.queue.slice(0, state.index + 1) });
  },

  moveQueue(from: number, to: number): void {
    const { queue, index } = store.get();
    if (from === to || from < 0 || to < 0 || from >= queue.length || to >= queue.length) return;
    set({ queue: moveItem(queue, from, to), index: movedIndex(index, from, to) });
  },

  /**
   * The demo's Flow goes on. Its catalog is small, so tracks come back: never
   * one of the last rows of the queue, and not beyond MORE_MAX_AHEAD waiting.
   */
  loadMore(): Promise<boolean> {
    return new Promise((done) => {
      window.setTimeout(() => {
        const state = store.get();
        if (!state.endless || state.queue.length - state.index - 1 >= MORE_MAX_AHEAD) return done(false);
        const recent = new Set(state.queue.slice(-2 * MORE_BATCH));
        const fresh = shuffled(tracks.filter((t) => t.kind !== 'episode' && !recent.has(t.id) && !demoBlocks(t.id)).map((t) => t.id)).slice(0, MORE_BATCH);
        if (fresh.length > 0) set({ queue: [...state.queue, ...fresh] });
        done(fresh.length > 0);
      }, mockDelay > 0 ? mockDelay : 500);
    });
  },

  toggleKeep(id: string = store.get().currentId): void {
    const kept = new Set(store.get().kept);
    if (!kept.delete(id)) kept.add(id);
    set({ kept });
  },

  setVolume(volume: number): void {
    set({ volume: Math.min(1, Math.max(0, volume)) });
  },

  setOutput(outputId: string): void {
    set({ outputId });
  },

  cycleOutput(): void {
    const at = outputs.findIndex((o) => o.id === store.get().outputId);
    set({ outputId: outputs[(at + 1) % outputs.length].id });
  },

  setEqPreset(presetId: string): void {
    set({ eq: eqOf(presetId, true) });
  },

  setEqEnabled(on: boolean): void {
    set({ eq: eqOf(store.get().eq.presetId, on) });
  },

  toggleShuffle(): void {
    set({ shuffle: !store.get().shuffle });
  },

  toggleRepeat(): void {
    const repeat = !store.get().repeat;
    set({ repeat, repeatMode: repeat ? 'one' : 'off' });
  },

  updateSettings(patch): void {
    set({ settings: { ...store.get().settings, ...patch } });
  },

  setSleep(minutes: number): void {
    set({ sleep: sleepText(minutes) });
  },
};
