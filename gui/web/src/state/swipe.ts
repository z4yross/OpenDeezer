/**
 * The arithmetic behind swiping the phone's cover sideways to skip (components/CoverSwipe.tsx): which way a
 * finger is going, how far the cover follows it, whether a release skips, and which tracks sit on either side.
 * No DOM and no React here, so it can be tested on its own.
 */
import type { RepeatMode } from '../api/types';

/** Moves under this many px are still a tap (or not decided yet). */
export const SLOP_PX = 10;
/**
 * A touch that starts this close to the left or right edge of the screen belongs to the system: Android's
 * back gesture starts there.
 */
export const EDGE_PX = 20;
/** Share of the cover's width a drag must cover to skip on release. */
export const DISTANCE_SHARE = 0.3;
/** Ignoring the share: no drag shorter than this skips. */
export const MIN_DISTANCE_PX = 60;
/** A flick this fast (px per ms) skips even when short... */
export const FLICK_PX_PER_MS = 0.5;
/** ...as long as it went at least this far. */
export const FLICK_MIN_PX = 24;
/** How far back the velocity is measured, in ms. */
export const VELOCITY_WINDOW_MS = 100;
/** The furthest the cover moves towards a side that has nothing to skip to. */
export const RUBBER_PX = 56;

export type Axis = 'pending' | 'x' | 'y';
export type SkipWay = 'next' | 'prev';

/** True when a touch at `x` (window px) starts in the strip along either side of a `width` wide screen. */
export function startsAtEdge(x: number, width: number, edge: number = EDGE_PX): boolean {
  return x < edge || x > width - edge;
}

/**
 * Which way a move goes, from how far it went on each axis. Pending under the slop; after that the larger
 * axis wins, and a tie goes to scrolling (vertical).
 */
export function lockAxis(dx: number, dy: number, slop: number = SLOP_PX): Axis {
  const ax = Math.abs(dx);
  const ay = Math.abs(dy);
  if (Math.max(ax, ay) < slop) return 'pending';
  return ax > ay ? 'x' : 'y';
}

/** The way a horizontal drag skips: to the left brings the next track, to the right the previous one. */
export const wayOf = (dx: number): SkipWay | null => (dx < 0 ? 'next' : dx > 0 ? 'prev' : null);

/**
 * Where the cover sits for a drag of `dx` px: under the finger towards a side it can skip to, held back
 * towards one it cannot (it gives a little, then stops, so the drag still feels answered).
 */
export function dragOffset(dx: number, canPrev: boolean, canNext: boolean): number {
  const way = wayOf(dx);
  if (way === null) return 0;
  if (way === 'next' ? canNext : canPrev) return dx;
  return Math.sign(dx) * RUBBER_PX * (1 - Math.exp(-Math.abs(dx) / (RUBBER_PX * 2)));
}

export interface Sample {
  x: number;
  /** ms */
  t: number;
}

/**
 * Speed of the finger in px per ms over the last `windowMs` of samples (oldest first). 0 with fewer than two
 * samples in that time.
 */
export function velocityOf(samples: readonly Sample[], windowMs: number = VELOCITY_WINDOW_MS): number {
  if (samples.length < 2) return 0;
  const last = samples[samples.length - 1];
  let first = last;
  for (let i = samples.length - 2; i >= 0; i--) {
    if (last.t - samples[i].t > windowMs) break;
    first = samples[i];
  }
  const dt = last.t - first.t;
  return dt > 0 ? (last.x - first.x) / dt : 0;
}

export interface Release {
  /** The drag, px: negative to the left. */
  dx: number;
  /** px per ms, negative to the left. */
  velocity: number;
  /** Width of the cover, px. */
  width: number;
  canPrev: boolean;
  canNext: boolean;
}

/** What a release does: skip one way, or nothing (the cover goes back). */
export function releaseWay({ dx, velocity, width, canPrev, canNext }: Release): SkipWay | null {
  const way = wayOf(dx);
  if (way === null || !(way === 'next' ? canNext : canPrev)) return null;
  const fast = Math.abs(velocity) >= FLICK_PX_PER_MS;
  const along = Math.sign(velocity) === Math.sign(dx);
  // Thrown back towards the middle at the end: the finger changed its mind, however far it went.
  if (fast && !along) return null;
  const far = Math.abs(dx) >= Math.max(MIN_DISTANCE_PX, width * DISTANCE_SHARE);
  const flick = fast && Math.abs(dx) >= FLICK_MIN_PX;
  return far || flick ? way : null;
}

export interface QueueView {
  queue: readonly string[];
  index: number;
  currentId: string;
  shuffle: boolean;
  repeatMode: RepeatMode;
  /** More tracks come on their own (Flow, a mix). */
  endless: boolean;
}

export interface Neighbours {
  canPrev: boolean;
  canNext: boolean;
  /** The track a swipe to the right brings, "" when it cannot be told (shuffle) or there is none. */
  prevId: string;
  /** The track a swipe to the left brings, "" when it cannot be told (shuffle, more to come) or there is none. */
  nextId: string;
}

const NONE: Neighbours = { canPrev: false, canNext: false, prevId: '', nextId: '' };

/**
 * What lies on either side of the playing track, as every player would go (the engine's, this browser's, the
 * demo's): a skip is offered only where none of them would refuse it at once. Back goes one step up the queue
 * (the engine does not wrap back from the first track, even on repeat). Forwards goes down it, wraps on repeat
 * all and asks for more in an endless queue. Under shuffle the next track cannot be told, and the end of a
 * shuffled round is the player's to know: the skip is offered and its answer read afterwards. Nothing does
 * when the track does not come from the queue (a podcast episode) or nothing plays.
 */
export function neighbours({ queue, index, currentId, shuffle, repeatMode, endless }: QueueView): Neighbours {
  const n = queue.length;
  if (!currentId || index < 0 || index >= n || queue[index] !== currentId) return NONE;
  const wrap = repeatMode === 'all' && n > 1;
  const canPrev = index > 0;
  const canNext = index + 1 < n || wrap || endless || (shuffle && n > 1);
  if (shuffle) return { canPrev, canNext, prevId: '', nextId: '' };
  return {
    canPrev,
    canNext,
    prevId: canPrev ? queue[index - 1] : '',
    nextId: index + 1 < n ? queue[index + 1] : wrap ? queue[0] : '',
  };
}

export interface PlayingAt {
  currentId: string;
  index: number;
  /** Seconds. */
  position: number;
}

export type SkipOutcome = 'changed' | 'restarted' | 'pending';

/**
 * What a skip did, read right after asking for it: the track changed, the same track went back to its start
 * (a late "previous"), or nothing yet.
 */
export function skipOutcome(before: PlayingAt, after: PlayingAt): SkipOutcome {
  if (after.currentId !== before.currentId || after.index !== before.index) return 'changed';
  if (after.position < before.position && after.position < 1) return 'restarted';
  return 'pending';
}

/**
 * What the cover does after asking for a skip: slide out (the track changed, or the answer is still to come:
 * `answersLater`, the player handed back a promise) or go back to the middle (a restart, or a player that
 * answers at once and did nothing).
 */
export function coverAfterSkip(outcome: SkipOutcome, answersLater: boolean): 'slide' | 'back' {
  if (outcome === 'changed') return 'slide';
  if (outcome === 'restarted') return 'back';
  return answersLater ? 'slide' : 'back';
}

/** Once a player that answers later has answered: true when it stayed on the same track (the skip did nothing). */
export const skipIgnored = (before: PlayingAt, now: PlayingAt): boolean =>
  now.currentId === before.currentId && now.index === before.index;
