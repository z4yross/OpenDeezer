/**
 * Playback in this browser: a queue of track ids played through two audio
 * elements (the playing one and the preloaded next one). No DOM and no API
 * here, only what is handed in, so it runs under `node --test` as it is.
 *
 * A track is played from a signed stream URL (docs/web-api.md, "Audio
 * stream"). Before an element gets a URL it is probed with a HEAD request,
 * because an audio element cannot tell why a URL failed: the probe's status
 * says "signed out", "wait" or "this track is unavailable". A probe of a track
 * the engine has not resolved yet costs one unit of the device's lookup
 * budget; the element's own requests are free after that.
 */
import type { PlaybackStatus, RepeatMode } from '../api/types';

/** The part of HTMLAudioElement this module uses. */
export interface AudioLike {
  src: string;
  currentTime: number;
  volume: number;
  preload: string;
  readonly duration: number;
  readonly ended: boolean;
  play(): Promise<void>;
  pause(): void;
  load(): void;
  removeAttribute(name: string): void;
  addEventListener(type: string, listener: () => void): void;
}

/**
 * Why playback is not running, "" when it is fine.
 * - signed_out:  the computer has no Deezer session
 * - session:     this device is not connected to the computer any more
 * - budget:      too many new tracks in a short time (429); waiting
 * - busy:        too many streams at once (503); waiting
 * - unavailable: tracks could not be streamed
 * - unreachable: the computer does not answer, or the stream keeps breaking
 * - blocked:     the browser refused to start sound without a tap
 */
export type LocalErrorKind = '' | 'signed_out' | 'session' | 'budget' | 'busy' | 'unavailable' | 'unreachable' | 'blocked';

export interface LocalState {
  queue: string[];
  /** -1 when the queue is empty. */
  index: number;
  status: PlaybackStatus;
  /** Seconds. */
  position: number;
  /** Seconds, 0 when unknown. */
  duration: number;
  volume: number;
  shuffle: boolean;
  repeatMode: RepeatMode;
  /** `X-OpenDeezer-Format` of the playing stream, "" when unknown. */
  format: string;
  preview: boolean;
  error: LocalErrorKind;
  /** Epoch ms at which a `budget` or `busy` wait ends; 0 otherwise. */
  retryAt: number;
}

export interface Minted {
  url: string;
  /** Epoch ms. */
  expiresAt: number;
}

export interface Probe {
  /** HTTP status of a HEAD on the URL; 0 when nothing answered. */
  status: number;
  /** Seconds, 0 when the answer had none. */
  retryAfter: number;
  format: string;
  preview: boolean;
}

export interface LocalDeps {
  createAudio(): AudioLike;
  /** Sign a URL for one track. Rejects with `{ status, message }` (an ApiError). */
  mint(trackId: string): Promise<Minted>;
  probe(url: string): Promise<Probe>;
  /** Epoch ms. */
  now(): number;
  setTimer(run: () => void, ms: number): unknown;
  clearTimer(handle: unknown): void;
  /** 0..1, for shuffle. */
  random(): number;
  onChange(state: LocalState): void;
  /** A track was passed over because it could not be streamed. */
  onSkip?(trackId: string): void;
  /** More track ids when the queue runs out (Flow). Absent or empty: playback stops at the end. */
  refill?(): Promise<string[]>;
  /** A short silent clip, played inside a tap so later starts are allowed (see `unlock`). */
  silence?: string;
}

/** A URL this close to its expiry is not handed to an element any more. */
export const URL_MARGIN_MS = 60_000;
/** The next track is fetched when the playing one has this many seconds left. */
export const PRELOAD_S = 20;
/** Tracks in a row that may fail before playback stops instead of moving on. */
export const MAX_SKIPS = 3;
/** Times a stream that broke is set up again without having played on in between. */
export const MAX_RECOVERIES = 2;
/** Times one track waits out a 429 or 503 before playback stops. */
export const MAX_WAITS = 3;
const MAX_WAIT_S = 30;
/** How long a preload's "unavailable" stands in for a probe of the same track. */
const DEAD_MS = 10_000;
/** "Previous" this far into a track restarts it. */
const RESTART_S = 3;

interface Slot {
  el: AudioLike;
  /** "" while the element holds nothing of ours. */
  trackId: string;
  /** Applied when the metadata is in. */
  seekTo: number;
  format: string;
  preview: boolean;
  unlocked: boolean;
}

export interface QueueOptions {
  position?: number;
  play: boolean;
  shuffle?: boolean;
  repeatMode?: RepeatMode;
  volume?: number;
}

/** "MP3 · 320 kbps" for the engine's `MP3_320`; other values are shown as they are. */
export function streamFormatLabel(format: string, preview: boolean): string {
  const known: Record<string, string> = { MP3_128: 'MP3 · 128 kbps', MP3_320: 'MP3 · 320 kbps', FLAC: 'FLAC · lossless' };
  const label = known[format] ?? format.replace(/_/g, ' ');
  return label && preview ? `${label} · preview` : label;
}

/**
 * What to tell the listener, in plain words. `device` is "this phone" or
 * "this browser"; `waitSeconds` is how long a `budget` or `busy` wait still lasts.
 */
export function localMessage(kind: LocalErrorKind, device: string, waitSeconds = 0): string {
  const soon = waitSeconds > 0 ? `in ${Math.ceil(waitSeconds)} s` : 'in a moment';
  switch (kind) {
    case '':
      return '';
    case 'signed_out':
      return `The computer is signed out of Deezer. Sign in there to play on ${device}.`;
    case 'session':
      return `${device.charAt(0).toUpperCase()}${device.slice(1)} is not connected to the computer any more.`;
    case 'budget':
      return `Too many new tracks in a short time. Playback continues ${soon}.`;
    case 'busy':
      return `The computer is sending too many streams at once. Trying again ${soon}.`;
    case 'unavailable':
      return 'These tracks cannot be streamed right now. Playback stopped.';
    case 'unreachable':
      return 'The connection to the computer was lost. Press play to try again.';
    case 'blocked':
      return `The browser did not let the music start. Press play on ${device}.`;
  }
}

const finite = (n: number): number => (Number.isFinite(n) && n > 0 ? n : 0);
const ok = (probe: Probe): boolean => probe.status >= 200 && probe.status < 300;

export function createLocalPlayer(deps: LocalDeps) {
  let state: LocalState = {
    queue: [],
    index: -1,
    status: 'stopped',
    position: 0,
    duration: 0,
    volume: 1,
    shuffle: false,
    repeatMode: 'off',
    format: '',
    preview: false,
    error: '',
    retryAt: 0,
  };

  /** Bumped whenever what should be playing changes; async work of an older value is dropped. */
  let gen = 0;
  /** The listener asked for sound (as opposed to: paused, stopped, failed). */
  let wantPlay = false;
  let timer: unknown = null;
  let failures = 0;
  let waits = 0;
  let recoveries = 0;
  let recoveredAt = 0;
  let recoveredId = '';
  const urls = new Map<string, Minted>();

  /** Shuffle: queue positions already played in this round, and the way back. */
  let played = new Set<number>();
  let back: number[] = [];
  /** The next queue position, once decided; null when it has to be worked out. */
  let planned: number | null = null;
  let preloading = '';
  let preloadFailed = '';
  /** The last track a preload found unavailable (the engine repeats that answer for 15 s). */
  let dead: { id: string; probe: Probe; at: number } | null = null;
  let refilling: Promise<void> | null = null;
  let refillDry = false;
  /** Counts the queues put in place: an answer to `refill` belongs to the queue it was asked for. */
  let queueEpoch = 0;

  const makeSlot = (): Slot => ({ el: deps.createAudio(), trackId: '', seekTo: 0, format: '', preview: false, unlocked: false });
  let cur = makeSlot();
  let pre = makeSlot();
  [cur, pre].forEach(bind);

  function set(patch: Partial<LocalState>): void {
    state = { ...state, ...patch };
    deps.onChange(state);
  }

  function clearSlot(slot: Slot): void {
    slot.trackId = '';
    slot.seekTo = 0;
    slot.format = '';
    slot.preview = false;
    try {
      slot.el.pause();
      // Not `src = ""`: that is an error event. This aborts the transfer and frees its stream slot.
      slot.el.removeAttribute('src');
      slot.el.load();
    } catch {
      // An element that never held anything.
    }
  }

  function stopTimer(): void {
    if (timer !== null) deps.clearTimer(timer);
    timer = null;
  }

  function bind(slot: Slot): void {
    // Events of the element that is not playing, or of the unlock clip, mean nothing here.
    const on = (type: string, run: () => void) =>
      slot.el.addEventListener(type, () => {
        if (slot === cur && slot.trackId) run();
      });
    on('playing', () => {
      failures = 0;
      set({ status: 'playing', error: '', retryAt: 0 });
    });
    on('pause', () => {
      // Paused from outside the app: a call coming in, headphones unplugged, the lock-screen button.
      if (slot.el.ended || !wantPlay || state.status !== 'playing') return;
      wantPlay = false;
      set({ status: 'paused' });
    });
    on('waiting', () => {
      if (wantPlay && state.status === 'playing') set({ status: 'loading' });
    });
    on('loadedmetadata', () => {
      if (slot.seekTo > 0) slot.el.currentTime = slot.seekTo;
      slot.seekTo = 0;
      set({ duration: finite(slot.el.duration) });
    });
    on('durationchange', () => set({ duration: finite(slot.el.duration) }));
    on('timeupdate', onTime);
    on('ended', finished);
    on('error', recover);
    slot.el.addEventListener('error', () => {
      if (slot !== pre || !slot.trackId) return;
      preloadFailed = slot.trackId;
      clearSlot(slot);
    });
  }

  /* ---------- order ---------- */

  function nextIndex(): number {
    if (planned !== null) return planned;
    const n = state.queue.length;
    const i = state.index;
    let out = -1;
    if (n === 0) out = -1;
    else if (!state.shuffle) out = i + 1 < n ? i + 1 : state.repeatMode === 'all' ? 0 : -1;
    else {
      const rest = (): number[] => state.queue.map((_, at) => at).filter((at) => at !== i && !played.has(at));
      let left = rest();
      if (left.length === 0 && state.repeatMode === 'all') {
        played = new Set([i]);
        left = n === 1 ? [0] : rest();
      }
      out = left.length > 0 ? left[Math.min(left.length - 1, Math.floor(deps.random() * left.length))] : -1;
    }
    planned = out;
    return out;
  }

  /** The plan for "next" is void: the queue, the order or the cursor changed. */
  function replan(): void {
    planned = null;
    preloadFailed = '';
    if (pre.trackId) clearSlot(pre);
  }

  /* ---------- loading ---------- */

  async function urlFor(id: string): Promise<Minted> {
    const known = urls.get(id);
    if (known && known.expiresAt - deps.now() > URL_MARGIN_MS) return known;
    const minted = await deps.mint(id);
    urls.set(id, minted);
    return minted;
  }

  async function probeOf(url: string): Promise<Probe> {
    try {
      return await deps.probe(url);
    } catch {
      return { status: 0, retryAfter: 0, format: '', preview: false };
    }
  }

  function playCur(my: number): void {
    wantPlay = true;
    cur.unlocked = true;
    cur.el.play().then(
      () => {},
      (error: unknown) => {
        if (my !== gen) return;
        const name = (error as { name?: unknown } | null)?.name;
        // Superseded by a pause or by another track.
        if (name === 'AbortError') return;
        if (name === 'NotAllowedError') {
          wantPlay = false;
          set({ status: 'paused', error: 'blocked' });
          return;
        }
        recover();
      },
    );
  }

  /** Move to a queue position. With `play` false nothing is fetched until the listener asks for sound. */
  function goTo(index: number, position: number, play: boolean, goingBack = false): void {
    gen += 1;
    stopTimer();
    waits = 0;
    const id = state.queue[index];
    if (index !== state.index && state.index >= 0 && !goingBack) back = [...back.slice(-199), state.index];
    played.add(index);
    const usePre = play && position === 0 && pre.trackId === id;
    planned = null;
    preloadFailed = '';
    wantPlay = play;
    if (usePre) {
      const old = cur;
      cur = pre;
      pre = old;
      clearSlot(pre);
      cur.el.volume = state.volume;
      set({ index, position: 0, duration: finite(cur.el.duration), status: 'loading', error: '', retryAt: 0, format: cur.format, preview: cur.preview });
      playCur(gen);
      return;
    }
    clearSlot(cur);
    if (pre.trackId) clearSlot(pre);
    set({ index, position, duration: 0, status: play ? 'loading' : 'paused', error: '', retryAt: 0, format: '', preview: false });
    if (play) void start(gen, id, false);
  }

  /** Sign, probe, and hand the URL to the playing element at `state.position`. */
  async function start(my: number, id: string, reminted: boolean): Promise<void> {
    let minted: Minted;
    try {
      minted = await urlFor(id);
    } catch (error) {
      if (my === gen) mintFailed(my, id, error);
      return;
    }
    if (my !== gen) return;
    // What the preload just learned about this track is not asked (and paid for) twice.
    const known = dead && dead.id === id && deps.now() - dead.at < DEAD_MS ? dead.probe : null;
    const probe = known ?? (await probeOf(minted.url));
    if (my !== gen) return;

    if (ok(probe)) {
      cur.trackId = id;
      cur.seekTo = state.position;
      cur.format = probe.format;
      cur.preview = probe.preview;
      cur.el.preload = 'auto';
      cur.el.volume = state.volume;
      cur.el.src = minted.url;
      set({ format: probe.format, preview: probe.preview, error: '', retryAt: 0 });
      if (wantPlay) playCur(my);
      else cur.el.load();
      return;
    }
    if (probe.status === 401 || probe.status === 403) {
      // Expired, or signed with a key the engine no longer has (it restarted): sign again, once.
      urls.delete(id);
      if (!reminted) return start(my, id, true);
      return halt('unavailable');
    }
    if (probe.status === 429 || probe.status === 503) {
      waits += 1;
      const kind: LocalErrorKind = probe.status === 429 ? 'budget' : 'busy';
      if (waits > MAX_WAITS) return halt(kind);
      const seconds = Math.min(MAX_WAIT_S, Math.max(1, probe.retryAfter || 2));
      set({ status: 'loading', error: kind, retryAt: deps.now() + seconds * 1000 });
      timer = deps.setTimer(() => {
        timer = null;
        if (my === gen) void start(my, id, reminted);
      }, seconds * 1000);
      return;
    }
    if (probe.status === 0) return halt('unreachable');
    trackFailed(id);
  }

  function mintFailed(_my: number, id: string, error: unknown): void {
    const { status, message } = (error ?? {}) as { status?: number; message?: string };
    if (status === 401) return halt(message === 'not logged in' ? 'signed_out' : 'session');
    if (status === 400 || status === 404) return trackFailed(id);
    halt(status === 0 || status === undefined ? 'unreachable' : 'unavailable');
  }

  /** Playback stops here; the position is kept so a later "play" picks it up. */
  function halt(kind: LocalErrorKind): void {
    gen += 1;
    stopTimer();
    wantPlay = false;
    clearSlot(cur);
    if (pre.trackId) clearSlot(pre);
    set({ status: 'error', error: kind, retryAt: 0 });
  }

  /** This track cannot be streamed: move on, unless too many in a row could not. */
  function trackFailed(id: string): void {
    failures += 1;
    deps.onSkip?.(id);
    if (failures >= MAX_SKIPS) return halt('unavailable');
    const next = nextIndex();
    if (next < 0 || next === state.index) return halt('unavailable');
    goTo(next, 0, true);
  }

  /** The playing element lost its stream (network, the engine restarted, the URL expired mid-track). */
  function recover(): void {
    const id = cur.trackId || state.queue[state.index];
    if (!id) return;
    const position = cur.trackId ? cur.el.currentTime || state.position : state.position;
    gen += 1;
    urls.delete(id);
    clearSlot(cur);
    if (!wantPlay) {
      // Paused: nothing to keep alive. The next "play" loads it again from here.
      set({ position });
      return;
    }
    if (id !== recoveredId || Math.abs(position - recoveredAt) > 5) recoveries = 0;
    recoveries += 1;
    recoveredAt = position;
    recoveredId = id;
    if (recoveries > MAX_RECOVERIES) {
      set({ position });
      return halt('unreachable');
    }
    set({ status: 'loading', position });
    void start(gen, id, false);
  }

  function onTime(): void {
    if (!cur.trackId) return;
    const duration = finite(cur.el.duration);
    // Quarter-second steps: fine enough for lyrics, and the store does not churn in between.
    const position = Math.round(cur.el.currentTime * 4) / 4;
    if (position !== state.position || duration !== state.duration) set({ position, duration });
    if (state.status === 'playing' && duration > 0 && duration - cur.el.currentTime <= PRELOAD_S && state.repeatMode !== 'one') {
      void preloadNext();
    }
  }

  function refill(): Promise<void> {
    if (!deps.refill || refillDry) return Promise.resolve();
    const epoch = queueEpoch;
    refilling ??= deps
      .refill()
      .then(
        (ids) => {
          // The queue was replaced while the answer was on its way: it is not for this one.
          if (epoch !== queueEpoch) return;
          const have = new Set(state.queue);
          const fresh = ids.filter((id) => !have.has(id) && have.add(id));
          if (fresh.length === 0) {
            refillDry = true;
            return;
          }
          planned = null;
          set({ queue: [...state.queue, ...fresh] });
        },
        () => {
          if (epoch === queueEpoch) refillDry = true;
        },
      )
      .finally(() => {
        refilling = null;
      });
    return refilling;
  }

  /** Get the next track into the second element, so the change of track needs no network. */
  async function preloadNext(): Promise<void> {
    if (preloading) return;
    const my = gen;
    preloading = '?';
    try {
      if (nextIndex() < 0) {
        await refill();
        if (my !== gen) return;
      }
      const next = nextIndex();
      if (next < 0 || next === state.index) return;
      const id = state.queue[next];
      if (pre.trackId === id || preloadFailed === id) return;
      preloading = id;
      const minted = await urlFor(id);
      if (my !== gen) return;
      const probe = await probeOf(minted.url);
      if (my !== gen) return;
      if (!ok(probe)) {
        // Left to the change of track, which knows what to do with each answer.
        preloadFailed = id;
        if (probe.status === 401 || probe.status === 403) urls.delete(id);
        else if (probe.status !== 0 && probe.status !== 429 && probe.status !== 503) dead = { id, probe, at: deps.now() };
        return;
      }
      pre.trackId = id;
      pre.format = probe.format;
      pre.preview = probe.preview;
      pre.el.preload = 'auto';
      pre.el.volume = state.volume;
      pre.el.src = minted.url;
      pre.el.load();
    } catch {
      if (my === gen && preloading !== '?') preloadFailed = preloading;
    } finally {
      preloading = '';
    }
  }

  /** The playing track reached its end. */
  function finished(): void {
    if (!cur.el.ended) return;
    if (state.repeatMode === 'one') {
      cur.el.currentTime = 0;
      set({ position: 0 });
      playCur(gen);
      return;
    }
    const next = nextIndex();
    if (next >= 0) return goTo(next, 0, true);
    if (!deps.refill || refillDry) return stopAtEnd();
    const my = (gen += 1);
    set({ status: 'loading' });
    void refill().then(() => {
      if (my !== gen) return;
      const after = nextIndex();
      if (after >= 0) goTo(after, 0, true);
      else stopAtEnd();
    });
  }

  function stopAtEnd(): void {
    gen += 1;
    wantPlay = false;
    clearSlot(cur);
    if (pre.trackId) clearSlot(pre);
    set({ status: 'stopped', position: 0 });
  }

  /* ---------- controls ---------- */

  const controls = {
    getState: (): LocalState => state,

    /** Replace the queue. `index` is clamped; an empty list stops playback. */
    setQueue(ids: string[], index: number, options: QueueOptions): void {
      gen += 1;
      queueEpoch += 1;
      stopTimer();
      clearSlot(cur);
      if (pre.trackId) clearSlot(pre);
      played = new Set();
      back = [];
      planned = null;
      preloadFailed = '';
      refillDry = false;
      failures = 0;
      recoveries = 0;
      wantPlay = false;
      const patch: Partial<LocalState> = { queue: [...ids], error: '', retryAt: 0, format: '', preview: false, duration: 0 };
      if (options.shuffle !== undefined) patch.shuffle = options.shuffle;
      if (options.repeatMode !== undefined) patch.repeatMode = options.repeatMode;
      if (options.volume !== undefined) patch.volume = Math.min(1, Math.max(0, options.volume));
      if (ids.length === 0) {
        set({ ...patch, index: -1, status: 'stopped', position: 0 });
        return;
      }
      state = { ...state, ...patch, index: -1 };
      goTo(Math.min(Math.max(0, index), ids.length - 1), Math.max(0, options.position ?? 0), options.play);
    },

    /** Play one track now: jump to it if queued, otherwise slot it in after the playing one. */
    playTrack(id: string): void {
      failures = 0;
      const at = state.queue.indexOf(id);
      if (at >= 0 && at === state.index) {
        if (!wantPlay) controls.play();
        return;
      }
      if (at >= 0) return goTo(at, 0, true);
      const target = state.index + 1;
      const queue = [...state.queue];
      queue.splice(target, 0, id);
      const shift = (i: number) => (i >= target ? i + 1 : i);
      played = new Set([...played].map(shift));
      back = back.map(shift);
      state = { ...state, queue };
      goTo(target, 0, true);
    },

    /**
     * Put `to` in the playing row in place of `from` (another recording of
     * the same song): the rest of the queue, the rows played and the way back
     * stay. It starts from the beginning, playing or paused as before.
     * False when `from` is no longer the playing track.
     */
    replaceCurrent(from: string, to: string): boolean {
      const at = state.index;
      if (at < 0 || !to || to === from || state.queue[at] !== from) return false;
      const playing = wantPlay;
      const queue = [...state.queue];
      queue[at] = to;
      failures = 0;
      recoveries = 0;
      state = { ...state, queue };
      replan();
      goTo(at, 0, playing);
      return true;
    },

    /**
     * Ask for more tracks now, ahead of the end of the queue (a queue view
     * scrolled near its end). Resolves to whether the queue grew.
     */
    async more(): Promise<boolean> {
      const epoch = queueEpoch;
      const before = state.queue.length;
      await refill();
      return epoch === queueEpoch && state.queue.length > before;
    },

    /**
     * Take the given tracks out of what is still to come: the rows after the
     * playing one, or under shuffle every row not played yet. The playing row
     * and rows already played stay. Returns how many rows went.
     */
    dropUpcoming(ids: ReadonlySet<string>): number {
      if (state.index < 0 || ids.size === 0) return 0;
      const upcoming = (at: number): boolean => (state.shuffle ? at !== state.index && !played.has(at) : at > state.index);
      // Old row to new row; -1 for a row that goes.
      const moved: number[] = [];
      const queue: string[] = [];
      state.queue.forEach((id, at) => {
        const gone = upcoming(at) && ids.has(id);
        moved.push(gone ? -1 : queue.length);
        if (!gone) queue.push(id);
      });
      const removed = state.queue.length - queue.length;
      if (removed === 0) return 0;
      played = new Set([...played].map((at) => moved[at]).filter((at) => at >= 0));
      back = back.map((at) => moved[at]).filter((at) => at >= 0);
      replan();
      set({ queue, index: moved[state.index] });
      return removed;
    },

    /**
     * Move the row at `from` to `to`. The playing row, the rows already played
     * and the way back follow their tracks, so what plays does not change.
     */
    move(from: number, to: number): void {
      const n = state.queue.length;
      if (from === to || from < 0 || to < 0 || from >= n || to >= n) return;
      // The same remapping as state/reorder.ts (kept here: this file loads without a bundler in its tests).
      const at = (i: number): number => {
        if (i < 0 || i === from) return i < 0 ? i : to;
        const x = i > from ? i - 1 : i;
        return x >= to ? x + 1 : x;
      };
      const queue = [...state.queue];
      queue.splice(to, 0, ...queue.splice(from, 1));
      played = new Set([...played].map(at));
      back = back.map(at);
      replan();
      set({ queue, index: at(state.index) });
    },

    /** Drop everything after the playing track. */
    clearUpNext(): void {
      if (state.index < 0) return;
      const keep = state.index + 1;
      played = new Set([...played].filter((i) => i < keep));
      back = back.filter((i) => i < keep);
      replan();
      set({ queue: state.queue.slice(0, keep) });
    },

    play(): void {
      if (state.index < 0) return;
      failures = 0;
      recoveries = 0;
      if (cur.trackId === state.queue[state.index] && state.status !== 'error') {
        if (wantPlay) return;
        set({ status: 'loading', error: '' });
        playCur(gen);
        return;
      }
      goTo(state.index, state.status === 'stopped' ? 0 : state.position, true);
    },

    pause(): void {
      if (!wantPlay && state.status !== 'loading') return;
      wantPlay = false;
      stopTimer();
      // A track still being signed or probed is not started behind the listener's back.
      if (!cur.trackId) gen += 1;
      else cur.el.pause();
      set({ status: 'paused', retryAt: 0, error: '' });
    },

    toggle(): void {
      if (wantPlay) controls.pause();
      else controls.play();
    },

    /** A promise while more tracks are asked for: it settles once the next one is chosen (or none came). */
    next(): void | Promise<void> {
      failures = 0;
      const next = nextIndex();
      if (next >= 0) return goTo(next, 0, true);
      if (!deps.refill || refillDry) return;
      const my = gen;
      return refill().then(() => {
        if (my === gen && nextIndex() >= 0) goTo(nextIndex(), 0, true);
      });
    },

    prev(): void {
      failures = 0;
      if (state.index < 0) return;
      const position = cur.trackId ? cur.el.currentTime : state.position;
      if (position > RESTART_S) return controls.seek(0);
      let target = -1;
      if (state.shuffle) target = back.pop() ?? -1;
      else if (state.index > 0) target = state.index - 1;
      else if (state.repeatMode === 'all') target = state.queue.length - 1;
      if (target < 0 || target >= state.queue.length || target === state.index) return controls.seek(0);
      goTo(target, 0, true, true);
    },

    seek(seconds: number): void {
      if (state.index < 0) return;
      const limit = state.duration;
      const position = Math.min(Math.max(0, seconds), limit > 0 ? limit : Math.max(0, seconds));
      if (cur.trackId) {
        if (finite(cur.el.duration) > 0) cur.el.currentTime = position;
        else cur.seekTo = position;
      }
      set({ position });
    },

    setVolume(volume: number): void {
      const value = Math.min(1, Math.max(0, volume));
      cur.el.volume = value;
      pre.el.volume = value;
      set({ volume: value });
    },

    setShuffle(on: boolean): void {
      if (on === state.shuffle) return;
      played = new Set(state.index >= 0 ? [state.index] : []);
      back = [];
      state = { ...state, shuffle: on };
      replan();
      set({});
    },

    setRepeat(mode: RepeatMode): void {
      if (mode === state.repeatMode) return;
      state = { ...state, repeatMode: mode };
      replan();
      set({});
    },

    /** Called on a timer while playing, besides the element's own `timeupdate`. */
    tick: onTime,

    /**
     * Call inside a tap. Mobile browsers only let an element start sound from a
     * user gesture, and a track starts after two requests, when the gesture is
     * over: playing a silent clip on both elements now makes the later starts
     * (this track, and every following one with the screen off) allowed.
     */
    unlock(): void {
      if (!deps.silence) return;
      for (const slot of [cur, pre]) {
        if (slot.unlocked || slot.trackId) continue;
        slot.unlocked = true;
        slot.el.src = deps.silence;
        slot.el.play().then(
          () => {
            if (!slot.trackId) clearSlot(slot);
          },
          (error: unknown) => {
            if ((error as { name?: unknown } | null)?.name === 'NotAllowedError') slot.unlocked = false;
          },
        );
      }
    },

    /** Stop and let go of both elements and every URL. */
    release(): void {
      gen += 1;
      stopTimer();
      wantPlay = false;
      clearSlot(cur);
      clearSlot(pre);
      urls.clear();
      set({ status: state.index >= 0 ? 'paused' : 'stopped', error: '', retryAt: 0 });
    },
  };
  return controls;
}

export type LocalPlayer = ReturnType<typeof createLocalPlayer>;
