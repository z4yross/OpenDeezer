/**
 * What the poster can say about the playing track's album (FlowPoster.tsx): which album it is (so the label can
 * open it), when it came out and on which label, how many tracks and how long, where this track sits, the genres,
 * and a line from Wikipedia worth telling.
 *
 * Live, the engine's album facts route (GET /api/tracks/{id}/album-facts) gives the album id, the release date,
 * the record label, the count, the length, the genres and the fun fact; the album's track list then gives the
 * track's place. When the route knows nothing (an older engine, Deezer not answering), the album is found by
 * searching its name and artist, and the genres come from the blocklist's options for the track.
 */
import { api } from '../api/client';
import { isMock } from '../api/config';
import type { ApiAlbumFacts } from '../api/types';
import { findAlbum, getTrack } from './catalog';
import { mockAlbumNotes, mockGenresOf } from './mock';
import type { Load } from './source';
import type { Track } from './types';
import { blocklist } from '../state/blocklist';

export interface AlbumFacts {
  /** Album id, when found: the label opens the album. */
  id?: string;
  year?: number;
  /** Release date, YYYY-MM-DD. */
  released?: string;
  /** Record label. */
  label?: string;
  tracks?: number;
  /** Seconds. */
  length?: number;
  /** 1-based place of the playing track. */
  place?: number;
  genres: string[];
  /** One sentence from the album's Wikipedia article, and that article. */
  funFact?: string;
  funFactUrl?: string;
  /** The fun fact, then up to two more sentences of the article, for a poster with room to tell more. */
  funFacts: string[];
  /** The album's tracks in order, when known: the notes list them with the playing one marked. */
  list?: AlbumTrack[];
}

export interface AlbumTrack {
  id: string;
  title: string;
  /** Seconds. */
  duration: number;
}

const same = (a: string, b: string): boolean => a.trim().toLowerCase() === b.trim().toLowerCase();

function demoFacts(track: Track): AlbumFacts {
  const album = track.albumId ? findAlbum(track.albumId) : undefined;
  const genres = mockGenresOf(track.artistId).map((g) => g.name);
  if (!album) return { genres, funFacts: [] };
  const at = album.trackIds.indexOf(track.id);
  const notes = mockAlbumNotes(album.id);
  const funFacts = notes?.funFacts ?? [];
  return {
    released: notes?.released,
    label: notes?.label,
    funFact: funFacts[0],
    funFacts,
    list: album.trackIds.map((id) => {
      const t = getTrack(id);
      return { id, title: t.title, duration: t.duration };
    }),
    id: album.id,
    year: album.year,
    tracks: album.trackIds.length,
    length: album.trackIds.reduce((sum, id) => sum + getTrack(id).duration, 0),
    place: at >= 0 ? at + 1 : undefined,
    genres,
  };
}

/** The year of a YYYY-MM-DD date. */
export function yearOf(date: string | undefined): number | undefined {
  const m = date ? /^(\d{4})-\d{2}-\d{2}$/.exec(date) : null;
  return m ? Number(m[1]) : undefined;
}

/** The facts the route sent, in the poster's shape. */
export function fromApi(f: ApiAlbumFacts | null): AlbumFacts {
  if (!f) return { genres: [], funFacts: [] };
  const funFacts = (f.funFacts ?? []).filter(Boolean);
  if (!funFacts.length && f.funFact) funFacts.push(f.funFact);
  return {
    id: f.albumId || undefined,
    year: yearOf(f.releaseDate),
    released: f.releaseDate || undefined,
    label: f.label || undefined,
    tracks: f.tracks || undefined,
    length: f.durationSec || undefined,
    genres: f.genres ?? [],
    funFact: f.funFact || undefined,
    funFactUrl: f.funFactUrl || undefined,
    funFacts,
  };
}

async function liveFacts(track: Track, signal: AbortSignal): Promise<AlbumFacts> {
  const facts = fromApi(await api.albumFacts(track.id, signal).catch(() => null));
  if (!facts.genres.length) {
    facts.genres = await blocklist
      .options(track.id, signal)
      .then((o) => (o.genresKnown ? o.genres.map((g) => g.name) : []))
      .catch(() => [] as string[]);
  }
  let id = facts.id ?? track.albumId;
  if (!id && track.albumTitle) {
    const found = await api.search(`${track.albumTitle} ${track.artistName}`, signal).catch(() => null);
    const named = (found?.albums ?? []).filter((a) => same(a.name, track.albumTitle));
    const byArtist = named.find((a) => (a.artists ?? []).some((r) => r.id === track.artistId || same(r.name, track.artistName)));
    id = (byArtist ?? named[0])?.id;
  }
  if (!id) return facts;
  const tracks = await api.albumTracks(id, signal).catch(() => null);
  if (!tracks) return { ...facts, id };
  let at = tracks.findIndex((t) => t.id === track.id);
  if (at < 0) at = tracks.findIndex((t) => same(t.name, track.title));
  return {
    ...facts,
    id,
    tracks: facts.tracks ?? tracks.length,
    length: facts.length ?? tracks.reduce((sum, t) => sum + Math.max(0, t.durationMs) / 1000, 0),
    place: at >= 0 ? at + 1 : undefined,
    list: tracks.map((t) => ({ id: t.id, title: t.name, duration: Math.max(0, t.durationMs) / 1000 })),
  };
}

/**
 * Lookups by track id, shared: the poster's label and the album notes beside the cover ask at the same time. A
 * lookup runs to its end even when one of them goes away (the engine keeps the answer anyway).
 */
const shared = new Map<string, Promise<AlbumFacts>>();
const SHARED_LIMIT = 16;
const unaborted = new AbortController().signal;

/** The facts for the playing track's album. Demo data answers at once. */
export function albumFacts(track: Track, signal: AbortSignal): Load<AlbumFacts> {
  if (isMock) return demoFacts(track);
  let p = shared.get(track.id);
  if (!p) {
    p = liveFacts(track, unaborted);
    shared.set(track.id, p);
    if (shared.size > SHARED_LIMIT) shared.delete(shared.keys().next().value as string);
    p.catch(() => shared.delete(track.id));
  }
  if (signal.aborted) return Promise.reject(signal.reason);
  return new Promise<AlbumFacts>((resolve, reject) => {
    const abort = () => reject(signal.reason);
    signal.addEventListener('abort', abort, { once: true });
    p.then(resolve, reject).finally(() => signal.removeEventListener('abort', abort));
  });
}
