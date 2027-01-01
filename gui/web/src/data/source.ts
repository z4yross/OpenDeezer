/**
 * What every screen loads, as one interface with two implementations: the
 * engine (liveSource.ts) and the demo data (mockSource.ts).
 *
 * Views carry optional parts. Where the engine has nothing for something the
 * design shows (saved albums, Flow moods, play counts from Deezer...), the
 * engine source leaves that part out and the screen does not render it.
 */
import type {
  Album,
  Artist,
  ChartEntry,
  DownloadItem,
  HistoryDay,
  KeepCard,
  LatelyEntry,
  LyricLine,
  Playlist,
  PodcastEpisode,
  PodcastShow,
  SentStation,
  Track,
} from './types';
import type { NextUpState } from './nextUp';

/** Demo data answers at once; the engine answers with a promise. */
export type Load<T> = T | Promise<T>;

export interface HomeView {
  keepGoing: KeepCard[];
  stations: Omit<SentStation, 'trackIds'>[];
  lately: LatelyEntry[];
  /** Saved albums. Absent when the library has none to offer. */
  keptClose?: Album[];
}

export interface SearchView {
  artists: Artist[];
  tracks: Track[];
  albums: Album[];
  playlists: Playlist[];
  podcasts: PodcastShow[];
  /** Episodes that match, in Deezer's order. */
  episodes: PodcastEpisode[];
}

/** An album or a playlist page. */
export interface AlbumView {
  kind: 'album' | 'playlist';
  id: string;
  title: string;
  cover: string;
  by?: { name: string; link?: string };
  /** Year, format, catalogue number: whatever is known besides count and length. */
  facts: { text: string; wide?: boolean }[];
  tracks: Track[];
  /** Saved to the library; undefined when that cannot be told (no "Keep album" control then). */
  kept?: boolean;
  playedSince?: string;
}

export interface ArtistView {
  artist: Artist;
  /** The listener's own numbers, when there are any. */
  facts?: string;
  topTitle: string;
  top: Track[];
  /** Label of the main button and what it plays. */
  primary: { label: string; play: () => void };
  shuffle: { label: string; play: () => void };
  albums: Album[];
  related: { id: string; name: string }[];
}

export interface KeptTabInfo {
  id: 'liked' | 'playlists' | 'albums' | 'artists' | 'podcasts' | 'downloads';
  label: string;
}

export interface KeptView {
  tabs: KeptTabInfo[];
  defaultTab: KeptTabInfo['id'];
  /** The liked list. Absent in the demo, where it follows the hearts on screen. */
  liked?: Track[];
  likedLine: string;
  playlists: Playlist[];
  playlistsLine: string;
  /** Right-hand note of the sub-line ("Sort: last played"), when sorting exists. */
  sortLine?: string;
  albums?: { items: Album[]; line: string };
  artists?: { items: Artist[]; line: string; sortLine: string };
  podcasts?: { items: PodcastShow[]; line: string };
  downloadsLine: string;
}

export interface ChartsView {
  tabs: string[];
  line: string;
  entries: ChartEntry[];
  /** "Start a mix from this" exists. */
  canMix: boolean;
}

/** The Podcasts screen. A part that could not be loaded is null; the others still show. */
export interface PodcastsView {
  /** Shows the account follows. */
  followed: PodcastShow[] | null;
  /** Newest episodes of the followed shows. */
  latest: PodcastEpisode[] | null;
  /** Deezer's podcast chart. */
  popular: PodcastShow[] | null;
}

/** The episode to go on with in one followed show. */
export interface PodcastNextUp {
  showId: string;
  episode: PodcastEpisode;
  state: NextUpState;
}

/** One show and its episodes. */
export interface PodcastShowView {
  show: PodcastShow;
  /** Undefined when that cannot be told: there is no follow control then. */
  followed?: boolean;
  episodes: PodcastEpisode[];
  /** Deezer has disabled the show; undefined when that cannot be told. */
  unavailable?: boolean;
  /** For a disabled show: an available show of the same title, likely its new feed. */
  replacement?: PodcastShow;
  /** Whether the account follows the replacement; undefined when that cannot be told. */
  replacementFollowed?: boolean;
}

export interface HistoryView {
  filters: { id: 'all' | 'kept' | 'skipped' | 'new'; label: string }[];
  days: HistoryDay[];
}

export interface LyricsView {
  /** Timed lines, when the lyrics are synced. */
  lines: LyricLine[] | null;
  /** Untimed text, when that is all there is. */
  plain: string[] | null;
  /** Where the lyrics come from, when the engine says: LRCLIB is credited under them. */
  source?: 'deezer' | 'lrclib';
}

export interface DownloadsView {
  usage?: { used: string; detail: string; fraction: number };
  /** Absent when the list comes from this session's own downloads. */
  items?: DownloadItem[];
  chips: string[];
}

export interface DataSource {
  home(signal: AbortSignal): Load<HomeView>;
  flowMoods(): { id: string; label: string }[];
  search(query: string, signal: AbortSignal): Load<SearchView>;
  recentSearches(): string[];
  rememberSearch(query: string): void;
  album(id: string, signal: AbortSignal): Load<AlbumView | null>;
  playlist(id: string, signal: AbortSignal): Load<AlbumView | null>;
  artist(id: string, signal: AbortSignal): Load<ArtistView | null>;
  kept(signal: AbortSignal): Load<KeptView>;
  charts(tab: string, signal: AbortSignal): Load<ChartsView>;
  podcasts(signal: AbortSignal): Load<PodcastsView>;
  podcastShow(id: string, signal: AbortSignal): Load<PodcastShowView | null>;
  /** For each followed show, the episode to go on with; null when that could not be loaded. */
  podcastNextUp(signal: AbortSignal): Load<PodcastNextUp[] | null>;
  /** Follow or stop following a show. Rejects when it did not happen. */
  setPodcastFollowed(id: string, followed: boolean): Promise<void>;
  /** Mark an episode played, or unplayed (back to the start), on this machine. Rejects when it did not happen. */
  setEpisodePlayed(id: string, played: boolean): Promise<void>;
  history(signal: AbortSignal): Load<HistoryView>;
  lyrics(trackId: string, signal: AbortSignal): Load<LyricsView>;
  downloads(signal: AbortSignal): Load<DownloadsView>;
  about(signal: AbortSignal): Load<string>;
}
