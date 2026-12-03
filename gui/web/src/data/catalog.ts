/**
 * Everything the app has seen so far, by id. Screens render rows from ids, so
 * whatever lists a track (a search, the queue, the history) registers it here
 * first. The demo data fills it once at start-up; the engine fills it as
 * responses arrive.
 */
import type { Album, Artist, Playlist, Track } from './types';

const tracks = new Map<string, Track>();
const albums = new Map<string, Album>();
const artists = new Map<string, Artist>();
const playlists = new Map<string, Playlist>();

/** Stands in while nothing is loaded in the player. */
export const IDLE_TRACK: Track = {
  id: '',
  title: 'Nothing playing yet',
  artistId: '',
  artistName: '',
  albumTitle: '',
  duration: 0,
  cover: '',
};

/** Keep what is already known when a sparser copy arrives (history rows carry no artwork or length). */
function merge<T extends object>(known: T | undefined, next: T): T {
  if (!known) return next;
  const before = known as Record<string, unknown>;
  let out: Record<string, unknown> | null = null;
  for (const [key, value] of Object.entries(next)) {
    const empty = value === undefined || value === '' || value === 0 || (Array.isArray(value) && value.length === 0);
    if (empty && before[key] !== undefined) continue;
    if (same(before[key], value)) continue;
    out ??= { ...before };
    out[key] = value;
  }
  // The same object comes back when nothing changed, so React sees no change either.
  return (out ?? known) as T;
}

function same(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((item, i) => item === b[i]);
}

export function putTrack(track: Track): Track {
  const merged = merge(tracks.get(track.id), track);
  tracks.set(track.id, merged);
  return merged;
}
export function putAlbum(album: Album): Album {
  const merged = merge(albums.get(album.id), album);
  albums.set(album.id, merged);
  return merged;
}
export function putArtist(artist: Artist): Artist {
  const merged = merge(artists.get(artist.id), artist);
  artists.set(artist.id, merged);
  return merged;
}
export function putPlaylist(playlist: Playlist): Playlist {
  const merged = merge(playlists.get(playlist.id), playlist);
  playlists.set(playlist.id, merged);
  return merged;
}

export function getTrack(id: string): Track {
  return tracks.get(id) ?? (id === '' ? IDLE_TRACK : { ...IDLE_TRACK, id, title: 'Unknown track' });
}
export const findAlbum = (id: string): Album | undefined => albums.get(id);
export const findArtist = (id: string): Artist | undefined => artists.get(id);
export const findPlaylist = (id: string): Playlist | undefined => playlists.get(id);

export const artistOf = (track: Track): { id: string; name: string } => ({ id: track.artistId, name: track.artistName });

/** The track's album. Without an album id there is a title to show but nothing to link to. */
export function albumOf(track: Track): { id?: string; title: string; year?: number; format?: string } {
  const album = track.albumId ? albums.get(track.albumId) : undefined;
  return album ?? { title: track.albumTitle };
}

