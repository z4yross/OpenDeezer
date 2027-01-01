/** The player store itself: one state object, replaced on every change. */
import type { PlaybackStatus, RepeatMode } from '../api/types';
import type { EqState, OutputDevice, SoundSettings } from '../data/types';

export interface PlayerState {
  /** Track ids. `index` points at the playing one; everything after it is "up next". */
  queue: string[];
  /** -1 when the queue is empty. */
  index: number;
  /**
   * Id of what is loaded, "" when nothing is. Usually `queue[index]`; a
   * podcast episode plays outside the queue.
   */
  currentId: string;
  /** Where the queue came from, for example "Flow" or an album title. */
  source: string;
  /** The queue goes on by itself (Flow, a mix): more tracks can be asked for with `loadMore`. */
  endless: boolean;
  /** Id of the saved mix the queue plays (its source is that mix), "" for anything else or when unknown. */
  mixId: string;
  status: PlaybackStatus;
  playing: boolean;
  /** Seconds into the current track. */
  position: number;
  /** Seconds, as the engine reports it. 0 when unknown: use the track's own length. */
  duration: number;
  kept: ReadonlySet<string>;
  /** 0..1 */
  volume: number;
  outputs: OutputDevice[];
  outputId: string;
  eq: EqState;
  shuffle: boolean;
  /** The repeat control is lit. */
  repeat: boolean;
  repeatMode: RepeatMode;
  /** Format of the stream that is playing, as the engine words it. "" when nothing is loaded. */
  format: string;
  /** Sleep timer: "Off", "30 min", "end of track". */
  sleep: string;
  settings: SoundSettings;
  /** Last playback error, "" when none. */
  error: string;
}

let state: PlayerState = {
  queue: [],
  index: -1,
  currentId: '',
  source: '',
  endless: false,
  mixId: '',
  status: 'stopped',
  playing: false,
  position: 0,
  duration: 0,
  kept: new Set(),
  volume: 1,
  outputs: [],
  outputId: '',
  eq: { presets: [], presetId: '', bands: [], gains: [], preampDb: 0, enabled: true },
  shuffle: false,
  repeat: false,
  repeatMode: 'off',
  format: '',
  sleep: 'Off',
  settings: { quality: 0, qualities: [0], gapless: true, replayGain: false, crossfade: 0, crossfadeMax: 12, downloadDir: '', lyricsFallback: true, automix: false, automixAvailable: false },
  error: '',
};

const listeners = new Set<() => void>();

export const store = {
  get: (): PlayerState => state,

  set(patch: Partial<PlayerState>): void {
    let changed = false;
    for (const key of Object.keys(patch) as (keyof PlayerState)[]) {
      if (patch[key] !== undefined && !Object.is(patch[key], state[key])) {
        changed = true;
        break;
      }
    }
    if (!changed) return;
    state = { ...state, ...patch };
    listeners.forEach((listener) => listener());
  },

  subscribe(listener: () => void): () => void {
    listeners.add(listener);
    return () => listeners.delete(listener);
  },
};

/**
 * Set while the store shows another device of the owner's (state/playerRemote.ts): the players of this
 * device keep their reports to themselves meanwhile.
 */
let remoteShown = false;
export const isRemoteShown = (): boolean => remoteShown;
export function setRemoteShown(on: boolean): void {
  remoteShown = on;
}

/** What can be started without listing its tracks first. */
export interface PlayRef {
  /** "mix": a saved varied Flow; it plays on the computer's engine (its lanes are fetched there). */
  kind: 'flow' | 'station' | 'album' | 'playlist' | 'artist' | 'artistMix' | 'trackMix' | 'mix' | 'episode';
  /** Unused for "flow". */
  id: string;
  /** Shown as the source of the queue. */
  label: string;
  /** Start position, for albums and playlists. */
  index?: number;
  /** Episodes: the known length. */
  durationMs?: number;
  /** Artists: shuffle the tracks first. */
  shuffle?: boolean;
}

/** Everything a control can ask of the player. The demo player and the engine player both implement it. */
export interface PlayerActions {
  /** Milliseconds between two `tick` calls while playing. */
  tickMs: number;
  toggle(): void;
  /**
   * Skip. A player that answers later (the engine, a refill of this browser's endless queue) hands back a
   * promise, settled once the store shows the answer; one that has done all it will do hands back nothing.
   */
  next(): void | Promise<unknown>;
  prev(): void | Promise<unknown>;
  seek(seconds: number): void;
  /** Called on a timer while playing; moves the position. */
  tick(): void;
  /** Replace the queue and start at `startIndex`. */
  playQueue(ids: string[], startIndex?: number, source?: string): void;
  /** Play one track now: jump to it if queued, otherwise slot it in after the current one. */
  playTrack(id: string): void;
  play(ref: PlayRef): void;
  /** Drop everything after the playing track. */
  clearUpNext(): void;
  /** Move the queue row at `from` to `to` (queue positions); what plays does not change. */
  moveQueue(from: number, to: number): void;
  /**
   * Ask for more tracks at the end of an endless queue, ahead of need (the
   * queue view calls it when it is scrolled near its end). Resolves to whether
   * the queue grew; false means: do not ask again until the queue changes.
   * Never rejects and never shows a notice.
   */
  loadMore(): Promise<boolean>;
  /** Keep or stop keeping a track; the playing one by default. */
  toggleKeep(id?: string): void;
  setVolume(volume: number): void;
  setOutput(outputId: string): void;
  cycleOutput(): void;
  setEqPreset(presetId: string): void;
  /** Off bypasses the equalizer: "compare with flat". */
  setEqEnabled(on: boolean): void;
  toggleShuffle(): void;
  toggleRepeat(): void;
  updateSettings(patch: Partial<SoundSettings>): void;
  /** Minutes until playback stops; 0 cancels the timer. */
  setSleep(minutes: number): void;
}

export function shuffled<T>(items: readonly T[]): T[] {
  const out = [...items];
  for (let i = out.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [out[i], out[j]] = [out[j], out[i]];
  }
  return out;
}
