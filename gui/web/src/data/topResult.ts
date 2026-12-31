/**
 * Which result the "Everything" tab of search shows as its big card.
 *
 * A show and its music artist often share a name ("Leyendas Legendarias" is
 * both), and the artist page holds songs, not episodes. So a show whose title
 * is what was typed can take the card, and the artist moves down to the list.
 */

/** How well a name answers a query: 3 same, 2 starts with it, 1 holds it, 0 not at all. */
export type MatchScore = 0 | 1 | 2 | 3;

/**
 * Lowercase, accents dropped, apostrophes dropped ("Don't" is "dont"), other
 * punctuation turned into spaces, spaces collapsed. Only the combining
 * diacritical marks block (U+0300-U+036F) goes, which also folds Cyrillic й/ё
 * and Greek tonos; kana voicing marks and Indic vowel signs stay.
 */
export function normalize(text: string): string {
  return text
    .normalize('NFD')
    .replace(/[̀-ͯ]+/g, '')
    .normalize('NFC')
    .toLowerCase()
    .replace(/['’ʼ`]/g, '')
    .replace(/[^\p{L}\p{M}\p{N}]+/gu, ' ')
    .trim();
}

/** Articles a name may open with, in the languages most of the catalogue is in. */
const ARTICLE = /^(?:the|el|la|los|las|le|les) (?=.)/;
const BARE_ARTICLE = /^(?:the|el|la|los|las|le|les)$/;

/**
 * A normalized name without the article it opens with: "The Wild Project" is
 * found as "wild project", "La Cotorrisa" as "cotorrisa". A name that is only
 * an article stays as it is.
 */
function withoutArticle(normalized: string): string {
  return normalized.replace(ARTICLE, '');
}

/**
 * A leading article counts on neither side ("The Beatles" is the same as
 * "beatles").
 *
 * Words are told apart by spaces, so in scripts written without them (Chinese,
 * Japanese, Thai) a name only ever scores 3 (same) or 0; "starts with" and
 * "holds" need a space after or around the query.
 */
export function matchScore(name: string, query: string): MatchScore {
  const n = normalize(name);
  const q = normalize(query);
  const plain = wordScore(n, q);
  // A query that is only an article ("the", "la") is matched as typed: with
  // articles dropped "The The" would be named exactly "the", and
  // "La Oreja de Van Gogh" would no longer start with "la".
  if (BARE_ARTICLE.test(q)) return plain;
  const bare = wordScore(withoutArticle(n), withoutArticle(q));
  return bare > plain ? bare : plain;
}

function wordScore(n: string, q: string): MatchScore {
  if (!n || !q) return 0;
  // "AC/DC" and "acdc", "Leyendas-Legendarias" and "leyendas legendarias" are the same thing typed.
  if (n === q || n.replace(/ /g, '') === q.replace(/ /g, '')) return 3;
  if (n.startsWith(`${q} `)) return 2;
  if (` ${n} `.includes(` ${q} `)) return 1;
  return 0;
}

/** A match this good puts podcasts ahead of albums and playlists. */
export const STRONG: MatchScore = 2;
/** How many of the engine's artists are looked at for one named as typed. */
export const ARTISTS_LOOKED_AT = 5;
/**
 * With no fan count for the show, an artist named exactly as typed keeps the
 * card from this many fans on: a real act ("Queen"), not the music page a show
 * keeps on the side (the o139 artist has about 2,300).
 */
export const ARTIST_FANS_TO_KEEP = 10_000;

interface Named {
  name: string;
  /** Deezer followers, when known. */
  fans?: number;
}

interface Titled {
  title: string;
  /** Deezer followers, when known. */
  fans?: number;
}

export type TopResult<A, P> = { kind: 'artist'; artist: A } | { kind: 'podcast'; podcast: P } | null;

/**
 * The show among `list` that answers the query best, with its score; null when
 * none does. Among equals the one with more fans, then the first: Deezer lists
 * some shows twice ("La Cotorrisa", an old feed and the current one), and the
 * one people follow is the one meant.
 */
function best<T extends Titled>(list: T[], query: string): { item: T; score: MatchScore } | null {
  let found: { item: T; score: MatchScore } | null = null;
  for (const item of list) {
    const score = matchScore(item.title, query);
    if (score === 0) continue;
    if (!found || score > found.score || (score === found.score && (item.fans ?? 0) > (found.item.fans ?? 0))) found = { item, score };
  }
  return found;
}

/**
 * The big card.
 *
 * The artist in the running is the first of the first
 * {@link ARTISTS_LOOKED_AT} artists named exactly as typed, or else the first
 * artist, with its own score. The podcast in the running is the best-matching
 * show; it needs at least to start with the query.
 *
 * - The podcast takes the card when it is named exactly as typed and the
 *   artist is not, or when the artist does not match the query at all.
 * - When both are named exactly as typed, or the show starts with the query
 *   and the artist only holds it ("Beatles Talk" and The Beatles), fans decide: with a fan
 *   count for the show, the one with more fans wins (the show on equal
 *   counts); without one, the artist wins from {@link ARTIST_FANS_TO_KEEP} fans on.
 * - Otherwise the artist keeps it.
 *
 * Tracks never take the card; they have their own column beside it.
 */
export function topResult<A extends Named, P extends Titled>(found: { artists: A[]; podcasts: P[] }, query: string): TopResult<A, P> {
  // A later artist only stands in for the first when named exactly as typed:
  // "beatles" keeps The Beatles, not a "Beatles Tribute Band" further down.
  const exact = found.artists.slice(0, ARTISTS_LOOKED_AT).find((a) => matchScore(a.name, query) === 3);
  const artist = exact ?? found.artists[0];
  const artistScore = artist ? matchScore(artist.name, query) : 0;
  const show = best(found.podcasts, query);
  if (show && show.score >= STRONG) {
    const artistFans = artist?.fans ?? 0;
    const moreFans = show.item.fans !== undefined ? show.item.fans >= artistFans : artistFans < ARTIST_FANS_TO_KEEP;
    // A clear win: the show is named as typed, or the artist does not match at all.
    if (show.score > artistScore && (show.score === 3 || artistScore === 0)) return { kind: 'podcast', podcast: show.item };
    // Both match in part ("Beatles Talk" against The Beatles), or both exactly: fans decide.
    if ((show.score > artistScore || show.score === 3) && moreFans) return { kind: 'podcast', podcast: show.item };
  }
  return artist ? { kind: 'artist', artist } : null;
}

/** "Everything" lists podcasts above albums and playlists when one of them is a strong match. */
export function podcastsFirst<P extends Titled>(podcasts: P[], query: string): boolean {
  return (best(podcasts, query)?.score ?? 0) >= STRONG;
}
