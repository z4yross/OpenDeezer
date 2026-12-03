/**
 * The "Not for me" list: tracks, artists and genres the listener does not
 * want Flow and the mixes to send (docs/web-api.md, "Not for me list"). It is
 * OpenDeezer's own list, kept by the engine; nothing goes to the Deezer
 * account.
 *
 * This file is the list as plain data: its shapes, the operations on it (the
 * demo keeps its list with them) and the words the screens use. No imports,
 * so it runs under `node --test` as it is.
 */

export type BlockKind = 'track' | 'artist' | 'genre';

export const BLOCK_KINDS: readonly BlockKind[] = ['genre', 'artist', 'track'];

export interface BlockEntry {
  kind: BlockKind;
  id: string;
  name: string;
  /** The block is in force. A switched-off entry is kept and ignored. */
  enabled: boolean;
  /** RFC 3339. */
  addedAt: string;
}

/** The list after a change, and what the change did to an endless queue. */
export interface BlockChange {
  version: number;
  entries: BlockEntry[];
  /** The playing track was skipped. */
  skipped: boolean;
  /** Upcoming rows taken out of the queue. */
  removed: number;
}

export interface BlockChoice {
  id: string;
  name: string;
  /** On the list and in force already. */
  blocked: boolean;
}

/** What could be blocked for one track. */
export interface BlockOptions {
  track: BlockChoice;
  /** The main artist first, then the featured ones. */
  artists: BlockChoice[];
  genres: BlockChoice[];
  /** False when the genres could not be looked up. */
  genresKnown: boolean;
}

const same = (entry: BlockEntry, kind: BlockKind, id: string): boolean => entry.kind === kind && entry.id === id;

/** Add an entry; one that exists is switched back on (and renamed when a name is given). */
export function withEntry(entries: readonly BlockEntry[], kind: BlockKind, id: string, name: string, addedAt: string): BlockEntry[] {
  const label = name.trim();
  if (entries.some((e) => same(e, kind, id))) {
    return entries.map((e) => (same(e, kind, id) ? { ...e, enabled: true, name: label || e.name } : e));
  }
  return [...entries, { kind, id, name: label || id, enabled: true, addedAt }];
}

export function withoutEntry(entries: readonly BlockEntry[], kind: BlockKind, id: string): BlockEntry[] {
  return entries.filter((e) => !same(e, kind, id));
}

export function withEnabled(entries: readonly BlockEntry[], kind: BlockKind, id: string, enabled: boolean): BlockEntry[] {
  return entries.map((e) => (same(e, kind, id) ? { ...e, enabled } : e));
}

/** Switch every entry of a kind; with no kind, every entry. */
export function withAllEnabled(entries: readonly BlockEntry[], kind: BlockKind | '', enabled: boolean): BlockEntry[] {
  return entries.map((e) => (kind === '' || e.kind === kind ? { ...e, enabled } : e));
}

export function isBlocked(entries: readonly BlockEntry[], kind: BlockKind, id: string): boolean {
  return entries.some((e) => e.enabled && same(e, kind, id));
}

/** What is known about a track for matching: every credited artist, the genres of its album. */
export interface TrackFacts {
  id: string;
  artistIds: readonly string[];
  genreIds: readonly string[];
}

/** True when an entry in force matches the track. */
export function blocks(entries: readonly BlockEntry[], track: TrackFacts): boolean {
  return entries.some(
    (e) =>
      e.enabled &&
      ((e.kind === 'track' && e.id === track.id) ||
        (e.kind === 'artist' && track.artistIds.includes(e.id)) ||
        (e.kind === 'genre' && track.genreIds.includes(e.id))),
  );
}

/** Entries of one kind, by name; the ones in force first when `activeFirst` is set. */
export function entriesOf(entries: readonly BlockEntry[], kind: BlockKind, activeFirst = false): BlockEntry[] {
  return entries
    .filter((e) => e.kind === kind)
    .sort((a, b) => (activeFirst && a.enabled !== b.enabled ? (a.enabled ? -1 : 1) : a.name.localeCompare(b.name)));
}

export interface BlockCount {
  /** In force. */
  on: number;
  total: number;
}

export function countOf(entries: readonly BlockEntry[], kind: BlockKind): BlockCount {
  const mine = entries.filter((e) => e.kind === kind);
  return { on: mine.filter((e) => e.enabled).length, total: mine.length };
}

const nouns: Record<BlockKind, [one: string, many: string]> = {
  track: ['song', 'songs'],
  artist: ['artist', 'artists'],
  genre: ['genre', 'genres'],
};

/** "3 artists", "1 song". */
export function countLabel(kind: BlockKind, n: number): string {
  return `${n} ${nouns[kind][n === 1 ? 0 : 1]}`;
}

/** "3 artists", or "2 of 3 artists" when some are switched off. */
export function countLine(kind: BlockKind, count: BlockCount): string {
  return count.on === count.total ? countLabel(kind, count.total) : `${count.on} of ${countLabel(kind, count.total)}`;
}

export const kindTitle: Record<BlockKind, string> = { genre: 'Genres', artist: 'Artists', track: 'Songs' };

/**
 * The line shown after something was added. `recommended`: an endless queue
 * (Flow, a mix) is playing, so the change shows at once; otherwise the list
 * only matters the next time Flow or a mix plays.
 */
export function addedNotice(kind: BlockKind, name: string, change: Pick<BlockChange, 'skipped' | 'removed'>, recommended: boolean): string {
  const what = kind === 'track' ? `"${name}"` : name;
  if (!recommended) {
    return kind === 'track'
      ? `${what} will not come up in Flow or mixes. It keeps playing here.`
      : `${what} will not come up in Flow or mixes. What you picked keeps playing.`;
  }
  const gone = change.removed > 0 ? ` ${countLabel('track', change.removed)} taken out of the queue.` : '';
  if (kind === 'track') return `${what} will not come up again.${gone}`;
  return `No more ${what} in Flow and mixes.${change.skipped ? ' Skipped.' : ''}${gone}`;
}

/** "2 genres, 3 artists and 1 song", in force; "" when nothing is. */
export function activeSummary(entries: readonly BlockEntry[]): string {
  const parts = BLOCK_KINDS.map((kind) => ({ kind, n: countOf(entries, kind).on }))
    .filter((p) => p.n > 0)
    .map((p) => countLabel(p.kind, p.n));
  if (parts.length <= 1) return parts[0] ?? '';
  return `${parts.slice(0, -1).join(', ')} and ${parts[parts.length - 1]}`;
}
