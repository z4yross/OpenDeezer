/**
 * The player as the screens see it: one store, one set of controls. Behind it
 * is either the engine (default) or the demo player (`?mock=1`).
 */
import { useSyncExternalStore } from 'react';
import { isMock } from '../api/config';
import { getTrack } from '../data/catalog';
import { skipTarget } from '../data/format';
import type { EqPreset, OutputDevice, Track } from '../data/types';
import { getOutputMode, getOutputNote, rememberedOutput, setOutputMode, subscribeOutput } from './output';
import type { OutputMode } from './output';
import { livePlayer } from './playerLive';
import { enterLocal, leaveLocal, localPlayer } from './playerLocal';
import type { PlaybackActions } from './playerLocal';
import { mockPlayer } from './playerMock';
import { followControlled, remoteActive, remotePlayer, setLocalBackend } from './playerRemote';
import type { PlayerActions, PlayerState } from './store';
import { store } from './store';
import { setVideoBackends, video, videoActive, videoPlayer } from './videoPlayback';

export type { PlayerState, PlayRef } from './store';
export { shuffled } from './store';
export type { OutputMode } from './output';

/** The engine's player, or the demo one. Likes and the computer's sound settings always go here. */
const engine: PlayerActions = isMock ? mockPlayer : livePlayer;

/**
 * Who plays: the engine's player, or this browser when the output is "local"
 * (state/playerLocal.ts). In the demo the one simulated player stands in for
 * both, so only the switch itself changes.
 */
const here = (): PlaybackActions => (!isMock && getOutputMode() === 'local' ? localPlayer : engine);

const playback = (): PlaybackActions => {
  // Another device of the owner's holds the group's session: the player is that session.
  if (remoteActive()) return remotePlayer;
  // A podcast episode plays as its YouTube video (state/videoPlayback.ts).
  if (videoActive()) return videoPlayer;
  return here();
};

setLocalBackend(here);
setVideoBackends(here, remoteActive);
followControlled();

/**
 * The one player the screens talk to. Every method is a stable function (they
 * are handed to `onClick` as they are) that picks the backend when called.
 */
export const player: PlayerActions & { getState(): PlayerState } = {
  ...engine,
  get tickMs() {
    return playback().tickMs;
  },
  toggle: () => playback().toggle(),
  next: () => playback().next(),
  prev: () => playback().prev(),
  seek: (seconds) => playback().seek(seconds),
  tick: () => playback().tick(),
  playQueue: (ids, startIndex, source) => {
    video.supersede();
    playback().playQueue(ids, startIndex, source);
  },
  playTrack: (id) => {
    video.supersede();
    playback().playTrack(id);
  },
  // An episode with a YouTube video plays as the video; see state/videoPlayback.ts.
  play: (ref) => {
    if (ref.kind !== 'episode' || remoteActive()) {
      video.supersede();
      playback().play(ref);
      return;
    }
    void video.start({ id: ref.id, label: ref.label, durationMs: ref.durationMs });
  },
  clearUpNext: () => playback().clearUpNext(),
  moveQueue: (from, to) => playback().moveQueue(from, to),
  loadMore: () => playback().loadMore(),
  setVolume: (volume) => playback().setVolume(volume),
  toggleShuffle: () => playback().toggleShuffle(),
  toggleRepeat: () => playback().toggleRepeat(),
  getState: store.get,
};

/**
 * Move the music between the computer and this browser. Call it from a tap:
 * a browser only starts sound inside a user gesture.
 */
export function switchOutput(mode: OutputMode): void {
  if (mode === getOutputMode()) return;
  if (!isMock) {
    if (mode === 'local') enterLocal(true);
    else leaveLocal();
  }
  setOutputMode(mode);
}

let restored = false;

/** Once the engine's state is known: go back to the output this browser was left on. */
export function restoreOutput(): void {
  if (restored) return;
  restored = true;
  if (rememberedOutput() !== 'local') return;
  if (!isMock) enterLocal(false);
  setOutputMode('local');
}

// The demo has no engine to wait for.
if (isMock) restoreOutput();

export const useOutputMode =(): OutputMode => useSyncExternalStore(subscribeOutput, getOutputMode);
/** A wait or a failure of the browser player, in plain words; "" when there is none. */
export const useOutputNote = (): string => useSyncExternalStore(subscribeOutput, getOutputNote);

/** Subscribe to one slice of the player. The selector must return a stable value. */
export function usePlayer<T>(selector: (s: PlayerState) => T): T {
  return useSyncExternalStore(store.subscribe, () => selector(store.get()));
}

/** What is loaded in the player, or the idle stand-in when nothing is. */
export function useCurrentTrack(): Track {
  const id = usePlayer((s) => s.currentId);
  return getTrack(id);
}

/** Length of the current track in seconds: the engine's figure, else the track's own. */
export function useDuration(): number {
  const id = usePlayer((s) => s.currentId);
  const reported = usePlayer((s) => s.duration);
  return reported > 0 ? reported : getTrack(id).duration;
}

/** A podcast episode is loaded: the transport offers skips of a few seconds instead of shuffle and repeat. */
export function useIsEpisode(): boolean {
  const id = usePlayer((s) => s.currentId);
  return id !== '' && getTrack(id).kind === 'episode';
}

/** Moves `seconds` back (negative) or forward in what plays, through the ordinary seek. */
export function skipBy(seconds: number): void {
  const s = store.get();
  if (!s.currentId) return;
  const duration = s.duration > 0 ? s.duration : getTrack(s.currentId).duration;
  player.seek(skipTarget(s.position, seconds, duration));
}

export function useIsKept(id: string): boolean {
  return usePlayer((s) => s.kept.has(id));
}

const NO_OUTPUT: OutputDevice = { id: '', name: 'System default', short: 'Default' };

export const useOutput = (): OutputDevice => {
  const id = usePlayer((s) => s.outputId);
  const outputs = usePlayer((s) => s.outputs);
  return outputs.find((o) => o.id === id) ?? outputs[0] ?? NO_OUTPUT;
};

const NO_PRESET: EqPreset = { id: '', name: 'Equalizer' };

export const useEqPreset = (): EqPreset => {
  const eq = usePlayer((s) => s.eq);
  return eq.presets.find((p) => p.id === eq.presetId) ?? eq.presets[0] ?? NO_PRESET;
};
