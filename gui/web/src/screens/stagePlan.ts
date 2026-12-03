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
