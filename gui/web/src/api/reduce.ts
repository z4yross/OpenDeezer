/**
 * Pure mapping from the engine's player state to what the player store shows,
 * and the clock that moves the position between two events. Type-only
 * imports, so it runs under `node --test` as it is.
 */
import type { ApiPlayerState, ApiSleep, PlaybackStatus, RepeatMode } from './types';

/** A position the engine reported, and when. The position between events is derived from it. */
export interface Anchor {
  trackId: string;
  positionMs: number;
  /** Local clock (ms) at which `positionMs` was true. */
  at: number;
  playing: boolean;
  /** 0 when unknown. */
  durationMs: number;
}

/**
 * The engine refreshes the position about once a second. A report that agrees
 * with the local clock to within this much does not move the anchor, so the
 * counter does not twitch back and forth on every event.
 */
export const DRIFT_TOLERANCE_MS = 350;

/** Position at local time `now`, clamped to the track. */
export function positionAt(anchor: Anchor | null, now: number): number {
  if (!anchor) return 0;
  const elapsed = anchor.playing ? Math.max(0, now - anchor.at) : 0;
  const position = Math.max(0, anchor.positionMs + elapsed);
  return anchor.durationMs > 0 ? Math.min(position, anchor.durationMs) : position;
}

/** Fold one engine report into the anchor. */
export function nextAnchor(previous: Anchor | null, state: ApiPlayerState, now: number): Anchor {
  const trackId = state.track?.id ?? '';
  const playing = state.state === 'playing';
  const durationMs = durationOf(state);
  if (previous && previous.trackId === trackId && previous.playing && playing) {
    const drift = Math.abs(state.positionMs - positionAt({ ...previous, durationMs }, now));
    if (drift < DRIFT_TOLERANCE_MS) return { ...previous, durationMs };
  }
  return { trackId, positionMs: Math.max(0, state.positionMs), at: now, playing, durationMs };
}

/** Length of what is loaded, in ms: the decoder's figure, else the track's own. */
export function durationOf(state: ApiPlayerState): number {
  if (state.durationMs > 0) return state.durationMs;
  return state.track && state.track.durationMs > 0 ? state.track.durationMs : 0;
}

/** "Off", "end of track" or the minutes left, rounded up. */
export function sleepLabel(sleep: ApiSleep | undefined): string {
  if (!sleep?.active) return 'Off';
  if (sleep.endOfTrack) return 'end of track';
  const minutes = Math.max(1, Math.ceil(sleep.remainingMs / 60000));
  return minutes >= 60 && minutes % 60 === 0 ? `${minutes / 60} h` : `${minutes} min`;
}

/** The stream format as the engine words it. Empty while nothing is loaded. */
export function formatLabel(state: ApiPlayerState): string {
  if (!state.track) return '';
  const label = state.formatLabel || state.format;
  if (!label) return '';
  return state.isPreview ? `${label} · preview` : label;
}

export interface PlayerView {
  status: PlaybackStatus;
  playing: boolean;
  currentId: string;
  /** Seconds. */
  duration: number;
  volume: number;
  shuffle: boolean;
  repeatMode: RepeatMode;
  /** The single repeat control is on for both "all" and "one". */
  repeat: boolean;
  format: string;
  sleep: string;
  error: string;
}

export function viewOf(state: ApiPlayerState): PlayerView {
  const repeatMode: RepeatMode = state.repeat === 'all' || state.repeat === 'one' ? state.repeat : 'off';
  return {
    status: state.state,
    // "loading" shows the pause control: the listener asked for sound and it is on its way.
    playing: state.state === 'playing' || state.state === 'loading',
    currentId: state.track?.id ?? '',
    duration: durationOf(state) / 1000,
    volume: Math.min(1, Math.max(0, state.volume)),
    shuffle: state.shuffle,
    repeatMode,
    repeat: repeatMode !== 'off',
    format: formatLabel(state),
    sleep: sleepLabel(state.sleep),
    error: state.state === 'error' ? state.error || 'Playback failed.' : '',
  };
}
