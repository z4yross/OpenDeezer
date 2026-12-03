/**
 * How the space under the poster's transport is shared (FlowPoster.tsx). All or nothing: a block shows only at a
 * height where it fits whole, so the Flow card never scrolls and nothing is cut.
 *
 * - The spread (artist and the record's label) comes first when it fits.
 * - Without room for it, the lyric strip takes the space, if one line of it fits.
 * - When the lyrics have their own sheet or panel on screen, the strip never shows: the spread has it all.
 * - With room for both, the spread sits under the transport and the strip under the spread.
 */

/** Smallest height (layout px) the spread fits in whole: portrait, name, two-line track cards, the label's five lines. */
export const SPREAD_MIN = 150;
/** Tallest the spread grows to; past it the portrait and type would outgrow the rest of the card. */
export const SPREAD_MAX = 300;
/** Smallest height the lyric strip fits in with its sung line. */
export const STRIP_MIN = 64;
/** Height at which the strip also shows the lines around the sung one; it does not grow past it. */
export const STRIP_FULL = 150;
/** Space between the spread and the strip when both show. */
export const STAGE_GAP = 12;

export interface StagePlan {
  /** Height of the spread, or 0 when it does not show. */
  spread: number;
  /** Height of the lyric strip, or 0 when it does not show. */
  strip: number;
}

/**
 * The plan for a stage `height` layout px tall. `spread` is false when there is no spread to show (nothing
 * playing); `lyrics` is false when the lyrics already have their own sheet or panel on screen, and the strip
 * never shows.
 */
export function stagePlan(height: number, spread = true, lyrics = true): StagePlan {
  const h = Math.max(0, Math.floor(height));
  if (!lyrics) return { spread: spread && h >= SPREAD_MIN ? Math.min(SPREAD_MAX, h) : 0, strip: 0 };
  if (!spread || h < SPREAD_MIN) return { spread: 0, strip: h >= STRIP_MIN ? Math.min(h, STRIP_FULL) : 0 };
  // Room for the spread and a strip under it: the strip keeps its full height, the spread takes the rest.
  if (h >= SPREAD_MIN + STAGE_GAP + STRIP_FULL) {
    const strip = STRIP_FULL;
    return { spread: Math.min(SPREAD_MAX, h - STAGE_GAP - strip), strip };
  }
  return { spread: Math.min(SPREAD_MAX, h), strip: 0 };
}

/** Smallest height the album notes get in the stage: a hairline, the fun fact's kicker and two lines of it. */
export const NOTES_MIN = 120;
/** Smallest height a track list gets in the stage: a hairline, its kicker and three whole rows. */
export const LISTS_MIN = 150;

export interface StagePlanWithNotes extends StagePlan {
  /** Height of the album notes under the spread (or the strip), or 0 when they do not show there. */
  notes: number;
}

/**
 * The plan when the album notes want room in the stage too (`notes`: the notes beside the cover cannot show the
 * fun fact). They take what the spread and the strip leave, last; when that is short of NOTES_MIN, the spread
 * gives up height down to its smallest, never the strip. Still all or nothing: no room, no notes.
 *
 * `min`: the smallest height the block under the spread fits in (NOTES_MIN for the notes, LISTS_MIN for the
 * track lists a card with no side sheet puts there).
 */
export function stagePlanWithNotes(height: number, spread = true, lyrics = true, notes = false, min = NOTES_MIN): StagePlanWithNotes {
  const h = Math.max(0, Math.floor(height));
  const base = stagePlan(h, spread, lyrics);
  if (!notes) return { ...base, notes: 0 };
  const used = base.spread + base.strip + (base.spread && base.strip ? STAGE_GAP : 0);
  const left = h - used - (used > 0 ? STAGE_GAP : 0);
  if (left >= min) return { ...base, notes: left };
  // `left` is negative when the spread fills the stage: the gap before the notes is owed too.
  const short = min - left;
  if (base.spread - short >= SPREAD_MIN) return { ...base, spread: base.spread - short, notes: min };
  return { ...base, notes: 0 };
}
