/** Engine wire shapes to the app's own types. Everything mapped is registered in the catalog. */
import type { ApiAlbum, ApiArtist, ApiEpisode, ApiPlaylist, ApiPodcast, ApiTrack } from '../api/types';
import { getTrack, putAlbum, putArtist, putPlaylist, putTrack } from './catalog';
import { formatMinutes, plural } from './format';
import type { Album, Artist, Playlist, PodcastEpisode, PodcastShow, Track } from './types';

/** Tracks as the engine sent them, to hand back unchanged when queueing. */
const wire = new Map<string, ApiTrack>();

export function toTrack(t: ApiTrack, kind: 'track' | 'episode' = 'track'): Track {
  if (kind === 'track') wire.set(t.id, t);
  const lead = t.artists?.[0];
  return putTrack({
    id: t.id,
    title: t.name,
    artistId: t.artistId || lead?.id || '',
    artistName: t.artistLine || lead?.name || '',
    albumTitle: t.albumName,
    duration: Math.max(0, t.durationMs) / 1000,
    cover: t.artworkUrl,
    kind,
  });
}

export const toTracks = (tracks: ApiTrack[]): Track[] => tracks.map((t) => toTrack(t));

/** The body the engine expects for a track: its own object when known, else what the app has. */
export function wireTrack(id: string): ApiTrack {
  const known = wire.get(id);
  if (known) return known;
  const t = getTrack(id);
  return {
    id,
    name: t.title,
    durationMs: Math.round(t.duration * 1000),
    artists: t.artistId ? [{ id: t.artistId, name: t.artistName }] : null,
    artistLine: t.artistName,
    artistId: t.artistId,
    albumName: t.albumTitle,
    artworkUrl: t.cover,
    explicit: false,
  };
}

export function toAlbum(a: ApiAlbum): Album {
  const lead = a.artists?.[0];
  return putAlbum({
    id: a.id,
    title: a.name,
    artistId: lead?.id ?? '',
    artistName: (a.artists ?? []).map((artist) => artist.name).join(', '),
    cover: a.artworkUrl,
    trackIds: [],
  });
}

/** `nbFans` is a popularity figure and is left behind on purpose. */
export function toArtist(a: ApiArtist): Artist {
  return putArtist({ id: a.id, name: a.name, cover: a.artworkUrl, closeTo: [] });
}

export function toPlaylist(p: ApiPlaylist): Playlist {
  return putPlaylist({
    id: p.id,
    title: p.name,
    cover: p.artworkUrl,
    trackIds: [],
    trackCount: p.trackCount,
    note: `Playlist · ${plural(p.trackCount, 'track')}`,
    link: `/playlist/${encodeURIComponent(p.id)}`,
  });
}

export function toShow(p: ApiPodcast): PodcastShow {
  return {
    id: p.id,
    title: p.name,
    cover: p.artworkUrl,
    status: p.episodeCount > 0 ? plural(p.episodeCount, 'episode') : 'Podcast',
    link: `/podcasts/${encodeURIComponent(p.id)}`,
  };
}

export function toEpisode(e: ApiEpisode, show?: PodcastShow): PodcastEpisode {
  const date = e.releaseDate ? e.releaseDate.slice(0, 10) : '';
  return {
    id: e.id,
    title: e.title,
    showTitle: [e.podcastName || show?.title || '', date].filter(Boolean).join(' · '),
    cover: e.artworkUrl || show?.cover || '',
    length: e.durationMs > 0 ? formatMinutes(e.durationMs / 1000) : '',
    durationMs: e.durationMs > 0 ? e.durationMs : undefined,
  };
}
