/**
 * Which result the "Everything" tab of search shows as its big card.
 *
 * A show and its music artist often share a name ("Leyendas Legendarias" is
 * both), and the artist page holds songs, not episodes. So a show whose title
 * is what was typed takes the card, and the artist moves down to the list.
 */

/** How well a name answers a query: 3 same, 2 starts with it, 1 holds it, 0 not at all. */
export type MatchScore = 0 | 1 | 2 | 3;

/** Lowercase, no accents, punctuation turned into spaces, spaces collapsed. */
export function normalize(text: string): string {
  return text
    .normalize('NFD')
    .replace(/\p{M}+/gu, '')
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, ' ')
    .trim();
}

export function matchScore(name: string, query: string): MatchScore {
  const n = normalize(name);
  const q = normalize(query);
  if (!n || !q) return 0;
  // "AC/DC" and "acdc", "Leyendas-Legendarias" and "leyendas legendarias" are the same thing typed.
  if (n === q || n.replace(/ /g, '') === q.replace(/ /g, '')) return 3;
  if (n.startsWith(`${q} `)) return 2;
  if (` ${n} `.includes(` ${q} `)) return 1;
  return 0;
}

/** A match this good puts podcasts ahead of albums and playlists. */
export const STRONG: MatchScore = 2;

interface Named {
  name: string;
  keptTracks?: number;
}

interface Titled {
  title: string;
}

export type TopResult<A, P> = { kind: 'artist'; artist: A } | { kind: 'podcast'; podcast: P } | null;

/** The podcast that answers the query best (the first of equals), with its score. */
export function bestPodcast<P extends Titled>(podcasts: P[], query: string): { podcast: P; score: MatchScore } | null {
  let best: { podcast: P; score: MatchScore } | null = null;
  for (const podcast of podcasts) {
    const score = matchScore(podcast.title, query);
    if (score > 0 && (!best || score > best.score)) best = { podcast, score };
  }
  return best;
}

/**
 * The big card: the first artist, as before, unless a podcast answers better.
 * A podcast takes it when its title is the query (accents, case and
 * punctuation aside) and the artist's name is not a better answer, or when it
 * starts with the query and the artist's name matches worse. On an exact tie
 * the podcast wins, unless the listener keeps tracks by that artist.
 * Tracks never take the card; they have their own column beside it.
 */
export function topResult<A extends Named, P extends Titled>(found: { artists: A[]; podcasts: P[] }, query: string): TopResult<A, P> {
  const artist = found.artists[0];
  const best = bestPodcast(found.podcasts, query);
  if (best && best.score >= STRONG) {
    const artistScore = artist ? matchScore(artist.name, query) : 0;
    const keptArtist = (artist?.keptTracks ?? 0) > 0;
    if (best.score > artistScore || (best.score === 3 && artistScore === 3 && !keptArtist)) {
      return { kind: 'podcast', podcast: best.podcast };
    }
  }
  return artist ? { kind: 'artist', artist } : null;
}

/** "Everything" lists podcasts above albums and playlists when one of them is a strong match. */
export function podcastsFirst<P extends Titled>(podcasts: P[], query: string): boolean {
  return (bestPodcast(podcasts, query)?.score ?? 0) >= STRONG;
}
