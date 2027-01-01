/**
 * Engine player. The engine owns playback, the queue and auto-advance; this
 * module mirrors its state into the store and turns controls into API calls.
 * Between two engine reports the position runs on a local clock.
 */
import { ApiError, api, isAbort } from '../api/client';
import { connectError } from '../api/connect';
import type { Anchor } from '../api/reduce';
import { nextAnchor, positionAt, sleepLabel, viewOf } from '../api/reduce';
import { acceptQueue, acceptQueueAnswer, afterMore } from '../api/sse';
import type { ApiAccount, ApiDevices, ApiEq, ApiPlayerState, ApiQueue, ApiSettings, PlayRequest } from '../api/types';
import { getTrack } from '../data/catalog';
import { toTrack, toTracks, wireTrack } from '../data/map';
import type { EqState, OutputDevice, SoundSettings } from '../data/types';
import { noteBlocklistVersion } from './blocklistVersion';
import { mixes } from './mixes';
import { notify } from './notice';
import { isDevice } from './role';
import type { PlayerActions, PlayerState } from './store';
import { moveItem, movedIndex } from './reorder';
import { shuffled, store } from './store';

/** A dragged slider sends at most one request per this many ms. */
const SEEK_SEND_MS = 120;
const VOLUME_SEND_MS = 60;
/** After a local seek or volume change, engine reports are older than the control for a moment. */
const SEEK_HOLD_MS = 900;
const VOLUME_HOLD_MS = 900;

let anchor: Anchor | null = null;
let seekHeldUntil = 0;
let volumeHeldUntil = 0;

const now = () => performance.now();

/* ---------- engine to store ---------- */

/**
 * While this browser plays the audio itself (state/playerLocal.ts) the store
 * shows that player, not the engine's: engine reports are kept aside and
 * applied when the output goes back to the computer.
 */
let muted = false;
let heldState: ApiPlayerState | null = null;
let heldQueue: ApiQueue | null = null;
/** While muted: the engine's queue is shown anyway (an episode's video, see setEngineMuted). */
let queueLive = false;
/** Told about every report that is held back (state/videoPlayback.ts). */
let onHeld: ((state: ApiPlayerState) => void) | null = null;
export function onHeldState(listener: (state: ApiPlayerState) => void): void {
  onHeld = listener;
}

/**
 * Hold the engine's reports back (on) or apply them again. With `queueShown`
 * the engine's queue still shows while its state is held: an episode playing
 * as its video goes on through the show's queue the engine holds.
 */
export function setEngineMuted(on: boolean, queueShown = false): void {
  if (on) queueLive = queueShown;
  if (on === muted) return;
  muted = on;
  if (on) {
    if (queueLive && heldQueue) {
      const queue = heldQueue;
      heldQueue = null;
      commitQueue(queue);
    }
    return;
  }
  queueLive = false;
  const state = heldState;
  const queue = heldQueue;
  heldState = null;
  heldQueue = null;
  anchor = null;
  if (queue) commitQueue(queue);
  if (state) applyState(state);
  // What was held may be old (the stream reconnects on its own schedule): ask once.
  api.snapshot().then(
    (snapshot) => {
      if (muted) return;
      applyQueue(snapshot.queue, true);
      applyState(snapshot.state);
    },
    () => {},
  );
}

export function applyState(state: ApiPlayerState): void {
  noteBlocklistVersion(state.blocklistVersion);
  mixes.notePrivate(state.private);
  mixes.noteVersion(state.mixesVersion);
  if (state.track) toTrack(state.track, state.kind === 'episode' ? 'episode' : 'track');
  if (muted) {
    heldState = state;
    // The sleep timer is the computer's, whichever player the store shows.
    store.set({ sleep: sleepLabel(state.sleep) });
    onHeld?.(state);
    return;
  }
  const at = now();
  const view = viewOf(state);
  const held = at < seekHeldUntil && anchor !== null && anchor.trackId === view.currentId;
  if (held && anchor) anchor = { ...anchor, playing: state.state === 'playing', durationMs: view.duration * 1000 };
  else anchor = nextAnchor(anchor, state, at);

  const patch: Partial<PlayerState> = { ...view, position: positionAt(anchor, at) / 1000 };
  if (at < volumeHeldUntil) delete patch.volume;
  store.set(patch);
}

/** Version of the queue in the store, and how many engine reports have been applied. */
let queueVersion: number | null = null;
let queueReports = 0;

/**
 * A queue the engine reported (stream, poll, first snapshot). `fresh`: the
 * first one after a (re)connect, taken whatever its version.
 */
export function applyQueue(queue: ApiQueue, fresh = false): void {
  if (!acceptQueue(queueVersion, queue.version, fresh)) return;
  queueReports += 1;
  commitQueue(queue);
}

/** The queue a command answered with; `reportsAtSend` is `queueReports` when the command left. */
function applyQueueAnswer(queue: ApiQueue, reportsAtSend: number): void {
  if (acceptQueueAnswer(queueVersion, queue.version, queueReports !== reportsAtSend)) commitQueue(queue);
}

function commitQueue(queue: ApiQueue): void {
  queueVersion = queue.version;
  const ids = toTracks(queue.tracks ?? []).map((t) => t.id);
  if (muted && !queueLive) {
    heldQueue = queue;
    return;
  }
  const before = store.get().queue;
  const same = before.length === ids.length && before.every((id, i) => id === ids[i]);
  const mixId = queue.source?.kind === 'flow_lanes' ? (queue.source.id ?? '') : '';
  store.set({ queue: same ? before : ids, index: queue.index, endless: queue.source?.endless === true, mixId });
}

/** One request for more at a time: every caller gets the same answer. */
let moreInFlight: Promise<boolean> | null = null;

async function askMore(retried: boolean): Promise<boolean> {
  if (muted) return false;
  const sentAt = queueReports;
  let next: { grew: boolean; retryMs: number };
  try {
    const answer = await api.queueMore();
    applyQueueAnswer(answer.queue, sentAt);
    next = afterMore(answer, retried);
  } catch {
    // Quiet: nobody pressed anything. An engine without the route ends here too.
    return false;
  }
  if (next.retryMs <= 0) return next.grew;
  await new Promise((done) => window.setTimeout(done, next.retryMs));
  return askMore(true);
}

const prettyPreset = (id: string): string => {
  const text = id.replace(/-/g, ' ');
  return text.charAt(0).toUpperCase() + text.slice(1);
};

const bandLabel = (hz: number): string => (hz >= 1000 ? `${Math.round(hz / 100) / 10}k` : String(Math.round(hz)));

function eqOf(eq: ApiEq): EqState {
  const ids = eq.presets ?? [];
  // "custom" is what the engine reports after a manual band edit; it is not in its preset list.
  const presets = (ids.includes(eq.preset) || !eq.preset ? ids : [...ids, eq.preset]).map((id) => ({ id, name: prettyPreset(id) }));
  return {
    presets,
    presetId: eq.preset,
    bands: (eq.bands ?? []).map(bandLabel),
    gains: eq.gainsDb ?? [],
    preampDb: eq.preampDb,
    enabled: eq.enabled,
  };
}

function outputsOf(devices: ApiDevices): { outputs: OutputDevice[]; outputId: string } {
  const list = devices.devices ?? [];
  const outputs = list.map((d) => ({ id: d.id, name: d.name, short: d.name.replace(/\s*\(.*\)\s*$/, '') || d.name }));
  // "" is the system default: light the device the system would pick.
  const outputId = devices.current || list.find((d) => d.isDefault)?.id || '';
  return { outputs, outputId };
}

function settingsOf(settings: ApiSettings, previous: SoundSettings): SoundSettings {
  return {
    ...previous,
    quality: settings.quality,
    gapless: settings.gapless,
    replayGain: settings.replayGain,
    crossfade: Math.round(settings.crossfadeMs / 1000),
    crossfadeMax: 12,
    downloadDir: settings.downloadDir ?? '',
    lyricsFallback: settings.lyricsFallback ?? true,
    automix: settings.automix ?? false,
    automixAvailable: settings.automixAvailable ?? false,
  };
}

/** After a login: everything that belongs to the account and the audio device. */
export async function loadAccountData(account: ApiAccount | null): Promise<void> {
  const qualities = [0, ...(account?.canHq ? [1] : []), ...(account?.canHifi ? [2] : [])];
  store.set({ settings: { ...store.get().settings, qualities } });
  // The output devices and the equalizer are the computer's own: a joined device may not read them and does not ask.
  const mine = <T>(call: () => Promise<T>): Promise<T> => (isDevice() ? Promise.reject(new Error('not for devices')) : call());
  const [kept, devices, eq, settings] = await Promise.allSettled([api.likedIds(), mine(api.devices), mine(api.eq), api.settings()]);
  const patch: Partial<PlayerState> = {};
  if (kept.status === 'fulfilled') patch.kept = new Set(kept.value);
  if (devices.status === 'fulfilled') Object.assign(patch, outputsOf(devices.value));
  if (eq.status === 'fulfilled') patch.eq = eqOf(eq.value);
  if (settings.status === 'fulfilled') patch.settings = settingsOf(settings.value, store.get().settings);
  store.set(patch);
}

/** After a logout: nothing of the previous account stays on screen. */
export function clearAccountData(): void {
  store.set({ kept: new Set(), source: '' });
}

/* ---------- controls to engine ---------- */

function failed(error: unknown): void {
  if (isAbort(error)) return;
  // A lost session or a lost engine changes the whole screen; the session handles those.
  if (error instanceof ApiError && (error.unauthorized || error.unreachable)) return;
  // An addition sent on to the device that plays (Connect) that did not get there.
  if (error instanceof Error && error.message.startsWith('device_')) return notify(connectError(error));
  notify(error instanceof Error ? sentence(error.message) : 'That did not work.');
}

const sentence = (text: string): string => {
  const t = text.trim();
  if (!t) return 'That did not work.';
  const capital = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?]$/.test(capital) ? capital : `${capital}.`;
};

/** Run a player command and fold the state it answers with. */
function command(call: () => Promise<ApiPlayerState>): Promise<void> {
  return call().then(applyState, failed);
}

function queueCommand(call: () => Promise<ApiQueue>): Promise<void> {
  const sentAt = queueReports;
  return call().then((queue) => applyQueueAnswer(queue, sentAt), failed);
}

/**
 * Ask for a track as a listener (a joined device): it waits behind the tracks asked for before it, and plays at
 * once only when nothing is on. Resolves to the queue the engine answered with, or null when the request failed
 * (the failure is on screen by then).
 */
export function requestTrack(id: string): Promise<ApiQueue | null> {
  const sentAt = queueReports;
  return api.queueRequest([wireTrack(id)]).then(
    (queue) => {
      applyQueueAnswer(queue, sentAt);
      return queue;
    },
    (error: unknown) => {
      // `failed` leaves a lost engine to the session's screen; a device rides short outages out with the app on
      // screen, so the person who tapped is told that the song did not go through.
      if (error instanceof ApiError && error.unreachable) notify('No answer from the computer. Try again in a moment.');
      else failed(error);
      return null;
    },
  );
}

function start(body: PlayRequest, label: string): void {
  store.set({ source: label });
  command(() => api.play(body));
}

/** Collapse a burst of calls into the last one, at most one per `ms`. */
function throttleLast<T>(ms: number, send: (value: T) => void): (value: T) => void {
  let timer = 0;
  let latest: T;
  return (value) => {
    latest = value;
    if (timer) return;
    timer = window.setTimeout(() => {
      timer = 0;
      send(latest);
    }, ms);
  };
}

const sendSeek = throttleLast<number>(SEEK_SEND_MS, (positionMs) => {
  api.seek(positionMs).then((state) => {
    // Keep the hold: the answer can still carry the position from before the seek landed.
    applyState(state);
  }, failed);
});

const sendVolume = throttleLast<number>(VOLUME_SEND_MS, (volume) => {
  api.volume(volume).then(applyState, failed);
});

export const livePlayer: PlayerActions = {
  tickMs: 250,

  toggle(): void {
    const state = store.get();
    if (!state.currentId && state.queue.length === 0) return livePlayer.play({ kind: 'flow', id: '', label: 'Flow' });
    if ((state.status === 'stopped' || state.status === 'error') && state.queue.length > 0) {
      void queueCommand(() => api.queueJump(Math.max(0, state.index)));
      return;
    }
    // Show the change at once; the engine's answer confirms or corrects it.
    const playing = !state.playing;
    const at = now();
    if (anchor) anchor = { ...anchor, positionMs: positionAt(anchor, at), at, playing };
    store.set({ playing });
    command(() => api.command(playing ? 'resume' : 'pause'));
  },

  next(): Promise<void> {
    return command(() => api.command('next'));
  },

  prev(): Promise<void> {
    return command(() => api.command('prev'));
  },

  seek(seconds: number): void {
    const state = store.get();
    if (!state.currentId) return;
    const limit = state.duration || getTrack(state.currentId).duration;
    const position = Math.min(Math.max(0, seconds), limit > 0 ? limit : seconds);
    const at = now();
    anchor = { trackId: state.currentId, positionMs: position * 1000, at, playing: state.status === 'playing', durationMs: limit * 1000 };
    seekHeldUntil = at + SEEK_HOLD_MS;
    store.set({ position });
    sendSeek(Math.round(position * 1000));
  },

  tick(): void {
    if (!anchor) return;
    // Quarter-second steps: fine enough for lyrics, and the store does not churn in between.
    const position = Math.round((positionAt(anchor, now()) / 1000) * 4) / 4;
    store.set({ position });
  },

  playQueue(ids: string[], startIndex = 0, source = ''): void {
    if (ids.length === 0) return;
    start({ tracks: ids.map(wireTrack), index: Math.min(startIndex, ids.length - 1) }, source);
  },

  playTrack(id: string): void {
    const state = store.get();
    const at = state.queue.indexOf(id);
    if (at >= 0 && at === state.index && id === state.currentId && state.status !== 'stopped' && state.status !== 'error') {
      if (state.status === 'paused') command(() => api.command('resume'));
      return;
    }
    if (at >= 0) {
      void queueCommand(() => api.queueJump(at));
      return;
    }
    if (state.queue.length === 0 || state.index < 0) {
      command(() => api.play({ tracks: [wireTrack(id)], index: 0 }));
      return;
    }
    // Slot it in after the playing row, then go there.
    const target = state.index + 1;
    void queueCommand(() => api.queueAdd([wireTrack(id)], true).then(() => api.queueJump(target)));
  },

  play(ref): void {
    switch (ref.kind) {
      case 'flow':
      case 'station':
        // The engine has one Flow; moods do not exist there.
        return start({ flow: true }, ref.label);
      case 'album':
        return start({ albumId: ref.id, index: ref.index ?? 0 }, ref.label);
      case 'playlist':
        return start({ playlistId: ref.id, index: ref.index ?? 0 }, ref.label);
      case 'artistMix':
        return start({ mixArtistId: ref.id }, ref.label);
      case 'trackMix':
        return start({ mixTrackId: ref.id }, ref.label);
      case 'mix':
        return start({ mixId: ref.id }, ref.label);
      case 'episode':
        return start({ episodeId: ref.id, durationMs: ref.durationMs ?? 0 }, ref.label);
      case 'artist':
        api
          .artistTop(ref.id)
          .then((tracks) => {
            const ids = toTracks(tracks).map((t) => t.id);
            if (ids.length === 0) return notify('Nothing to play for this artist.');
            livePlayer.playQueue(ref.shuffle ? shuffled(ids) : ids, 0, ref.label);
          })
          .catch(failed);
    }
  },

  clearUpNext(): void {
    const { queue, index } = store.get();
    if (index < 0) return;
    void queueCommand(() => api.queueSet(queue.slice(0, index + 1).map(wireTrack), index));
  },

  moveQueue(from: number, to: number): void {
    const { queue, index } = store.get();
    if (from === to || from < 0 || to < 0 || from >= queue.length || to >= queue.length) return;
    // Show the new order at once; the engine's answer confirms it. A refused move puts its order back.
    store.set({ queue: moveItem(queue, from, to), index: movedIndex(index, from, to) });
    const sentAt = queueReports;
    api.queueMove(from, to).then(
      (answer) => applyQueueAnswer(answer, sentAt),
      (error: unknown) => {
        failed(error);
        api.queue().then((fresh) => applyQueueAnswer(fresh, sentAt), () => {});
      },
    );
  },

  loadMore(): Promise<boolean> {
    if (!store.get().endless) return Promise.resolve(false);
    moreInFlight ??= askMore(false).finally(() => {
      moreInFlight = null;
    });
    return moreInFlight;
  },

  toggleKeep(id: string = store.get().currentId): void {
    if (!id || getTrack(id).kind === 'episode') return;
    const flip = () => {
      const kept = new Set(store.get().kept);
      const liked = !kept.delete(id);
      if (liked) kept.add(id);
      store.set({ kept });
      return liked;
    };
    const liked = flip();
    api.setLiked(id, liked).catch((error: unknown) => {
      flip();
      failed(error);
    });
  },

  setVolume(volume: number): void {
    const value = Math.min(1, Math.max(0, volume));
    volumeHeldUntil = now() + VOLUME_HOLD_MS;
    store.set({ volume: value });
    sendVolume(value);
  },

  setOutput(outputId: string): void {
    const before = store.get().outputId;
    if (outputId === before) return;
    store.set({ outputId });
    api.patchSettings({ audioDevice: outputId }).catch((error: unknown) => {
      store.set({ outputId: before });
      failed(error);
    });
  },

  cycleOutput(): void {
    const { outputs, outputId } = store.get();
    if (outputs.length < 2) return;
    const at = outputs.findIndex((o) => o.id === outputId);
    livePlayer.setOutput(outputs[(at + 1) % outputs.length].id);
  },

  setEqPreset(presetId: string): void {
    api.patchEq({ preset: presetId, enabled: true }).then((eq) => store.set({ eq: eqOf(eq) }), failed);
  },

  setEqEnabled(on: boolean): void {
    api.patchEq({ enabled: on }).then((eq) => store.set({ eq: eqOf(eq) }), failed);
  },

  toggleShuffle(): void {
    const on = !store.get().shuffle;
    store.set({ shuffle: on });
    command(() => api.shuffle(on));
  },

  toggleRepeat(): void {
    // One control, as designed: off or "this track". "All" set elsewhere shows as on and turns off here.
    const mode = store.get().repeatMode === 'off' ? 'one' : 'off';
    store.set({ repeat: mode !== 'off', repeatMode: mode });
    command(() => api.repeat(mode));
  },

  updateSettings(patch): void {
    const before = store.get().settings;
    store.set({ settings: { ...before, ...patch } });
    const body: Partial<ApiSettings> = {};
    if (patch.quality !== undefined) body.quality = patch.quality;
    if (patch.gapless !== undefined) body.gapless = patch.gapless;
    if (patch.replayGain !== undefined) body.replayGain = patch.replayGain;
    if (patch.crossfade !== undefined) body.crossfadeMs = Math.round(patch.crossfade * 1000);
    if (patch.downloadDir !== undefined) body.downloadDir = patch.downloadDir;
    if (patch.lyricsFallback !== undefined) body.lyricsFallback = patch.lyricsFallback;
    if (patch.automix !== undefined) body.automix = patch.automix;
    sendSettings(body, before);
  },

  setSleep(minutes: number): void {
    command(() => (minutes > 0 ? api.sleep(minutes) : api.cancelSleep()));
  },
};

/** Settings patches merge while a slider moves, and go out as one request. */
let pendingSettings: Partial<ApiSettings> = {};
let settingsBefore: SoundSettings | null = null;
let settingsTimer = 0;

function sendSettings(body: Partial<ApiSettings>, before: SoundSettings): void {
  pendingSettings = { ...pendingSettings, ...body };
  settingsBefore ??= before;
  window.clearTimeout(settingsTimer);
  settingsTimer = window.setTimeout(() => {
    const patch = pendingSettings;
    const restore = settingsBefore;
    pendingSettings = {};
    settingsBefore = null;
    api.patchSettings(patch).then(
      (settings) => store.set({ settings: settingsOf(settings, store.get().settings) }),
      (error: unknown) => {
        if (restore) store.set({ settings: restore });
        failed(error);
      },
    );
  }, 200);
}
