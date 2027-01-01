/**
 * The engine, shaped as the screens load it. Parts the engine has no data for
 * are left out of the view (see the "Engine gaps" section of docs/web-api.md);
 * nothing here is made up to fill them.
 */
import { ApiError, api } from '../api/client';
import type { ApiEpisode, ApiEpisodeMark, ApiEpisodeProgress, ApiHistoryEntry, ApiHistoryStats } from '../api/types';
import { player } from '../state/player';
import { isDevice } from '../state/role';
import { findAlbum, findPlaylist, putAlbum, putPlaylist, putTrack } from './catalog';
import { formatAgo, formatMinutes, plural } from './format';
import { toAlbum, toArtist, toEpisode, toPlaylist, toShow, toTracks } from './map';
import type { AlbumView, DataSource } from './source';
import type { HistoryDay, PodcastShow, Track } from './types';
import { aboutLine } from '../build';

const QUALITY_NAMES = ['MP3 128', 'MP3 320', 'FLAC'];

/* ---------- small things remembered in this browser ---------- */

function readList<T>(key: string): T[] {
  try {
    const value = JSON.parse(window.localStorage.getItem(key) ?? '[]') as unknown;
    return Array.isArray(value) ? (value as T[]) : [];
  } catch {
    return [];
  }
}

function writeList<T>(key: string, items: T[]): void {
  try {
    window.localStorage.setItem(key, JSON.stringify(items));
  } catch {
    // Storage may be off; the list then lasts as long as the page.
  }
}

const SEARCHES_KEY = 'opendeezer.recentSearches';
const SHOWS_KEY = 'opendeezer.recentPodcasts';
let searches = readList<string>(SEARCHES_KEY).filter((s) => typeof s === 'string');
let shows = readList<PodcastShow>(SHOWS_KEY).filter((s) => s && typeof s.id === 'string');
/** Shows seen in a list (search, followed, the chart), so opening one knows its name and artwork at once. */
const seenShows = new Map<string, PodcastShow>();
const seen = (list: PodcastShow[]): PodcastShow[] => {
  list.forEach((show) => seenShows.set(show.id, show));
  return list;
};

/* ---------- helpers ---------- */

/** A secondary call that may fail without taking the screen with it. */
async function optional<T>(call: Promise<T>): Promise<T | null> {
  try {
    return await call;
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError') throw error;
    return null;
  }
}

/** History rows carry names only: no artwork, no length, no ids besides the track's. */
function fromHistory(entry: ApiHistoryEntry): Track {
  return putTrack({
    id: entry.trackId,
    title: entry.title,
    artistId: '',
    artistName: entry.artist,
    albumTitle: entry.album ?? '',
    duration: 0,
    cover: '',
  });
}

const isTrack = (entry: ApiHistoryEntry): boolean => entry.kind !== 'episode' && entry.trackId !== '';

function playsByTrack(stats: ApiHistoryStats | null): Map<string, number> {
  return new Map((stats?.topTracks ?? []).map((t) => [t.trackId, t.plays]));
}

function dayLabel(date: Date, today: Date): string {
  const start = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  const days = Math.round((start(today) - start(date)) / 86_400_000);
  if (days === 0) return 'Today';
  if (days === 1) return 'Yesterday';
  return date.toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long' });
}

function historyDays(entries: ApiHistoryEntry[]): HistoryDay[] {
  const now = new Date();
  const { kept, currentId, playing } = player.getState();
  const days: (HistoryDay & { seconds: number })[] = [];
  entries.filter(isTrack).forEach((entry, i) => {
    fromHistory(entry);
    const at = new Date(entry.startedAt * 1000);
    const label = dayLabel(at, now);
    let day = days[days.length - 1];
    if (!day || day.label !== label) days.push((day = { label, summary: '', canReplay: true, entries: [], seconds: 0 }));
    day.seconds += entry.durationPlayedSec;
    day.entries.push({
      key: `${entry.startedAt}-${entry.trackId}-${i}`,
      time: at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false }),
      trackId: entry.trackId,
      // The engine does not record where a track was played from.
      source: '',
      outcome: i === 0 && playing && entry.trackId === currentId ? 'playing' : kept.has(entry.trackId) ? 'kept' : '',
    });
  });
  return days.map(({ seconds, ...day }) => ({ ...day, summary: `${plural(day.entries.length, 'track')} · ${formatMinutes(seconds)}` }));
}

async function collection(
  kind: 'album' | 'playlist',
  id: string,
  signal: AbortSignal,
): Promise<AlbumView | null> {
  const wire = kind === 'album' ? await api.albumTracks(id, signal) : await api.playlistTracks(id, signal);
  // The engine sends track lists only. The header comes from wherever the listener found this
  // album or playlist; after a reload that is gone, and the first track fills in what it can.
  let tracks = toTracks(wire);
  const first = tracks[0];
  if (kind === 'album') {
    tracks = tracks.map((t) => putTrack({ ...t, albumId: id }));
    const known = findAlbum(id);
    if (!known && !first) return null;
    const album = putAlbum({
      id,
      title: known?.title || first?.albumTitle || 'Album',
      artistId: known?.artistId || first?.artistId || '',
      artistName: known?.artistName || first?.artistName || '',
      cover: known?.cover || first?.cover || '',
      trackIds: tracks.map((t) => t.id),
    });
    return {
      kind,
      id,
      title: album.title,
      cover: album.cover,
      by: album.artistName ? { name: album.artistName, link: album.artistId ? `/artist/${album.artistId}` : undefined } : undefined,
      facts: [],
      tracks,
    };
  }
  const known = findPlaylist(id);
  if (!known && !first) return null;
  const playlist = putPlaylist({
    id,
    title: known?.title || 'Playlist',
    cover: known?.cover || first?.cover || '',
    trackIds: tracks.map((t) => t.id),
    trackCount: tracks.length,
    note: known?.note ?? '',
    link: `/playlist/${encodeURIComponent(id)}`,
  });
  return { kind, id, title: playlist.title, cover: playlist.cover, facts: [], tracks };
}

interface EpisodeWhere {
  /** Where the account stopped in each episode it started, on Deezer. */
  progress: Map<string, ApiEpisodeProgress>;
  /** Where this machine stands in them (the engine's own record). */
  marks: Map<string, ApiEpisodeMark>;
}

/** Deezer's bookmarks and the engine's marks. Either may not answer; then it knows nothing. */
async function episodeWhere(signal: AbortSignal): Promise<EpisodeWhere> {
  const [progress, marks] = await Promise.all([optional(api.podcastProgress(signal)), optional(api.podcastMarks(signal))]);
  return {
    progress: new Map((progress ?? []).map((p) => [p.episode.id, p])),
    marks: new Map((marks ?? []).map((m) => [m.episodeId, m])),
  };
}

const NOWHERE: EpisodeWhere = { progress: new Map(), marks: new Map() };

const episode = (e: ApiEpisode, where: EpisodeWhere) => toEpisode(e, undefined, where.progress.get(e.id), where.marks.get(e.id));

/* ---------- the source ---------- */

export const liveSource: DataSource = {
  async home(signal) {
    // /api/home also carries global charts; Home only shows what is the listener's own.
    // The listening history stays with the computer: a joined device does not ask for it.
    const [home, recent] = await Promise.all([api.home(signal), isDevice() ? null : optional(api.history(40, signal))]);
    const now = Date.now();
    const seen = new Set<string>();
    const lately = (recent ?? [])
      .filter(isTrack)
      .filter((entry) => !seen.has(entry.trackId) && seen.add(entry.trackId))
      .slice(0, 6)
      .map((entry) => {
        fromHistory(entry);
        const ago = formatAgo(entry.startedAt * 1000, now);
        return { trackId: entry.trackId, note: ago, noteShort: ago.replace(' ago', '') };
      });
    return {
      // The first few playlists; all of them are under Kept.
      keepGoing: (home.playlists ?? []).slice(0, 6).map(toPlaylist).map((p) => ({
        key: p.id,
        title: p.title,
        cover: p.cover,
        note: p.note,
        noteShort: plural(p.trackCount, 'track'),
        link: p.link,
        play: () => player.play({ kind: 'playlist', id: p.id, label: p.title }),
      })),
      // One Flow, no moods: the engine has nothing else to send.
      stations: [
        { id: 'flow', title: 'Flow', note: 'Music picked for you', noteShort: 'Picked for you', background: '#ffffff', darkText: true, onMobile: true },
      ],
      lately,
    };
  },

  flowMoods: () => [{ id: 'flow', label: 'Flow' }],

  async search(query, signal) {
    const [found, podcasts] = await Promise.all([api.search(query, signal), optional(api.searchPodcasts(query, signal))]);
    const showList = seen((podcasts?.podcasts ?? []).map(toShow));
    return {
      artists: (found.artists ?? []).map(toArtist),
      tracks: toTracks(found.tracks ?? []),
      albums: (found.albums ?? []).map(toAlbum),
      playlists: (found.playlists ?? []).map(toPlaylist),
      podcasts: showList,
      // An episode without a title cannot be told from the next one.
      episodes: (podcasts?.episodes ?? []).filter((e) => e.title !== '').map((e) => toEpisode(e)),
    };
  },

  recentSearches: () => searches,

  rememberSearch(query) {
    const q = query.trim();
    if (q.length < 2) return;
    searches = [q, ...searches.filter((s) => s.toLowerCase() !== q.toLowerCase())].slice(0, 6);
    writeList(SEARCHES_KEY, searches);
  },

  album: (id, signal) => collection('album', id, signal),
  playlist: (id, signal) => collection('playlist', id, signal),

  async artist(id, signal) {
    const [page, stats] = await Promise.all([api.artist(id, signal), isDevice() ? null : optional(api.historyStats(0, signal))]);
    const artist = toArtist(page.artist);
    const top = toTracks(page.top ?? []);
    const ids = top.map((t) => t.id);
    // Deezer's own play counts are not available; the local history is the only count there is.
    const local = (stats?.topArtists ?? []).find((a) => a.artist.toLowerCase() === artist.name.toLowerCase());
    return {
      artist,
      facts: local ? `Played ${plural(local.plays, 'time')} on this computer` : undefined,
      topTitle: 'Top tracks',
      top: top.slice(0, 5),
      primary: { label: 'Play', play: () => player.playQueue(ids, 0, artist.name) },
      shuffle: { label: 'Shuffle', play: () => player.play({ kind: 'artist', id, label: artist.name, shuffle: true }) },
      albums: (page.albums ?? []).map(toAlbum),
      related: (page.related ?? []).map(toArtist).map((a) => ({ id: a.id, name: a.name })),
    };
  },

  async kept(signal) {
    const [liked, lists] = await Promise.all([api.likedTracks(signal), api.playlists(signal)]);
    const playlists = lists.map(toPlaylist);
    // No saved albums, followed artists or podcast subscriptions in the engine: those tabs do not exist here.
    return {
      tabs: [
        { id: 'liked', label: `Liked songs · ${liked.length}` },
        { id: 'playlists', label: `Playlists · ${playlists.length}` },
        // Downloads are made by the computer's own window.
        ...(isDevice() ? [] : [{ id: 'downloads' as const, label: 'Downloads' }]),
      ],
      defaultTab: 'liked',
      liked: toTracks(liked),
      likedLine: plural(liked.length, 'liked song'),
      playlists,
      playlistsLine: plural(playlists.length, 'playlist'),
      downloadsLine: 'Downloads started in this session',
    };
  },

  async charts(_tab, signal) {
    const [charts, stats] = await Promise.all([api.charts(signal), isDevice() ? null : optional(api.historyStats(0, signal))]);
    const plays = playsByTrack(stats);
    const { kept } = player.getState();
    return {
      // Global charts only: no countries, no genres.
      tabs: ['Worldwide'],
      line: 'Top tracks worldwide · what you already know is marked',
      entries: toTracks(charts.tracks ?? []).map((track, i) => {
        const count = plays.get(track.id);
        return { rank: i + 1, trackId: track.id, note: kept.has(track.id) ? 'you kept it' : count ? `played ${plural(count, 'time')}` : '' };
      }),
      canMix: false,
    };
  },

  async podcasts(signal) {
    // Three lists from three places (see "Podcast library" in docs/web-api.md); one failing leaves the others.
    const calls = [api.followedPodcasts(signal), api.latestEpisodes(signal), api.popularPodcasts(signal)] as const;
    const [followed, latest, popular] = await Promise.all([optional(calls[0]), optional(calls[1]), optional(calls[2])]);
    // Nothing at all answered: that is an error to show and retry, not three empty lists.
    if (!followed && !latest && !popular) await calls[2];
    const where = latest && latest.length > 0 ? await episodeWhere(signal) : NOWHERE;
    return {
      followed: followed && seen(followed.map(toShow)),
      // An episode whose lookup failed comes back with an id and a date only: nothing to show or play.
      latest: latest && latest.filter((e) => e.title !== '').map((e) => toEpisode(e, undefined, where.progress.get(e.id), where.marks.get(e.id))),
      popular: popular && seen(popular.map(toShow)),
    };
  },

  async podcastNextUp(signal) {
    // Slower than the rest of the screen (the engine reads each show's list), so it loads on its own.
    const [next, where] = await Promise.all([optional(api.podcastNextUp(signal)), episodeWhere(signal)]);
    return next && next.map((n) => ({ showId: n.podcastId, episode: episode(n.episode, where), state: n.state }));
  },

  async podcastShow(showId, signal) {
    const [wire, info, followed, where] = await Promise.all([
      api.podcastEpisodes(showId, signal),
      optional(api.podcast(showId, signal)),
      optional(api.followedPodcasts(signal)),
      episodeWhere(signal),
    ]);
    const mine = followed?.find((p) => p.id === showId);
    const known = (info && toShow(info.podcast)) ?? (mine && toShow(mine)) ?? seenShows.get(showId) ?? shows.find((s) => s.id === showId);
    const episodes = wire.map((e) => toEpisode(e, known, where.progress.get(e.id), where.marks.get(e.id)));
    const show: PodcastShow = {
      id: showId,
      title: known?.title || 'Podcast',
      cover: known?.cover || episodes[0]?.cover || '',
      status: plural(episodes.length, 'episode'),
      link: `/podcasts/${encodeURIComponent(showId)}`,
      description: known?.description,
    };
    if (known) {
      // Remembered in this browser, so a reload still has a name and a picture when the show cannot be looked up.
      shows = [show, ...shows.filter((s) => s.id !== showId)].slice(0, 12);
      writeList(SHOWS_KEY, shows);
    }
    // A disabled show has no episodes; the engine names the show that likely replaced it (docs/web-api.md).
    const unavailable = info ? !info.available : mine?.unavailable;
    const replacement = info?.replacement && toShow(info.replacement);
    return {
      show,
      followed: followed ? mine !== undefined : undefined,
      episodes,
      unavailable,
      replacement,
      replacementFollowed: replacement && followed ? followed.some((p) => p.id === replacement.id) : undefined,
    };
  },

  async setPodcastFollowed(showId, followed) {
    await api.setPodcastFollowed(showId, followed);
  },

  async setEpisodePlayed(episodeId, played) {
    await api.setEpisodePlayed(episodeId, played);
  },

  async history(signal) {
    return {
      // "Skipped" and "new to you" are not recorded by the engine.
      filters: [
        { id: 'all', label: 'Everything' },
        { id: 'kept', label: 'Kept' },
      ],
      days: historyDays(await api.history(300, signal)),
    };
  },

  async lyrics(trackId, signal) {
    try {
      const lyrics = await api.lyrics(trackId, signal);
      const synced = lyrics.isSynced ? (lyrics.synced ?? []) : [];
      const { source } = lyrics;
      if (synced.length > 0) return { lines: synced.map((line) => ({ t: line.timeMs / 1000, text: line.text })), plain: null, source };
      const plain = lyrics.plain.split(/\r?\n/).map((line) => line.trim());
      return { lines: null, plain: plain.some(Boolean) ? plain : null, source };
    } catch (error) {
      // A track without lyrics is answered with an error; that is "no lyrics", not a broken screen.
      if (error instanceof ApiError && !error.unreachable && !error.unauthorized) return { lines: null, plain: null };
      throw error;
    }
  },

  async downloads(signal) {
    const settings = await api.settings(signal);
    return {
      chips: [`Folder: ${settings.downloadDir}`, `Quality: ${QUALITY_NAMES[settings.quality] ?? settings.quality}`],
    };
  },

  async about(signal) {
    const { version } = await api.version(signal);
    return aboutLine(version);
  },
};
