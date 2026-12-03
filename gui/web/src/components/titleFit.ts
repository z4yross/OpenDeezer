/**
 * How much a large title shrinks to fit its box. The stylesheet gives each title its size and how many lines it may
 * take (--title-lines); a title that needs more lines at that size, or has a word wider than the box, steps
 * down through FIT_STEPS until it fits, and is cut at an ellipsis after the last line if even the smallest step does
 * not. A title that fits at its own size is left exactly as the stylesheet draws it. Pure: no DOM, no React.
 */

/** Sizes tried, as fractions of the stylesheet's size, largest first. The last one is the floor. */
export const FIT_STEPS: readonly number[] = [1, 0.9, 0.8, 0.7, 0.62, 0.55];

/** The first step at which `fits` says yes, else the last step. Asks at most once per step: it cannot loop. */
export function pickFit(fits: (scale: number) => boolean, steps: readonly number[] = FIT_STEPS): number {
  for (const s of steps) if (fits(s)) return s;
  return steps[steps.length - 1] ?? 1;
}

/** The line height in px from computed styles: a length, a plain number (times the font size) or "normal". */
export function lineHeightPx(lineHeight: string, fontSize: number): number {
  if (lineHeight === 'normal' || lineHeight === '') return fontSize * 1.2;
  const n = parseFloat(lineHeight);
  if (!Number.isFinite(n)) return fontSize * 1.2;
  return lineHeight.endsWith('px') ? n : n * fontSize;
}

/** Lines a title may take, from its computed --title-lines; `fallback` when it has none. */
export function clampLines(value: string, fallback: number): number {
  const n = parseInt(value, 10);
  return Number.isFinite(n) && n > 0 ? n : fallback;
}

export interface TitleBox {
  /** Height of the text, padding left out (scrollHeight: lines past the clamp included). */
  textHeight: number;
  lineHeight: number;
  /** Width the text takes (scrollWidth) and the box's width. */
  textWidth: number;
  boxWidth: number;
}

/** Whether a title drawn as `box` fits in `lines` lines without spilling sideways. Half a line of slack for rounding. */
export function fitsBox(box: TitleBox, lines: number): boolean {
  return box.textHeight <= lines * box.lineHeight + box.lineHeight / 2 && box.textWidth <= box.boxWidth + 1;
}

const segmenter: { segment(s: string): Iterable<{ segment: string }> } | null =
  typeof Intl !== 'undefined' && 'Segmenter' in Intl ? new Intl.Segmenter(undefined, { granularity: 'grapheme' }) : null;

/**
 * The characters of `text` as a reader sees them: one entry per grapheme (an accented letter, a flag, an emoji with
 * its skin tone), or per code point where Intl.Segmenter is missing. Never half a surrogate pair.
 */
export function graphemes(text: string): string[] {
  return segmenter ? Array.from(segmenter.segment(text), (s) => s.segment) : Array.from(text);
}

/** `text` cut to about `n` characters (graphemes), back to a word's end when one is near, with an ellipsis. */
export function shorten(text: string, n: number): string {
  const chars = graphemes(text);
  const keep = Math.max(1, n);
  let s = chars.slice(0, keep).join('');
  const space = s.lastIndexOf(' ');
  // Ending inside a word: back to the space before it, unless that loses too much.
  if (keep < chars.length && chars[keep] !== ' ' && space > s.length * 0.6) s = s.slice(0, space);
  return `${s.replace(/[\s,;:·–—-]+$/u, '')}…`;
}

/**
 * The most characters, in 1..`most`, for which `fits` says yes (1 when none does): a binary search, so about
 * log2(most) questions, never a loop that does not end.
 */
export function longestFitting(most: number, fits: (n: number) => boolean): number {
  let lo = 1;
  let hi = most;
  let best = 1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (fits(mid)) {
      best = mid;
      lo = mid + 1;
    } else hi = mid - 1;
  }
  return best;
}
