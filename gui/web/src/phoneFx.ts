/**
 * Phone-only stand-ins for effects that flicker in the Android app's WebView
 * while the backdrop letters move (ticket o63). Each flag that is on swaps one
 * effect for a cheaper one on the phone layout; the computer never changes.
 * Turn a flag off here to bring the original effect back on phones.
 *
 * The suspects are GPU compositing work redone on every frame of the swap,
 * over letters that are moving underneath:
 */
export const PHONE_FX = {
  /** Sheets, bars and the pill on the cover: a tinted, nearly opaque fill instead of a live backdrop blur. */
  glass: true,
  /** The ink blobs over the letters: dropped (they blend with mix-blend-mode over a full-screen blur). */
  blend: true,
  /** The cover's colours: set at once instead of a 900ms transition that repaints every sheet each frame. */
  inks: true,
  /** The blurred cover behind the Flow sheet: swapped at once instead of cross-faded. */
  bleed: false,
  /** The film grain on the backdrop: dropped. */
  grain: false,
} as const;

/** Marks the page with the flags that are on (`<html data-phone-fx="glass blend …">`), or clears it. */
export function applyPhoneFx(phone: boolean): void {
  const root = document.documentElement;
  const on = Object.entries(PHONE_FX)
    .filter(([, enabled]) => enabled)
    .map(([name]) => name);
  if (phone && on.length > 0) root.dataset.phoneFx = on.join(' ');
  else delete root.dataset.phoneFx;
}
