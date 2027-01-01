/** Three colours sampled from a cover. They fill the backdrop letters. */
export type Inks = readonly [string, string, string];

export type CoverId = 'c1' | 'c2' | 'c3' | 'c4' | 'c5' | 'c6' | 'c7' | 'c8' | 'c9';

/**
 * What a cover is drawn from: one of the synthetic demo covers, an artwork
 * URL from the engine, or "" when there is none.
 */
export type CoverRef = CoverId | (string & {});

/*
 * Fields the engine cannot supply are optional. A screen leaves the matching
 * element out when the value is undefined; it never invents one.
 */

export interface Artist {
  id: string;
  name: string;
  cover: CoverRef;
  /** The listener's own numbers. Never popularity figures. */
  keptTracks?: number;
  plays?: number;
  firstHeard?: string;
  closeTo: string[];
  /** Deezer followers, when the engine says. Only ranks search results; never shown. */
  fans?: number;
}

export interface Album {
  id: string;
  title: string;
  artistId: string;
  artistName: string;
  year?: number;
  cover: CoverRef;
  inks?: Inks;
  trackIds: string[];
  /** Saved to the library. Undefined when the engine cannot tell. */
  kept?: boolean;
  format?: string;
  catalogue?: string;
  playedSince?: string;
}

export interface Track {
  id: string;
  title: string;
  artistId: string;
  artistName: string;
  /** Engine tracks carry the album name but no album id. */
  albumId?: string;
  albumTitle: string;
  /** Seconds. */
  duration: number;
  cover: CoverRef;
  /** Hand-set in the demo data; sampled from the artwork otherwise. */
  inks?: Inks;
  /** The listener's play count. */
  plays?: number;
  /** True when the listener has never heard this artist: "new to you". */
  isNew?: boolean;
  /** Why Flow sent it (long form, desktop). */
  reason?: string;
  /** Why Flow sent it (short form, mobile). */
  reasonShort?: string;
  /** The varied-Flow lane it came from ("Techno"). */
  lane?: string;
  /** A podcast episode: playing one makes its show the queue, oldest first. */
  kind?: 'track' | 'episode';
}

export interface Playlist {
  id: string;
  title: string;
  cover: CoverRef;
  /** Known tracks. Empty until the playlist has been opened. */
  trackIds: string[];
  /** Total length of the real playlist; the mock only carries a few tracks. */
  trackCount: number;
  note: string;
  /** Page that lists the tracks. Without one the tile plays the playlist. */
  link?: string;
}

export interface LyricLine {
  /** Second at which the line starts. */
  t: number;
  text: string;
}

export interface KeepGoingItem {
  kind: 'album' | 'playlist';
  id: string;
  note: string;
  noteShort: string;
}

/** A card in "Keep going": something to resume with one action. */
export interface KeepCard {
  key: string;
  title: string;
  cover: CoverRef;
  note: string;
  noteShort: string;
  link?: string;
  play: () => void;
}

export interface SentStation {
  id: string;
  title: string;
  note: string;
  noteShort: string;
  background: string;
  darkText: boolean;
  onMobile: boolean;
  trackIds: string[];
}

export type HistoryOutcome = 'playing' | 'kept' | 'skipped' | 'new' | '';

export interface HistoryEntry {
  /** Unique within the list. */
  key: string;
  time: string;
  trackId: string;
  source: string;
  outcome: HistoryOutcome;
}

export interface HistoryDay {
  label: string;
  summary: string;
  canReplay: boolean;
  entries: HistoryEntry[];
}

export interface LatelyEntry {
  trackId: string;
  note: string;
  noteShort: string;
}

export interface ChartEntry {
  rank: number;
  trackId: string;
  /** What the listener already knows about it; empty when nothing. */
  note: string;
}

export interface PodcastShow {
  id: string;
  title: string;
  cover: CoverRef;
  status: string;
  /** Where the tile leads. */
  link: string;
  /** What the show says about itself, when known. */
  description?: string;
  /** Deezer has disabled the show: it has no episodes any more. */
  unavailable?: boolean;
  /** Deezer followers, when the list says (search does). Only ranks search results; never shown. */
  fans?: number;
}

export interface PodcastEpisode {
  id: string;
  title: string;
  /** Name of the show; empty when the list did not say. */
  showTitle: string;
  /** The show, when the list names it: the row then links to it. */
  showId?: string;
  cover: CoverRef;
  /** "26 Dec 2023", when known. */
  date?: string;
  /** The release date as the engine gives it ("2023-12-26 18:16:52"), for ordering; when known. */
  released?: string;
  length: string;
  /** Milliseconds, when known. The engine wants it to start an episode. */
  durationMs?: number;
  /** Where the account stopped ("31 min left", "Played"). Absent when it never started or that cannot be told. */
  progressLabel?: string;
  /** 0..1 */
  progress?: number;
  /** Heard to the end, or marked played. */
  played?: boolean;
  /** When this copy was loaded (ms since the epoch): a mark set by hand later is newer than what it says. */
  loadedAt?: number;
}

export interface DownloadItem {
  id: string;
  title: string;
  detail: string;
  cover: CoverRef | null;
  state: string;
  size?: string;
  link?: string;
}

export interface OutputDevice {
  id: string;
  name: string;
  short: string;
}

export interface EqPreset {
  id: string;
  name: string;
}

/** Equalizer as the Sound screens show it. */
export interface EqState {
  presets: EqPreset[];
  presetId: string;
  /** Band labels, low to high. */
  bands: string[];
  /** Gain in dB for each band of the active curve, -12..12. */
  gains: number[];
  preampDb: number;
  enabled: boolean;
}

/** Playback settings shown under Settings > Sound. */
export interface SoundSettings {
  /** Engine scale: 0 = MP3 128, 1 = MP3 320, 2 = FLAC. */
  quality: number;
  /** Quality steps this account may pick. */
  qualities: number[];
  gapless: boolean;
  replayGain: boolean;
  /** Seconds. */
  crossfade: number;
  crossfadeMax: number;
  downloadDir: string;
  /** Lyrics from LRCLIB when Deezer has none or only unsynced ones. */
  lyricsFallback: boolean;
  /** Blend consecutive tracks on the beat when their tempos can be matched. */
  automix: boolean;
  /** False when the engine does not offer Automix; the switch is then not shown. */
  automixAvailable: boolean;
}
