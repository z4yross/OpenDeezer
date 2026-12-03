/**
 * What the poster's album label can say about the playing track's album (FlowPoster.tsx): which album it is (so the
 * label can open it), how many tracks and how long, where this track sits, the year and the genres.
 *
 * The engine's tracks carry the album's name but not its id, and its album route sends the track list only (no
 * release date, record label or genre). So, live: the album is found by searching its name and artist, its tracks
 * give the count, the length and the place, and the genres come from the blocklist's options for the track (the
 * genres of its album). The year, a full release date and the record label are not known to the engine.
 */
import { api } from '../api/client';
import { isMock } from '../api/config';
import { findAlbum, getTrack } from './catalog';
import { mockGenresOf } from './mock';
import type { Load } from './source';
import type { Track } from './types';
import { blocklist } from '../state/blocklist';

export interface AlbumFacts {
  /** Album id, when found: the label opens the album. */
  id?: string;
  year?: number;
  tracks?: number;
  /** Seconds. */
  length?: number;
  /** 1-based place of the playing track. */
  place?: number;
  genres: string[];
}

const same = (a: string, b: string): boolean => a.trim().toLowerCase() === b.trim().toLowerCase();

function demoFacts(track: Track): AlbumFacts {
  const album = track.albumId ? findAlbum(track.albumId) : undefined;
  const genres = mockGenresOf(track.artistId).map((g) => g.name);
  if (!album) return { genres };
  const at = album.trackIds.indexOf(track.id);
  return {
    id: album.id,
    year: album.year,
    tracks: album.trackIds.length,
    length: album.trackIds.reduce((sum, id) => sum + getTrack(id).duration, 0),
    place: at >= 0 ? at + 1 : undefined,
    genres,
  };
}

async function liveFacts(track: Track, signal: AbortSignal): Promise<AlbumFacts> {
  const genresP = blocklist
    .options(track.id, signal)
    .then((o) => (o.genresKnown ? o.genres.map((g) => g.name) : []))
    .catch(() => [] as string[]);
  let id = track.albumId;
  if (!id && track.albumTitle) {
    const found = await api.search(`${track.albumTitle} ${track.artistName}`, signal).catch(() => null);
    const named = (found?.albums ?? []).filter((a) => same(a.name, track.albumTitle));
    const byArtist = named.find((a) => (a.artists ?? []).some((r) => r.id === track.artistId || same(r.name, track.artistName)));
    id = (byArtist ?? named[0])?.id;
  }
  const genres = await genresP;
  if (!id) return { genres };
  const tracks = await api.albumTracks(id, signal).catch(() => null);
  if (!tracks) return { id, genres };
  let at = tracks.findIndex((t) => t.id === track.id);
  if (at < 0) at = tracks.findIndex((t) => same(t.name, track.title));
  return {
    id,
    tracks: tracks.length,
    length: tracks.reduce((sum, t) => sum + Math.max(0, t.durationMs) / 1000, 0),
    place: at >= 0 ? at + 1 : undefined,
    genres,
  };
}

/** The facts for the playing track's album. Demo data answers at once. */
export function albumFacts(track: Track, signal: AbortSignal): Load<AlbumFacts> {
  return isMock ? demoFacts(track) : liveFacts(track, signal);
}
