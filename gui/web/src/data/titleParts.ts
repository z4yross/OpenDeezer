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

/** A featuring credit at the start of a bracket group: "feat. X", "ft X", "featuring X". */
const FEAT_HEAD = /^\s*(?:featuring|feat\.?|ft\.?)\s+(.+)$/iu;
/** The same, inside the bare title: " feat. X", " ft. X", " featuring X" (with the dot, so "Little Feat" stays). */
const FEAT_BARE = /\s(?:feat\.|ft\.|featuring\s)/iu;

/** Words that make a trailing note a version of the recording, not part of the song's name. */
const VERSION =
  /\b(?:remaster(?:ed)?|live|radio edit|edit|remix(?:ed)?|mix|version|mono|stereo|acoustic|demo|instrumental|extended|deluxe|edition|bonus(?: track)?|single|unplugged|re-?recorded|explicit|clean|reprise|session|take \d+|en vivo|ao vivo|karaoke|anniversary)\b|^from\s/iu;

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
  return VERSION.test(note) ? { at: m.index, note } : null;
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
      if (rest && VERSION.test(inner)) {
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
    const names = tidy(main.slice(bare.index).replace(/^\s*(?:featuring|feat\.?|ft\.?)\s*/iu, ''));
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

/** An artist's name with the featured artists after it: "Ronnie James Dio · feat. Jason Christopher". */
export function withFeat(artist: string, parts: TitleParts): string {
  if (!parts.feat) return artist;
  return artist ? `${artist} · feat. ${parts.feat}` : `feat. ${parts.feat}`;
}
