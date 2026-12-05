/**
 * Per-track lyrics timing. Synced lyrics are sometimes a little off for a given recording; the lyrics panel lets
 * the listener move them earlier or later in 0.1 s steps (up to 5 s either way). The shift belongs to the track,
 * so it is kept per track id in this browser's storage and comes back the next time the track plays.
 *
 * An offset is in seconds: negative shows each line earlier, positive later.
 */
import { useSyncExternalStore } from 'react';

export const OFFSET_STEP = 0.1;
export const OFFSET_MAX = 5;
/** Tracks remembered; the least recently changed go first. */
export const OFFSET_KEEP = 500;

const STORAGE_KEY = 'od.lyricsOffsets';

/** Rounds to the 0.1 s grid and keeps it within ±5 s. Anything not a number is 0. */
export function clampOffset(value: number): number {
  if (!Number.isFinite(value)) return 0;
  const stepped = Math.round(value / OFFSET_STEP) / 10;
  const clamped = Math.min(OFFSET_MAX, Math.max(-OFFSET_MAX, stepped));
  return clamped === 0 ? 0 : clamped; // no -0
}

/** One step earlier (-1) or later (+1). */
export function stepOffset(value: number, direction: -1 | 1): number {
  return clampOffset(clampOffset(value) + direction * OFFSET_STEP);
}

/**
 * The playback position to look lyrics up at. A line timed at `t` is highlighted from `t + offset`: shifting
 * the lyrics earlier (negative) lights each line before its stamp.
 */
export function lyricsPosition(position: number, offset: number): number {
  return position - clampOffset(offset);
}

/** "On time", "0.3 s earlier", "1.2 s later". */
export function offsetLabel(offset: number): string {
  const value = clampOffset(offset);
  if (value === 0) return 'On time';
  return `${Math.abs(value).toFixed(1)} s ${value < 0 ? 'earlier' : 'later'}`;
}

/** Saved offsets, least recently changed first. A list, not an object: track ids are numbers, and an object
 * would order them by value rather than by when they were set. */
export type OffsetList = [string, number][];

/**
 * The list with `trackId` set to `offset` (removed at 0) and moved last, keeping no more than `keep` tracks.
 * The input is not changed.
 */
export function withOffset(list: OffsetList, trackId: string, offset: number, keep = OFFSET_KEEP): OffsetList {
  const value = clampOffset(offset);
  const next: OffsetList = [];
  for (const entry of list) {
    if (!Array.isArray(entry) || typeof entry[0] !== 'string' || entry[0] === trackId) continue;
    const v = clampOffset(entry[1]);
    if (v !== 0) next.push([entry[0], v]);
  }
  if (value !== 0 && trackId) next.push([trackId, value]);
  return next.slice(Math.max(0, next.length - keep));
}

/** Reads a stored list; anything broken is an empty one. */
export function parseOffsets(raw: string | null): OffsetList {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed) ? withOffset(parsed as OffsetList, '', 0) : [];
  } catch {
    return [];
  }
}

/* ---------- store ---------- */

let offsets: OffsetList | null = null;
const listeners = new Set<() => void>();

function storage(): Storage | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage;
  } catch {
    return null;
  }
}

function load(): OffsetList {
  offsets ??= parseOffsets(storage()?.getItem(STORAGE_KEY) ?? null);
  return offsets;
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

/** The saved offset of a track (0 when none). */
export function offsetOf(trackId: string): number {
  return load().find(([id]) => id === trackId)?.[1] ?? 0;
}

/** Saves a track's offset (0 forgets it). */
export function setOffset(trackId: string, offset: number): void {
  if (!trackId) return;
  offsets = withOffset(load(), trackId, offset);
  try {
    storage()?.setItem(STORAGE_KEY, JSON.stringify(offsets));
  } catch {
    // Storage full or off: the shift still holds for this session.
  }
  listeners.forEach((fn) => fn());
}

/** The offset of a track, following changes. */
export function useLyricsOffset(trackId: string): number {
  return useSyncExternalStore(
    subscribe,
    () => offsetOf(trackId),
    () => 0,
  );
}
