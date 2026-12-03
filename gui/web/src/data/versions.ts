/**
 * "Versions": per song, which recording Flow and the mixes send
 * (docs/web-api.md, "Versions"). It is OpenDeezer's own list, kept by the
 * engine; nothing goes to the Deezer account.
 *
 * This file is the list as plain data: its shapes and the words the screens
 * use. No imports, so it runs under `node --test` as it is.
 */

export type VersionMode = 'prefer' | 'noCovers';

/** POST /api/versions `replace`: swap the engine's playing track, or only answer what replaces it. */
export type VersionReplace = 'engine' | 'answer';

/** The preference for one song. */
export interface VersionEntry {
  id: string;
  songKey: string;
  title: string;
  mode: VersionMode;
  /** The recording to play (mode "prefer"). */
  preferId?: string;
  /** The song's songwriters as the engine compares them; empty when Deezer files none. */
  composers: string[];
  enabled: boolean;
  /** RFC 3339. */
  addedAt: string;
  /** The preferred (or the source) recording: its artist and version label. */
  subtitle?: string;
  image?: string;
}

/** The list after a change, and what the change did to an endless queue. */
export interface VersionsChange {
  version: number;
  entries: VersionEntry[];
  /** Upcoming rows that got the preferred recording. */
  swapped: number;
  /** Upcoming rows taken out. */
  removed: number;
  /**
   * Asked with `replace`: the recording the new preference plays instead of
   * the track it was made on (absent when that track stays).
   */
  replacement?: VersionTrack | null;
  /** The engine's own playing track was swapped for `replacement`. */
  replaced?: boolean;
}

/** How a recording relates to the asked one. "" is the same title and nothing more known. */
export type VersionRelation = 'cover' | 'version' | '';

export interface VersionTrack {
  id: string;
  title: string;
  artistId: string;
  artist: string;
  album: string;
  image: string;
  durationMs: number;
  /** As Deezer names it, "(Live)". */
  version: string;
  /** Normalised, "live"; "" for the plain recording. */
  label: string;
  isrc?: string;
  composers: string[];
  composersKnown: boolean;
  relation: VersionRelation;
  /** One of its artists wrote the song. */
  original: boolean;
}

/** What the engine makes of one track (GET /api/tracks/{id}/versions). */
export interface TrackVersions {
  track: VersionTrack;
  songKey: string;
  /** A title like "Intro": nothing is linked by it. */
  generic: boolean;
  likely: 'cover' | 'version' | '';
  /** The songwriter's own recording, when `likely` is "cover". */
  original: VersionTrack | null;
  rule: VersionEntry | null;
  /** Null when asked for without candidates. */
  candidates: VersionTrack[] | null;
}

/** Strip the brackets Deezer puts around a version label: "(Live)" → "Live". */
export function labelText(version: string): string {
  return version.replace(/^[\s([{-]+|[\s)\]}]+$/g, '').trim();
}

/**
 * The words for a prominent "Versions" control on the playing track, or ""
 * when the track is not detected as a version and has no preference: the
 * control is then only in the track menu.
 */
export function versionsBadge(report: Pick<TrackVersions, 'likely' | 'rule' | 'track'> | undefined): string {
  if (!report) return '';
  if (report.rule?.enabled) return report.rule.mode === 'noCovers' ? 'No covers' : 'Preferred version';
  if (report.likely === 'cover') return 'Cover';
  if (report.likely === 'version') return labelText(report.track.version) || 'Other version';
  return '';
}

/** One line on what the playing track is, for the head of the menu. */
export function versionsLead(report: Pick<TrackVersions, 'likely' | 'original' | 'track' | 'generic'>): string {
  if (report.generic) return 'A title shared by many songs: versions are not looked for.';
  if (report.likely === 'cover' && report.original) return `A cover. ${report.original.artist} wrote and recorded it first.`;
  if (report.likely === 'cover') return 'A cover of someone else’s song.';
  if (report.likely === 'version') {
    const label = labelText(report.track.version);
    return label ? `${label} version by ${report.track.artist}.` : `Another version by ${report.track.artist}.`;
  }
  return `${report.track.artist}’s recording.`;
}

/** Can "No covers" tell a cover apart for this song? Only with songwriters. */
export const coversKnowable = (report: Pick<TrackVersions, 'track'>): boolean => report.track.composersKnown && report.track.composers.length > 0;

/** What an entry does, in a few words. */
export function entryLine(entry: VersionEntry): string {
  if (entry.mode === 'noCovers') return entry.subtitle ? `No covers · keeps ${entry.subtitle}` : 'No covers';
  return entry.subtitle ? `Prefers ${entry.subtitle}` : 'Prefers one recording';
}

/** The tag on a recording in the pick list. */
export function relationTag(t: Pick<VersionTrack, 'original' | 'relation' | 'label'>): string {
  if (t.original) return 'Original';
  if (t.relation === 'cover') return 'Cover';
  if (t.relation === 'version') return 'Version';
  return 'Same title';
}

/**
 * The answer to a change, for the notice. `nowPlaying` names the artist of
 * the recording that took the playing track's place, when one did.
 */
export function changeNotice(mode: VersionMode | 'any', title: string, change: Pick<VersionsChange, 'swapped' | 'removed'>, nowPlaying = ''): string {
  const queue = change.swapped + change.removed;
  const tail = queue > 0 ? ` ${queue} upcoming ${queue === 1 ? 'track was' : 'tracks were'} changed.` : '';
  const now = nowPlaying ? ` Now playing ${nowPlaying}’s recording.` : '';
  if (mode === 'any') return `Any version of ${title} plays again.`;
  if (mode === 'noCovers') return `No covers of ${title} in Flow and mixes.${now}${tail}`;
  return `Flow and mixes will play this version of ${title}.${now}${tail}`;
}

/** What "No covers of this song" does, under the option, for the track it is offered on. */
export function noCoversLine(report: Pick<TrackVersions, 'likely' | 'original'>, artist: string): string {
  if (report.likely === 'cover' && report.original) return `Switches to ${report.original.artist}’s recording now, and keeps covers out.`;
  return `Keeps ${artist} and the songwriters’ own recordings.`;
}

/** Newest first. */
export const newestVersions = (entries: VersionEntry[]): VersionEntry[] => [...entries].sort((a, b) => b.addedAt.localeCompare(a.addedAt));

/** The entry list with one entry put in (an entry about the same song replaced) — the demo keeps its list with it. */
export function withVersion(entries: VersionEntry[], next: VersionEntry): VersionEntry[] {
  const at = entries.findIndex((e) => e.songKey === next.songKey);
  if (at < 0) return [...entries, next];
  const out = [...entries];
  out[at] = { ...next, id: entries[at].id, addedAt: entries[at].addedAt };
  return out;
}
