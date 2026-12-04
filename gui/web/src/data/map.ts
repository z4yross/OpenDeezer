/** Engine wire shapes to the app's own types. Everything mapped is registered in the catalog. */
import type { ApiAlbum, ApiArtist, ApiEpisode, ApiEpisodeMark, ApiEpisodeProgress, ApiPlaylist, ApiPodcast, ApiTrack } from '../api/types';
import { getTrack, putAlbum, putArtist, putPlaylist, putTrack } from './catalog';
import { episodeProgress, formatDay, formatMinutes, mergeEpisodeMark, plural } from './format';
import type { Album, Artist, Playlist, PodcastEpisode, PodcastShow, Track } from './types';

/** Tracks as the engine sent them, to hand back unchanged when queueing. */
const wire = new Map<string, ApiTrack>();

export function toTrack(t: ApiTrack, kind: 'track' | 'episode' = t.kind === 'episode' ? 'episode' : 'track'): Track {
  // A queued episode row says so itself (a show's queue); handed back as it came, it keeps saying so.
  if (kind === 'track' || t.kind === 'episode') wire.set(t.id, t);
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
    // Absent unless the row came from a lane of a varied Flow; an empty value keeps what is known.
    lane: t.lane || undefined,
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
    ...(t.kind === 'episode' ? { kind: 'episode' as const } : {}),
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

/** `nbFans` is a popularity figure: kept as `fans` to rank search results, never shown. */
export function toArtist(a: ApiArtist): Artist {
  return putArtist({ id: a.id, name: a.name, cover: a.artworkUrl, closeTo: [], fans: a.nbFans > 0 ? a.nbFans : undefined });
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
    // The followed list and the chart carry no episode count.
    status: p.unavailable ? 'No longer on Deezer' : p.episodeCount > 0 ? plural(p.episodeCount, 'episode') : 'Podcast',
    link: `/podcasts/${encodeURIComponent(p.id)}`,
    description: p.description || undefined,
    fans: p.nbFans && p.nbFans > 0 ? p.nbFans : undefined,
    ...(p.unavailable ? { unavailable: true } : {}),
  };
}

/**
 * An episode as a row shows it. `show` fills in what an episode list leaves
 * out (the list of one show names neither the show nor, sometimes, the art);
 * `progress` is where the account stopped in it on Deezer, `mark` where this
 * machine stands in it (the engine's own record), when those are known.
 */
export function toEpisode(e: ApiEpisode, show?: PodcastShow, progress?: ApiEpisodeProgress, mark?: ApiEpisodeMark): PodcastEpisode {
  const durationMs = e.durationMs > 0 ? e.durationMs : (mark?.durationMs ?? 0);
  const where = mergeEpisodeMark(progress, mark);
  const at = where ? episodeProgress(durationMs, where.positionMs, where.played) : null;
  return {
    id: e.id,
    title: e.title,
    showTitle: e.podcastName || show?.title || '',
    showId: e.podcastId || show?.id || undefined,
    cover: e.artworkUrl || show?.cover || '',
    date: formatDay(e.releaseDate ?? '') || undefined,
    released: e.releaseDate || undefined,
    length: durationMs > 0 ? formatMinutes(durationMs / 1000) : '',
    durationMs: durationMs > 0 ? durationMs : undefined,
    progressLabel: at?.label,
    progress: at?.fraction,
    played: at?.fraction === 1,
    loadedAt: Date.now(),
  };
}
