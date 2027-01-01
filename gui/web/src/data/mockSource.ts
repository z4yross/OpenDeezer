/** The demo data, shaped as the screens load it. Everything answers at once. */
import { player } from '../state/player';
import { isDevice } from '../state/role';
import { albumOf, artistOf, findAlbum, findArtist, findPlaylist, getTrack, putTrack } from './catalog';
import {
  albums,
  artists,
  chartTabs,
  charts,
  downloadUsage,
  downloads,
  flowMoods,
  history,
  keepGoing,
  keptAlbumIds,
  lately,
  library,
  lyrics,
  playlists,
  podcastEpisodes,
  podcastPositions,
  podcastShows,
  popularPodcasts,
  stations,
  tracks,
} from './mock';
import { episodeProgress, plural } from './format';
import { nextUp } from './nextUp';
import type { AlbumView, DataSource } from './source';
import type { Album, KeepCard, PodcastEpisode } from './types';

const recent = ['Ines Varga', 'Halden', 'Ceniza', 'Low Tide'];

/** Resume where the listener left off: the playing track if it is in there, else the top. */
function resume(trackIds: string[], title: string): void {
  const current = player.getState().currentId;
  if (trackIds.includes(current)) return player.playTrack(current);
  player.playQueue(trackIds, 0, title);
}

function keepCard(item: (typeof keepGoing)[number]): KeepCard {
  const album = item.kind === 'album' ? findAlbum(item.id) : undefined;
  const entry = album ?? findPlaylist(item.id)!;
  return {
    key: item.id,
    title: entry.title,
    cover: entry.cover,
    note: item.note,
    noteShort: item.noteShort,
    link: album ? `/album/${album.id}` : undefined,
    play: () => resume(entry.trackIds, entry.title),
  };
}

function albumView(album: Album): AlbumView {
  const facts: AlbumView['facts'] = [];
  if (album.year !== undefined) facts.push({ text: String(album.year) });
  if (album.format) facts.push({ text: album.format, wide: true });
  if (album.catalogue) facts.push({ text: album.catalogue, wide: true });
  return {
    kind: 'album',
    id: album.id,
    title: album.title,
    cover: album.cover,
    by: { name: album.artistName, link: `/artist/${album.artistId}` },
    facts,
    tracks: album.trackIds.map(getTrack),
    kept: album.kept,
    playedSince: album.playedSince,
  };
}

/** Follows last as long as the page; the demo starts with every show of its own list. */
const followedShows = new Set(podcastShows.map((show) => show.id));

// Episodes play through the same player as tracks, which looks them up by id.
podcastEpisodes.forEach((episode) =>
  putTrack({
    id: episode.id,
    title: episode.title,
    artistId: '',
    artistName: episode.showTitle,
    albumTitle: '',
    duration: (episode.durationMs ?? 0) / 1000,
    cover: episode.cover,
    kind: 'episode',
  }),
);

/** A demo episode with where the account stands in it (marks last as long as the page). */
function withProgress(episode: PodcastEpisode): PodcastEpisode {
  const where = podcastPositions[episode.id];
  const at = where ? episodeProgress(episode.durationMs ?? 0, where.positionMs, where.played) : null;
  return { ...episode, progressLabel: at?.label, progress: at?.fraction, played: at?.fraction === 1, loadedAt: Date.now() };
}

export const mockSource: DataSource = {
  home: () => ({
    keepGoing: keepGoing.map(keepCard),
    stations,
    lately,
    keptClose: keptAlbumIds.map((id) => findAlbum(id)!),
  }),

  flowMoods: () => flowMoods,

  search(query) {
    const q = query.trim().toLowerCase();
    const has = (...fields: string[]) => fields.some((f) => f.toLowerCase().includes(q));
    return {
      artists: artists.filter((a) => has(a.name)),
      tracks: tracks.filter((t) => has(t.title, artistOf(t).name, albumOf(t).title)),
      albums: albums.filter((a) => has(a.title, a.artistName)),
      playlists: playlists.filter((p) => has(p.title)),
      podcasts: [...podcastShows, ...popularPodcasts].filter((p) => has(p.title)),
      episodes: podcastEpisodes.filter((e) => has(e.title, e.showTitle)).map(withProgress),
    };
  },

  recentSearches: () => recent,
  rememberSearch: () => {},

  album(id) {
    const album = findAlbum(id);
    return album ? albumView(album) : null;
  },

  playlist(id) {
    const playlist = findPlaylist(id);
    if (!playlist) return null;
    return { kind: 'playlist', id, title: playlist.title, cover: playlist.cover, facts: [], tracks: playlist.trackIds.map(getTrack) };
  },

  artist(id) {
    const artist = findArtist(id);
    if (!artist) return null;
    const mine = tracks.filter((t) => t.artistId === id);
    const all = mine.map((t) => t.id);
    const keptTracks = artist.keptTracks ?? 0;
    const plays = artist.plays ?? 0;
    return {
      artist,
      facts:
        keptTracks > 0
          ? `You kept ${plural(keptTracks, 'track')} · played ${plural(plays, 'time')} · first heard in ${artist.firstHeard}`
          : `New to you · played ${plural(plays, 'time')} · first heard ${artist.firstHeard}`,
      topTitle: 'Most played by you',
      top: [...mine].sort((a, b) => (b.plays ?? 0) - (a.plays ?? 0)).slice(0, 5),
      primary: {
        label: 'Play what I kept',
        play: () => {
          const kept = all.filter((trackId) => player.getState().kept.has(trackId));
          player.playQueue(kept.length ? kept : all, 0, artist.name);
        },
      },
      shuffle: { label: 'Shuffle all', play: () => player.play({ kind: 'artist', id, label: artist.name, shuffle: true }) },
      albums: albums.filter((a) => a.artistId === id).sort((a, b) => (b.year ?? 0) - (a.year ?? 0)),
      related: artist.closeTo.map((otherId) => ({ id: otherId, name: findArtist(otherId)!.name })),
    };
  },

  kept: () => ({
    tabs: [
      { id: 'liked', label: `Liked songs · ${library.likedSongs}` },
      { id: 'playlists', label: `Playlists · ${library.playlists}` },
      { id: 'albums', label: `Albums · ${library.albums}` },
      { id: 'artists', label: `Artists · ${library.artists}` },
      { id: 'podcasts', label: `Podcasts · ${library.podcasts}` },
      // As with the engine: downloads are the computer's own (`?mock=1&as=device` shows the device's view).
      ...(isDevice() ? [] : [{ id: 'downloads' as const, label: `Downloads · ${library.downloads}` }]),
    ],
    defaultTab: 'albums',
    likedLine: `${library.likedSongs} liked songs · showing the latest`,
    playlists,
    playlistsLine: `${library.playlists} playlists`,
    sortLine: 'Sort: last played · Grid',
    albums: { items: keptAlbumIds.map((id) => findAlbum(id)!), line: `${library.albums} albums · ${library.albumsLength}` },
    artists: { items: artists, line: `${library.artists} artists · showing the ones you play most`, sortLine: 'Sort: most played' },
    podcasts: { items: podcastShows.slice(0, library.podcasts), line: `${library.podcasts} shows kept` },
    downloadsLine: `${library.downloads} albums and playlists · ${downloadUsage.used}`,
  }),

  charts(tab) {
    // The demo has one list; other tabs show it in a different order.
    const offset = Math.max(0, chartTabs.indexOf(tab)) * 3;
    return {
      tabs: chartTabs,
      line: 'Top tracks this week · what you already know is marked',
      entries: charts.map((entry, i) => ({ ...charts[(i + offset) % charts.length], rank: entry.rank })),
      canMix: true,
    };
  },

  podcasts: () => ({
    followed: podcastShows.filter((show) => followedShows.has(show.id)),
    latest: podcastEpisodes.filter((episode) => followedShows.has(episode.showId ?? '')).slice(0, 6).map(withProgress),
    popular: popularPodcasts,
  }),

  podcastShow(id) {
    const show = [...podcastShows, ...popularPodcasts].find((s) => s.id === id);
    if (!show) return null;
    const episodes = podcastEpisodes.filter((episode) => episode.showId === id).map(withProgress);
    return { show: { ...show, status: plural(episodes.length, 'episode') }, followed: followedShows.has(id), episodes };
  },

  podcastNextUp: () =>
    podcastShows
      .filter((show) => followedShows.has(show.id))
      .flatMap((show) => {
        const pick = nextUp(podcastEpisodes.filter((episode) => episode.showId === show.id).map(withProgress));
        return pick ? [{ showId: show.id, episode: pick.episode, state: pick.state }] : [];
      }),

  async setPodcastFollowed(id, followed) {
    if (followed) followedShows.add(id);
    else followedShows.delete(id);
  },

  async setEpisodePlayed(id, played) {
    podcastPositions[id] = { positionMs: played ? (podcastPositions[id]?.positionMs ?? 0) : 0, played };
  },

  history: () => ({
    filters: [
      { id: 'all', label: 'Everything' },
      { id: 'kept', label: 'Kept' },
      { id: 'skipped', label: 'Skipped' },
      { id: 'new', label: 'New to you' },
    ],
    days: history,
  }),

  lyrics: (trackId) => ({ lines: lyrics[trackId] ?? null, plain: null }),

  downloads: () => ({
    usage: downloadUsage,
    items: downloads,
    chips: [`Folder: ${downloadUsage.folder}`, 'Download what I keep: on', `Quality: ${downloadUsage.quality}`],
  }),

  about: () =>
    'This build is a front-end shell running on demo data; it is not connected to the engine.',
};
