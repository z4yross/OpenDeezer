/**
 * A track or album title cut into what is shown large and what is not: "Rainbow in the Dark (feat. Jason
 * Christopher, Roy Mayorga)" is the song "Rainbow in the Dark", with featured artists; "Night People - Remastered
 * 2011" is "Night People", in a version. Only credits and version notes at the end are cut off, so a title such as
 * "(I Can't Get No) Satisfaction" or "Satisfaction (I Can't Get No)" stays whole. Pure: no DOM, no React.
 */

export interface TitleParts {
  /** The title to show large. Never empty while the title is not. */
  main: string;
  /** Featured artists, as written ("Jason Christopher, Roy Mayorga"); empty when none. */
  feat: string;
  /** Version notes, in title order ("Live", "Remastered 2011"). */
  version: string[];
}

/** Opening bracket of each closing one: ASCII and full-width. */
const OPEN: Record<string, string> = { ')': '(', ']': '[', '）': '（', '］': '［', '】': '【' };
const CLOSE = new Set(Object.keys(OPEN));
const OPENS = new Set(Object.values(OPEN));

/**
 * A featuring credit at the start of a bracket group: "feat. X", "ft. X", "featuring X". The dot is required, so
 * "(Feat of Clay)" stays part of the name.
 */
const FEAT_HEAD = /^\s*(?:featuring\s+|feat\.\s*|ft\.\s*)(\S.*)$/iu;
/** The same, inside the bare title: " feat. X", " ft. X", " featuring X" (with the dot, so "Little Feat" stays). */
const FEAT_BARE = /\s(?:feat\.|ft\.|featuring\s)/iu;
/** The same words, at the start of what FEAT_BARE found. */
const FEAT_WORD = /^\s*(?:featuring|feat\.|ft\.)\s*/iu;

/* Word edges for any script: \b only knows ASCII letters, so "Mixé" would end at "Mix". */
const START = '(?<![\\p{L}\\p{N}])';
const END = '(?![\\p{L}\\p{N}])';

/** Words that make a note a version wherever they stand in it: "2011 Remaster", "Taylor's Version", "Live (Remastered)". */
const STRONG = new RegExp(
  `${START}(?:remaster(?:ed)?|remix(?:ed)?|version|mono|stereo|demo|deluxe|edition|instrumental|acoustic|unplugged|re-?recorded|karaoke|anniversary|reprise|bonus track|en vivo|ao vivo)${END}`,
  'iu',
);

/**
 * Notes made of words that are also everyday words (live, edit, clean, single, mix, session, from, take): a version
 * only when the whole note reads as one. "Live at Wembley 1986" is; "Live Forever", "Edit Your Life", "Come Clean",
 * "Single Ladies" and "From Me to You" are names.
 */
const WEAK: readonly RegExp[] = [
  /^live(?:\s+(?:at|from|in|on)\s.+|\s+\d{4})?$/iu,
  /^(?:(?:radio|single|album|clean|dirty|explicit|extended|original|club|short)\s+)?edit$/iu,
  /^(?:clean|dirty|explicit|single|extended)$/iu,
  /^(?:[\p{L}\p{N}'’.&-]+\s+){0,3}mix$/iu,
  /^(?:[\p{L}\p{N}'’.&-]+\s+){0,3}sessions?(?:\s+\d{4})?$/iu,
  /^from\s+(?:the\s+)?(?:original\s+)?(?:motion\s+picture|film|movie|(?:tv\s+)?series|soundtrack|musical|video\s+game)/iu,
  /^from\s+["“'‘«「『]/iu,
  /^take\s+\d+$/iu,
];

/** Whether a trailing note names a version of the recording rather than being part of the song's name. */
function isVersion(note: string): boolean {
  return STRONG.test(note) || WEAK.some((re) => re.test(note));
}

const tidy = (s: string): string => s.replace(/\s+/gu, ' ').trim();

/** Where the bracket group that ends `s` opens, or -1 when `s` does not end in a balanced group. */
function groupStart(s: string): number {
  const last = s[s.length - 1];
  if (!CLOSE.has(last)) return -1;
  const stack: string[] = [];
  for (let i = s.length - 1; i >= 0; i--) {
    const ch = s[i];
    if (CLOSE.has(ch)) stack.push(OPEN[ch]);
    else if (OPENS.has(ch)) {
      if (stack.pop() !== ch) return -1;
      if (stack.length === 0) return i;
    }
  }
  return -1;
}

/** Whether `s` has an opening bracket that is not closed (the cut would land inside a group). */
function unbalanced(s: string): boolean {
  let depth = 0;
  for (const ch of s) {
    if (OPENS.has(ch)) depth++;
    else if (CLOSE.has(ch)) depth = Math.max(0, depth - 1);
  }
  return depth > 0;
}

/** " - Remastered 2011" at the end: the dash's position and the note, or null. */
function dashNote(s: string): { at: number; note: string } | null {
  const m = /\s[-–—]\s+([^-–—]+)$/u.exec(s);
  if (!m || unbalanced(s.slice(0, m.index))) return null;
  const note = tidy(m[1]);
  return isVersion(note) ? { at: m.index, note } : null;
}

export function titleParts(title: string): TitleParts {
  const whole = tidy(title);
  let main = whole;
  const feats: string[] = [];
  const version: string[] = [];
  // Peel notes off the end, one at a time, while what is left still names something.
  for (;;) {
    const at = groupStart(main);
    if (at > 0) {
      const inner = tidy(main.slice(at + 1, -1));
      const rest = tidy(main.slice(0, at));
      const feat = FEAT_HEAD.exec(inner);
      if (rest && feat) {
        feats.unshift(tidy(feat[1]));
        main = rest;
        continue;
      }
      if (rest && isVersion(inner)) {
        version.unshift(inner);
        main = rest;
        continue;
      }
      break;
    }
    const dash = dashNote(main);
    if (dash) {
      const rest = tidy(main.slice(0, dash.at));
      if (!rest) break;
      version.unshift(dash.note);
      main = rest;
      continue;
    }
    break;
  }
  // A credit written into the title itself: "Song ft. Someone". Never inside a bracket, never at the start.
  const bare = FEAT_BARE.exec(main);
  if (bare && bare.index > 0 && !unbalanced(main.slice(0, bare.index))) {
    const names = tidy(main.slice(bare.index).replace(FEAT_WORD, ''));
    const rest = tidy(main.slice(0, bare.index)).replace(/[\s,;:–—-]+$/u, '');
    if (rest && names) {
      feats.unshift(names);
      main = rest;
    }
  }
  main = main.replace(/[\s,;:–—-]+$/u, '') || whole;
  return { main, feat: feats.join(', '), version };
}

/** The small line under a large title: the version notes, joined. */
export function versionLine(parts: TitleParts): string {
  return parts.version.join(' · ');
}

/** Everything cut off the title, for one small line: "Live · Remastered 2011 · feat. Jason Christopher". */
export function notesLine(parts: TitleParts): string {
  return [...parts.version, parts.feat && `feat. ${parts.feat}`].filter(Boolean).join(' · ');
}

/** An artist's name with the title's notes after it: "Ronnie James Dio · Live · feat. Jason Christopher". */
export function withNotes(artist: string, parts: TitleParts): string {
  return [artist, notesLine(parts)].filter(Boolean).join(' · ');
}
