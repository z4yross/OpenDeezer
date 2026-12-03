/**
 * Browser player: this browser plays the audio itself instead of driving the
 * computer's player. The state machine is state/localCore.ts; this module
 * gives it real audio elements and the engine API, mirrors it into the player
 * store, and keeps the lock screen informed (Media Session).
 *
 * The queue is a local copy. It starts as the engine's queue at the moment of
 * the switch and is not kept in sync with it afterwards: queue actions made
 * here act on the copy, and the computer's queue stays as it was.
 *
 * Signed stream URLs go to the audio elements and to the HEAD probe, and
 * nowhere else: never to the console, the store or storage.
 */
import { ApiError, api, isAbort } from '../api/client';
import { apiBase } from '../api/config';
import { getToken } from '../api/token';
import type { ApiTrack, RepeatMode } from '../api/types';
import { getTrack } from '../data/catalog';
import { toTracks, wireTrack } from '../data/map';
import { createLocalPlayer, localMessage, streamFormatLabel } from './localCore';
import type { LocalPlayer, LocalState } from './localCore';
import { notify } from './notice';
import { setOutputNote } from './output';
import { setEngineMuted } from './playerLive';
import type { PlayerActions, PlayRef } from './store';
import { isRemoteShown, shuffled, store } from './store';

const SAVED_KEY = 'opendeezer.local.queue';
/** A longer queue is not written to storage; it is taken from the engine again after a reload. */
const SAVED_MAX_TRACKS = 1000;
const SAVE_EVERY_S = 5;
/** `loadMore` adds nothing while this many tracks are waiting (the engine's own limit for its queue). */
const MORE_MAX_AHEAD = 300;

/** What the lock screen's skip buttons jump by when the system names no offset. */
const SKIP_S = 10;

let core: LocalPlayer | null = null;
/** True while the store shows this player. */
let active = false;
/** The queue came from Flow: more is fetched when it runs out. */
let flowSource = false;
let loads = 0;

export const deviceName = (): string => (getToken() !== '' ? 'this phone' : 'this browser');

/** A fifth of a second of silence, for `unlock` (see localCore.ts). */
function silentWav(): string {
  const samples = 1600;
  const bytes = new Uint8Array(44 + samples).fill(128, 44);
  const view = new DataView(bytes.buffer);
  const text = (at: number, value: string) => [...value].forEach((c, i) => view.setUint8(at + i, c.charCodeAt(0)));
  text(0, 'RIFF');
  view.setUint32(4, 36 + samples, true);
  text(8, 'WAVEfmt ');
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true);
  view.setUint16(22, 1, true);
  view.setUint32(24, 8000, true);
  view.setUint32(28, 8000, true);
  view.setUint16(32, 1, true);
  view.setUint16(34, 8, true);
  text(36, 'data');
  view.setUint32(40, samples, true);
  return `data:audio/wav;base64,${btoa(String.fromCharCode(...bytes))}`;
}

function ensure(): LocalPlayer {
  core ??= createLocalPlayer({
    createAudio: () => new Audio(),
    // `path` behind this page's own origin: same host as the page, so plain HTTP on the LAN is not mixed content.
    mint: async (trackId) => {
      const signed = await api.streamUrl(trackId);
      return { url: apiBase + signed.path, expiresAt: Date.parse(signed.expiresAt) };
    },
    probe: async (url) => {
      const answer = await fetch(url, { method: 'HEAD', cache: 'no-store' });
      const seconds = Number(answer.headers.get('Retry-After') ?? '');
      return {
        status: answer.status,
        retryAfter: Number.isFinite(seconds) && seconds > 0 ? seconds : 0,
        format: answer.headers.get('X-OpenDeezer-Format') ?? '',
        preview: answer.headers.get('X-OpenDeezer-Preview') === '1',
      };
    },
    now: () => Date.now(),
    setTimer: (run, ms) => window.setTimeout(run, ms),
    clearTimer: (handle) => window.clearTimeout(handle as number),
    random: Math.random,
    onChange: mirror,
    onSkip: (id) => notify(`"${getTrack(id).title}" cannot be streamed right now. Skipped.`),
    refill: async () => (flowSource ? toTracks(await api.flow()).map((t) => t.id) : []),
    silence: silentWav(),
  });
  return core;
}

/* ---------- core to store ---------- */

function mirror(s: LocalState): void {
  if (!active || isRemoteShown()) return;
  const wait = s.retryAt > 0 ? Math.max(1, (s.retryAt - Date.now()) / 1000) : 0;
  const message = localMessage(s.error, deviceName(), wait);
  store.set({
    queue: s.queue,
    index: s.index,
    currentId: s.queue[s.index] ?? '',
    endless: flowSource,
    status: s.status,
    playing: s.status === 'playing' || s.status === 'loading',
    position: s.position,
    duration: s.duration,
    volume: s.volume,
    shuffle: s.shuffle,
    repeatMode: s.repeatMode,
    repeat: s.repeatMode !== 'off',
    format: streamFormatLabel(s.format, s.preview),
    // The screens word this as a failure; a wait is not one.
    error: s.status === 'error' ? message : '',
  });
  setOutputNote(message);
  syncMedia(s);
  save(s);
}

/* ---------- lock screen and headset buttons ---------- */

let mediaTrack = '';
let mediaAt = 0;

function syncMedia(s: LocalState): void {
  const media = typeof navigator === 'undefined' ? undefined : navigator.mediaSession;
  if (!media) return;
  const id = s.queue[s.index] ?? '';
  try {
    if (id !== mediaTrack) {
      mediaTrack = id;
      const track = getTrack(id);
      media.metadata = id
        ? new MediaMetadata({
            title: track.title,
            artist: track.artistName,
            album: track.albumTitle,
            artwork: /^https?:/.test(track.cover) ? [{ src: track.cover }] : [],
          })
        : null;
    }
    media.playbackState = s.status === 'playing' || s.status === 'loading' ? 'playing' : id ? 'paused' : 'none';
    const at = Date.now();
    // Often enough for a scrubber that runs on its own clock, without a call per quarter second.
    if (s.duration > 0 && s.position <= s.duration && (s.status !== 'playing' || at - mediaAt > 1000)) {
      mediaAt = at;
      media.setPositionState({ duration: s.duration, position: s.position, playbackRate: 1 });
    }
  } catch {
    // A browser with half of the API: the page controls still work.
  }
}

function bindMedia(on: boolean): void {
  const media = typeof navigator === 'undefined' ? undefined : navigator.mediaSession;
  if (!media) return;
  const c = ensure();
  const handlers: [MediaSessionAction, MediaSessionActionHandler][] = [
    ['play', () => c.play()],
    ['pause', () => c.pause()],
    ['stop', () => c.pause()],
    ['previoustrack', () => c.prev()],
    ['nexttrack', () => c.next()],
    ['seekto', (d) => d.seekTime !== undefined && c.seek(d.seekTime)],
    ['seekbackward', (d) => c.seek(c.getState().position - (d.seekOffset ?? SKIP_S))],
    ['seekforward', (d) => c.seek(c.getState().position + (d.seekOffset ?? SKIP_S))],
  ];
  for (const [action, handler] of handlers) {
    try {
      media.setActionHandler(action, on ? handler : null);
    } catch {
      // An action this browser does not know.
    }
  }
  if (!on) {
    mediaTrack = '';
    try {
      media.metadata = null;
      media.playbackState = 'none';
    } catch {
      // Nothing to clear.
    }
  }
}

/* ---------- across reloads ---------- */

interface Saved {
  tracks: ApiTrack[];
  index: number;
  position: number;
  source: string;
  flow: boolean;
  shuffle: boolean;
  repeatMode: RepeatMode;
  volume: number;
}

let savedQueue: string[] | null = null;
let savedIndex = -2;
let savedStatus = '';
let savedPosition = 0;

function save(s: LocalState): void {
  const moved = Math.abs(s.position - savedPosition) >= SAVE_EVERY_S;
  if (s.queue === savedQueue && s.index === savedIndex && s.status === savedStatus && !moved) return;
  savedQueue = s.queue;
  savedIndex = s.index;
  savedStatus = s.status;
  savedPosition = s.position;
  try {
    if (s.queue.length === 0 || s.queue.length > SAVED_MAX_TRACKS) return window.localStorage.removeItem(SAVED_KEY);
    const saved: Saved = {
      tracks: s.queue.map(wireTrack),
      index: s.index,
      position: s.position,
      source: store.get().source,
      flow: flowSource,
      shuffle: s.shuffle,
      repeatMode: s.repeatMode,
      volume: s.volume,
    };
    window.localStorage.setItem(SAVED_KEY, JSON.stringify(saved));
  } catch {
    // Storage is blocked or full: a reload starts from the engine's queue.
  }
}

function readSaved(): Saved | null {
  try {
    const saved = JSON.parse(window.localStorage.getItem(SAVED_KEY) ?? 'null') as Partial<Saved> | null;
    if (!saved || !Array.isArray(saved.tracks) || saved.tracks.length === 0) return null;
    const tracks = saved.tracks.filter((t) => t && typeof t.id === 'string' && typeof t.name === 'string');
    if (tracks.length !== saved.tracks.length) return null;
    return {
      tracks,
      index: Number.isInteger(saved.index) ? (saved.index as number) : 0,
      position: Number(saved.position) > 0 ? Number(saved.position) : 0,
      source: typeof saved.source === 'string' ? saved.source : '',
      flow: saved.flow === true,
      shuffle: saved.shuffle === true,
      repeatMode: saved.repeatMode === 'all' || saved.repeatMode === 'one' ? saved.repeatMode : 'off',
      volume: Number(saved.volume) >= 0 && Number(saved.volume) <= 1 ? Number(saved.volume) : 1,
    };
  } catch {
    return null;
  }
}

/* ---------- switching ---------- */

/**
 * Make this browser the player.
 *
 * `byTap`: the listener just chose it. The engine's queue and position are
 * taken over, the computer is paused, and the music goes on here if it was
 * playing there. Otherwise (a reload of a page left in this mode) the queue
 * this browser had is put back, paused: a page cannot start sound by itself,
 * and the computer is left alone.
 */
export function enterLocal(byTap: boolean): void {
  const c = ensure();
  if (byTap) c.unlock();
  const engine = store.get();
  const saved = byTap ? null : readSaved();
  setEngineMuted(true);
  active = true;
  bindMedia(true);

  if (saved) {
    flowSource = saved.flow;
    store.set({ source: saved.source });
    const ids = toTracks(saved.tracks).map((t) => t.id);
    c.setQueue(ids, saved.index, { position: saved.position, play: false, shuffle: saved.shuffle, repeatMode: saved.repeatMode, volume: saved.volume });
    return;
  }

  // Episodes are not served as streams; one that is playing stays on the computer.
  const episode = getTrack(engine.currentId).kind === 'episode';
  const wasPlaying = engine.playing && !episode;
  flowSource = engine.source === 'Flow';
  if (byTap && wasPlaying) api.command('pause').catch(() => {});
  c.setQueue(engine.queue, Math.max(0, engine.index), {
    position: episode ? 0 : engine.position,
    play: byTap && wasPlaying,
    shuffle: engine.shuffle,
    repeatMode: engine.repeatMode,
    volume: c.getState().volume,
  });
}

/** Hand the store back to the engine's player. The computer's queue is as it was left. */
/** Show this player in the store again (another device was shown meanwhile). */
export function refreshLocal(): void {
  if (core && active) mirror(core.getState());
}

export function leaveLocal(): void {
  active = false;
  loads += 1;
  core?.release();
  bindMedia(false);
  setOutputNote('');
  savedQueue = null;
  try {
    window.localStorage.removeItem(SAVED_KEY);
  } catch {
    // Nothing to remove.
  }
  store.set({ error: '' });
  setEngineMuted(false);
}

/**
 * The "Not for me" list changed while this browser plays Flow: take the
 * tracks the engine calls blocked out of what is still to come and, with
 * `skip`, move on when the playing one is among them. A queue the listener
 * picked (an album, a playlist, the local copy of a mix) is left alone.
 */
export function pruneLocal(blocked: ReadonlySet<string>, skip: boolean): { skipped: boolean; removed: number } {
  if (!active || !flowSource || !core || blocked.size === 0) return { skipped: false, removed: 0 };
  const playing = core.getState().queue[core.getState().index] ?? '';
  const removed = core.dropUpcoming(blocked);
  const skipped = skip && blocked.has(playing);
  if (skipped) core.next();
  return { skipped, removed };
}

/**
 * A versions preference names another recording of the song this browser
 * plays: it takes the playing row (state/versions.ts). False when this
 * browser is not the player, or plays something else by now.
 */
export function replaceLocalCurrent(from: string, to: string): boolean {
  return active && core !== null && core.replaceCurrent(from, to);
}

/* ---------- controls ---------- */

function failed(error: unknown): void {
  if (isAbort(error)) return;
  // A lost session or a lost engine changes the whole screen; the session handles those.
  if (error instanceof ApiError && (error.unauthorized || error.unreachable)) return;
  notify('That could not be loaded.');
}

/** Read-only track lists: nothing here touches the computer's queue or player. */
function tracksOf(ref: PlayRef): Promise<ApiTrack[]> {
  switch (ref.kind) {
    case 'album':
      return api.albumTracks(ref.id);
    case 'playlist':
      return api.playlistTracks(ref.id);
    case 'artist':
      return api.artistTop(ref.id);
    case 'artistMix':
      return api.mixArtist(ref.id);
    case 'trackMix':
      return api.mixTrack(ref.id);
    default:
      // The engine has one Flow; moods do not exist there.
      return api.flow();
  }
}

/** The controls that mean "the player" (the rest, likes and the computer's sound settings, stay with the engine). */
export type PlaybackActions = Pick<
  PlayerActions,
  'tickMs' | 'toggle' | 'next' | 'prev' | 'seek' | 'tick' | 'playQueue' | 'playTrack' | 'play' | 'clearUpNext' | 'moveQueue' | 'loadMore' | 'setVolume' | 'toggleShuffle' | 'toggleRepeat'
>;

export const localPlayer: PlaybackActions = {
  tickMs: 250,

  toggle(): void {
    const c = ensure();
    c.unlock();
    if (c.getState().index < 0) return localPlayer.play({ kind: 'flow', id: '', label: 'Flow' });
    c.toggle();
  },

  next(): void | Promise<void> {
    const c = ensure();
    c.unlock();
    return c.next();
  },

  prev(): void {
    const c = ensure();
    c.unlock();
    c.prev();
  },

  seek(seconds: number): void {
    ensure().seek(seconds);
  },

  tick(): void {
    core?.tick();
  },

  playQueue(ids: string[], startIndex = 0, source = ''): void {
    if (ids.length === 0) return;
    const c = ensure();
    c.unlock();
    loads += 1;
    flowSource = false;
    store.set({ source });
    c.setQueue(ids, startIndex, { play: true });
  },

  playTrack(id: string): void {
    if (getTrack(id).kind === 'episode') return notify('Podcast episodes play on the computer only. Switch the output to hear this one.');
    const c = ensure();
    c.unlock();
    loads += 1;
    c.playTrack(id);
  },

  play(ref: PlayRef): void {
    if (ref.kind === 'episode') return notify('Podcast episodes play on the computer only. Switch the output to hear this one.');
    // A varied Flow interleaves its lanes in the engine: there is no list of it to play here.
    if (ref.kind === 'mix') return notify('Mixes play on the computer only. Switch the output to hear this one.');
    const c = ensure();
    c.unlock();
    const mine = (loads += 1);
    tracksOf(ref).then((tracks) => {
      if (mine !== loads || !active) return;
      const ids = toTracks(tracks).map((t) => t.id);
      if (ids.length === 0) return notify('Nothing to play there.');
      flowSource = ref.kind === 'flow' || ref.kind === 'station';
      store.set({ source: ref.label });
      c.setQueue(ref.shuffle ? shuffled(ids) : ids, ref.index ?? 0, { play: true });
    }, failed);
  },

  clearUpNext(): void {
    ensure().clearUpNext();
  },

  moveQueue(from: number, to: number): void {
    ensure().move(from, to);
  },

  /** Flow only: the local copy of a mix ends where it ends. Read-only for the computer's queue. */
  loadMore(): Promise<boolean> {
    if (!active || !flowSource || !core) return Promise.resolve(false);
    const s = core.getState();
    if (s.queue.length - s.index - 1 >= MORE_MAX_AHEAD) return Promise.resolve(false);
    return core.more().catch(() => false);
  },

  setVolume(volume: number): void {
    ensure().setVolume(volume);
  },

  toggleShuffle(): void {
    const c = ensure();
    c.setShuffle(!c.getState().shuffle);
  },

  toggleRepeat(): void {
    // One control, as on the engine player: off or "this track".
    const c = ensure();
    c.setRepeat(c.getState().repeatMode === 'off' ? 'one' : 'off');
  },
};
