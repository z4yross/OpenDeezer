/**
 * Remote player: while another device of the owner's holds the group's one
 * session (Connect, state/oneplayer.ts), the player store shows that device's
 * player and every control acts on it. There is no second player on screen:
 * the now-playing view, the mini bar, the seek bar, the volume and the queue
 * are the session's, wherever it plays.
 *
 * While the holder plays, a new start (a track, an album, Flow) goes to it:
 * the group's music stays where it is and gets the new queue. While nothing
 * plays, play and a new start happen here: "play" brings the session over
 * (a hand-over), a new start begins here, and this device holds the session
 * from then on; the other device stays stopped.
 *
 * The device's player arrives with the Connect status (pushed by the
 * engine). Controls show their effect at once and hold it until the device
 * reports it (or a short while passes, or the command fails: then the
 * device's own report wins again). Commands go out one at a time per device,
 * in order; a burst of seeks or volume changes collapses into the last one.
 * A toggle is sent as the state wanted ("pause" or "resume"), so a press
 * repeated before the answer does not undo itself.
 */
import { api } from '../api/client';
import { isMock } from '../api/config';
import { connectApi, connectError } from '../api/connect';
import type { ConnectCommand, ConnectDevice, ConnectState } from '../api/connect';
import type { Anchor } from '../api/reduce';
import { nextAnchor, positionAt, viewOf } from '../api/reduce';
import type { ApiPlayerState, PlayRequest } from '../api/types';
import { getTrack } from '../data/catalog';
import { toTrack, toTracks, wireTrack } from '../data/map';
import { claimHere, connect, controlledDevice, getConnect, sendCommand, subscribeConnect } from './connect';
import { startsHere } from './oneplayer';
import { notify } from './notice';
import { getOutputMode } from './output';
import { setEngineMuted } from './playerLive';
import { refreshLocal } from './playerLocal';
import type { PlaybackActions } from './playerLocal';
import { moveItem, movedIndex } from './reorder';
import type { PlayerState, PlayRef } from './store';
import { setRemoteShown, shuffled, store } from './store';

/** How long a control's effect is shown before the device's own report wins anyway. */
const HOLD_MS = 4000;
/** A dragged slider sends at most one command per this many ms. */
const SLIDER_SEND_MS = 120;

/** The device the store shows; "" when it shows this one. */
let active = '';
/** What the store showed before: put back when control comes home. */
let saved: Partial<PlayerState> | null = null;
let anchor: Anchor | null = null;
let queueKey = '';
let queueIds: string[] = [];
let queueIndex = -1;
let queueEndless = false;

interface Hold<T> {
  value: T;
  until: number;
}
let holdPlaying: Hold<boolean> | null = null;
let holdTrack: Hold<string> | null = null;
let holdVolume: Hold<number> | null = null;
let holdSeek: Hold<number> | null = null;
let holdShuffle: Hold<boolean> | null = null;
let holdRepeat: Hold<ConnectState['repeat']> | null = null;

const now = () => performance.now();
const hold = <T>(value: T, ms = HOLD_MS): Hold<T> => ({ value, until: now() + ms });

/** Whether the store shows another device. */
export const remoteActive = (): boolean => active !== '';

/** This device's own player (the engine's, or this browser's): set by state/player.ts. */
let localBackend: (() => PlaybackActions) | null = null;
export function setLocalBackend(get: () => PlaybackActions): void {
  localBackend = get;
}

/**
 * A start that happens here rather than on the followed device: take the
 * session (the store shows this device's player again) and run it on this
 * device's own player. Reports false when the start belongs to the followed device.
 */
function startHere(run: (local: PlaybackActions) => void): boolean {
  if (!localBackend || !startsHere(controlledDevice())) return false;
  claimHere();
  run(localBackend());
  return true;
}

/** Play from here while nothing plays: the session comes over from its holder, at its position. */
function playHere(): void {
  const device = controlledDevice();
  const self = getConnect().status?.devices.find((d) => d.self);
  if (!device || !self || isMock) {
    startHere((local) => local.toggle());
    return;
  }
  if (device.online === false) {
    // Out of reach: what this device has plays (the engine tries the hand-over itself first).
    startHere((local) => local.toggle());
    return;
  }
  void connect.transfer(device.id, self.id);
}

/* ---------- following the controlled device ---------- */

const SAVED_KEYS: (keyof PlayerState)[] = [
  'queue', 'index', 'currentId', 'source', 'endless', 'status', 'playing', 'position', 'duration', 'volume', 'shuffle', 'repeat', 'repeatMode', 'format', 'error',
];

function enter(device: ConnectDevice): void {
  const current = store.get();
  saved = Object.fromEntries(SAVED_KEYS.map((k) => [k, current[k]])) as Partial<PlayerState>;
  active = device.id;
  anchor = null;
  queueKey = '';
  queueIds = [];
  queueIndex = -1;
  queueEndless = false;
  holdPlaying = holdTrack = holdVolume = holdSeek = holdShuffle = holdRepeat = null;
  setRemoteShown(true);
  if (!isMock) setEngineMuted(true);
  store.set({ source: '' });
  mirror(device);
}

function leave(): void {
  active = '';
  jobs = [];
  setRemoteShown(false);
  if (saved) store.set(saved);
  saved = null;
  if (isMock) return;
  // The browser player keeps the engine muted while it plays here; it shows itself again.
  if (getOutputMode() === 'local') refreshLocal();
  else setEngineMuted(false);
}

function sync(): void {
  const device = controlledDevice();
  if (active && (!device || device.id !== active)) leave();
  if (device && !active) enter(device);
  else if (device) mirror(device);
}

let following = false;

/** Start following the device this window controls. Idempotent. */
export function followControlled(): void {
  if (following || typeof window === 'undefined') return;
  following = true;
  subscribeConnect(sync);
  sync();
}

/** The device's report as the engine's own player state, for the shared mapping. */
function asEngineState(st: ConnectState): ApiPlayerState {
  return {
    state: st.status,
    positionMs: st.positionMs,
    durationMs: st.durationMs,
    volume: st.volume,
    format: '',
    formatLabel: st.formatLabel ?? '',
    isPreview: false,
    repeat: st.repeat,
    shuffle: st.shuffle,
    track: st.track ?? null,
    kind: st.kind ?? '',
    queueIndex: st.queueIndex,
    queueLength: st.queueLength,
    queueVersion: st.queueVersion ?? 0,
    sleep: { active: false, endOfTrack: false, remainingMs: 0 },
    error: '',
  };
}

/** Where the device's queue comes from, in the words of the screens ("" when it is a plain list). */
function sourceLabel(kind: string | undefined): string {
  if (kind === 'flow') return 'Flow';
  if (kind === 'mix_track' || kind === 'mix_artist') return 'Mix';
  return '';
}

/** A hold that the report agrees with, or that is over, is let go. */
function settle<T>(h: Hold<T> | null, reported: T, at: number): Hold<T> | null {
  if (!h) return null;
  return h.value === reported || at >= h.until ? null : h;
}

function mirror(device: ConnectDevice): void {
  const st = device.state;
  const at = now();
  if (!st || !st.track || st.status === 'stopped') {
    anchor = null;
    store.set({
      currentId: '', status: st?.status ?? 'stopped', playing: false, position: 0, duration: 0,
      queue: queueIds, index: queueIndex, error: '', format: '',
      ...(st ? { volume: holdVolume?.value ?? st.volume, shuffle: st.shuffle } : {}),
    });
    loadQueueSoon(st);
    return;
  }
  const engine = asEngineState(st);
  if (st.track) toTrack(st.track, st.kind === 'episode' ? 'episode' : 'track');
  const view = viewOf(engine);

  const reportedPlaying = st.status === 'playing' || st.status === 'loading';
  holdPlaying = settle(holdPlaying, reportedPlaying, at);
  holdTrack = settle(holdTrack, view.currentId, at);
  holdVolume = holdVolume && at >= holdVolume.until ? null : holdVolume;
  holdShuffle = settle(holdShuffle, st.shuffle, at);
  holdRepeat = settle(holdRepeat, st.repeat, at);
  if (holdSeek && at >= holdSeek.until) holdSeek = null;

  if (holdTrack) return; // the device has not reached the track asked for yet: keep showing it
  if (holdSeek && anchor && anchor.trackId === view.currentId) {
    anchor = { ...anchor, playing: holdPlaying?.value ?? reportedPlaying, durationMs: view.duration * 1000 };
  } else {
    anchor = nextAnchor(anchor, engine, at);
    if (holdPlaying) anchor = { ...anchor, positionMs: positionAt(anchor, at), at, playing: holdPlaying.value };
  }
  const repeatMode = holdRepeat ? holdRepeat.value : view.repeatMode;
  const playing = holdPlaying ? holdPlaying.value : view.playing;
  const patch: Partial<PlayerState> = {
    ...view,
    sleep: undefined,
    source: sourceLabel(st.sourceKind),
    status: holdPlaying ? (playing ? 'playing' : 'paused') : view.status,
    playing,
    volume: holdVolume ? holdVolume.value : view.volume,
    shuffle: holdShuffle ? holdShuffle.value : view.shuffle,
    repeatMode,
    repeat: repeatMode !== 'off',
    position: positionAt(anchor, at) / 1000,
  };
  // Until the queue is read, the playing track stands for it.
  if (queueIds.length === 0) {
    patch.queue = [view.currentId];
    patch.index = 0;
  } else {
    patch.queue = queueIds;
    patch.index = Math.min(st.queueIndex, queueIds.length - 1);
    patch.endless = queueEndless;
  }
  store.set(patch);
  loadQueueSoon(st);
}

/* ---------- the device's queue ---------- */

let queueTimer = 0;

function loadQueueSoon(st: ConnectState | null | undefined): void {
  const key = st ? `${st.queueVersion ?? ''}:${st.queueIndex}:${st.queueLength}` : '';
  if (key === queueKey) return;
  queueKey = key;
  window.clearTimeout(queueTimer);
  queueTimer = window.setTimeout(() => void loadQueue(), 150);
}

async function loadQueue(): Promise<void> {
  const device = active;
  if (!device) return;
  if (isMock) {
    const id = store.get().currentId;
    queueIds = id ? [id] : [];
    queueIndex = id ? 0 : -1;
    return;
  }
  try {
    const q = await connectApi.queue(device);
    if (device !== active) return;
    queueIds = toTracks(q.tracks ?? []).map((t) => t.id);
    queueIndex = q.index;
    queueEndless = q.source?.endless === true;
    store.set({ queue: queueIds, index: queueIds.length ? Math.min(q.index, queueIds.length - 1) : -1, endless: queueEndless });
  } catch {
    // The device answers its state but not its queue for now: the playing track stands for it.
  }
}

/* ---------- commands, one at a time ---------- */

interface Job {
  device: string;
  name: ConnectCommand;
  args?: Record<string, unknown>;
  /** A later job with the same key replaces this one while it waits. */
  key?: string;
  /** Called when the device refused it or could not be reached. */
  undo?: () => void;
  then?: () => void;
}

let jobs: Job[] = [];
let pumping = false;

function send(job: Omit<Job, 'device'>): void {
  if (!active) return;
  const full: Job = { ...job, device: active };
  if (job.key) {
    const at = jobs.findIndex((j) => j.key === job.key && j.device === full.device);
    if (at >= 0) {
      jobs[at] = full;
      return;
    }
  }
  jobs.push(full);
  void pump();
}

async function pump(): Promise<void> {
  if (pumping) return;
  pumping = true;
  try {
    while (jobs.length > 0) {
      const job = jobs.shift()!;
      try {
        await sendCommand(job.device, job.name, job.args);
        job.then?.();
      } catch (error) {
        job.undo?.();
        if (job.device === active) {
          notify(connectError(error));
          const device = controlledDevice();
          if (device) mirror(device);
        }
      }
    }
  } finally {
    pumping = false;
  }
}

/** Collapse a burst of calls into the last one, at most one per `ms`. */
function throttleLast<T>(ms: number, run: (value: T) => void): (value: T) => void {
  let timer = 0;
  let latest: T;
  return (value) => {
    latest = value;
    if (timer) return;
    timer = window.setTimeout(() => {
      timer = 0;
      run(latest);
    }, ms);
  };
}

const sendSeek = throttleLast<number>(SLIDER_SEND_MS, (positionMs) =>
  send({ name: 'seek', args: { positionMs }, key: 'seek', undo: () => (holdSeek = null) }),
);
const sendVolume = throttleLast<number>(SLIDER_SEND_MS, (volume) =>
  send({ name: 'volume', args: { volume }, key: 'volume', undo: () => (holdVolume = null) }),
);

function startOn(body: PlayRequest, label: string): void {
  store.set({ source: label });
  send({ name: 'play', args: body as Record<string, unknown> });
}

/** Show another track at once, until the device reports it. */
function showTrack(index: number): void {
  const { queue } = store.get();
  const id = queue[index];
  if (!id) return;
  holdTrack = hold(id);
  const duration = getTrack(id).duration;
  anchor = { trackId: id, positionMs: 0, at: now(), playing: true, durationMs: duration * 1000 };
  store.set({ index, currentId: id, position: 0, duration, playing: true, status: 'loading' });
}

const letGo = () => {
  holdTrack = null;
  const device = controlledDevice();
  if (device) mirror(device);
};

/**
 * A versions preference names another recording of the song the controlled
 * device plays: it takes the playing row, through the commands every device
 * knows (add it after the playing row, jump to it, take the old row out;
 * paused again when it was paused). Each step waits for the one before. False
 * when no device is controlled, its queue is not known, or it plays
 * something else by now.
 */
export function replaceRemoteCurrent(from: string, to: string): boolean {
  const { index, currentId, playing } = store.get();
  if (!active || !to || to === from || currentId !== from || index < 0 || queueIds[index] !== from) return false;
  const reload = () => void loadQueue();
  send({
    name: 'queue_add',
    args: { trackId: to, next: true },
    undo: reload,
    then: () =>
      send({
        name: 'queue_jump',
        args: { index: index + 1 },
        undo: reload,
        then: () =>
          send({
            name: 'queue_remove',
            args: { index },
            then: () => {
              if (!playing) send({ name: 'pause' });
              reload();
            },
            undo: reload,
          }),
      }),
  });
  return true;
}

export const remotePlayer: PlaybackActions = {
  tickMs: 250,

  toggle(): void {
    const state = store.get();
    if (!state.currentId) return remotePlayer.play({ kind: 'flow', id: '', label: 'Flow' });
    // Nothing plays: play here, with the session.
    if (startsHere(controlledDevice())) return playHere();
    const playing = !state.playing;
    const at = now();
    holdPlaying = hold(playing);
    if (anchor) anchor = { ...anchor, positionMs: positionAt(anchor, at), at, playing };
    store.set({ playing, status: playing ? 'playing' : 'paused' });
    send({
      name: playing ? 'resume' : 'pause',
      key: 'play',
      undo: () => (holdPlaying = null),
    });
  },

  next(): void {
    const { index, queue } = store.get();
    if (index + 1 < queue.length) showTrack(index + 1);
    send({ name: 'next', undo: letGo });
  },

  prev(): void {
    const { index, position } = store.get();
    // A late "previous" restarts the track, as on the device itself.
    if (position <= 3 && index > 0) showTrack(index - 1);
    else if (anchor) {
      anchor = { ...anchor, positionMs: 0, at: now() };
      store.set({ position: 0 });
    }
    send({ name: 'prev', undo: letGo });
  },

  seek(seconds: number): void {
    const state = store.get();
    if (!state.currentId) return;
    const limit = state.duration || getTrack(state.currentId).duration;
    const position = Math.min(Math.max(0, seconds), limit > 0 ? limit : seconds);
    const at = now();
    anchor = { trackId: state.currentId, positionMs: position * 1000, at, playing: state.playing, durationMs: limit * 1000 };
    holdSeek = hold(position, 1500);
    store.set({ position });
    sendSeek(Math.round(position * 1000));
  },

  tick(): void {
    if (!anchor) return;
    store.set({ position: Math.round((positionAt(anchor, now()) / 1000) * 4) / 4 });
  },

  playQueue(ids: string[], startIndex = 0, source = ''): void {
    if (ids.length === 0) return;
    if (startHere((local) => local.playQueue(ids, startIndex, source))) return;
    startOn({ tracks: ids.map(wireTrack), index: Math.min(startIndex, ids.length - 1) }, source);
  },

  playTrack(id: string): void {
    const state = store.get();
    const at = state.queue.indexOf(id);
    if (at >= 0 && at === state.index && id === state.currentId) {
      if (!state.playing) remotePlayer.toggle();
      return;
    }
    if (at >= 0 && queueIds.length > 0) {
      // A row of the session's queue: the session moves on where it is, its queue kept.
      showTrack(at);
      send({ name: 'queue_jump', args: { index: at }, undo: letGo });
      return;
    }
    // Nothing plays: a track picked here starts here (a new queue for the group).
    if (startHere((local) => local.playTrack(id))) return;
    send({ name: 'play', args: { tracks: [wireTrack(id)], index: 0 } });
  },

  play(ref: PlayRef): void {
    if (startHere((local) => local.play(ref))) return;
    switch (ref.kind) {
      case 'flow':
      case 'station':
        return startOn({ flow: true }, ref.label);
      case 'album':
        return startOn({ albumId: ref.id, index: ref.index ?? 0 }, ref.label);
      case 'playlist':
        return startOn({ playlistId: ref.id, index: ref.index ?? 0 }, ref.label);
      case 'artistMix':
        return startOn({ mixArtistId: ref.id }, ref.label);
      case 'trackMix':
        return startOn({ mixTrackId: ref.id }, ref.label);
      case 'episode':
        return startOn({ episodeId: ref.id, durationMs: ref.durationMs ?? 0 }, ref.label);
      case 'artist':
        api
          .artistTop(ref.id)
          .then((tracks) => {
            const ids = toTracks(tracks).map((t) => t.id);
            if (ids.length === 0) return notify('Nothing to play for this artist.');
            remotePlayer.playQueue(ref.shuffle ? shuffled(ids) : ids, 0, ref.label);
          })
          .catch(() => notify('That did not work.'));
    }
  },

  clearUpNext(): void {
    const { queue, index } = store.get();
    if (index < 0 || queueIds.length === 0) return;
    send({ name: 'queue_set', args: { tracks: queue.slice(0, index + 1).map(wireTrack), index }, then: () => void loadQueue() });
  },

  moveQueue(from: number, to: number): void {
    const { queue, index } = store.get();
    if (from === to || from < 0 || to < 0 || from >= queue.length || to >= queue.length || queueIds.length === 0) return;
    queueIds = moveItem(queue, from, to);
    store.set({ queue: queueIds, index: movedIndex(index, from, to) });
    const reload = () => void loadQueue();
    send({ name: 'queue_move', args: { from, to }, then: reload, undo: reload });
  },

  loadMore(): Promise<boolean> {
    if (!store.get().endless || !active) return Promise.resolve(false);
    const device = active;
    return sendCommand(device, 'queue_more').then(
      async () => {
        const before = queueIds.length;
        await loadQueue();
        return queueIds.length > before;
      },
      () => false,
    );
  },

  setVolume(volume: number): void {
    const value = Math.min(1, Math.max(0, volume));
    holdVolume = hold(value, 1500);
    store.set({ volume: value });
    sendVolume(value);
  },

  toggleShuffle(): void {
    const on = !store.get().shuffle;
    holdShuffle = hold(on);
    store.set({ shuffle: on });
    send({ name: 'shuffle', args: { on }, key: 'shuffle', undo: () => (holdShuffle = null) });
  },

  toggleRepeat(): void {
    const mode = store.get().repeatMode === 'off' ? 'one' : 'off';
    holdRepeat = hold(mode);
    store.set({ repeat: mode !== 'off', repeatMode: mode });
    send({ name: 'repeat', args: { mode }, key: 'repeat', undo: () => (holdRepeat = null) });
  },
};
