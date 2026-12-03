/**
 * Whole-UI scale for big screens (a 4K TV, a 1440p monitor). The layout is drawn for windows up to
 * about 1920×1080; past that everything would stay at desktop pixel sizes, tiny on a big screen with
 * empty space around it. So past BASE_WIDTH × BASE_HEIGHT the root gets `zoom: S`, and the page lays
 * itself out in a BASE-sized (or larger) box that is then drawn S times bigger. Below that nothing
 * changes at all.
 *
 * Why `zoom` on <html> and not a scaled token set: every length in every stylesheet (borders, gaps,
 * radii, shadows, blur, icons, inline sizes set from React) scales at once, the browser re-lays out at
 * the new size (crisp text, no blurry transform), and it behaves the same in Chromium/WebView2 and
 * Firefox (126+). What zoom does not fix by itself is handled here:
 *
 * - Viewport units (vh, dvh, vw) are not divided by zoom: `100dvh` inside a page zoomed ×2 is twice
 *   the window. tokens.css defines --vh, --dvh and --vw from --vp-fix, which `apply` measures, and
 *   the stylesheets use those instead of the raw units.
 * - getBoundingClientRect, event clientX/Y and innerWidth/innerHeight are in window pixels, while a
 *   length written to a style is zoomed. Code that places things from measured rects converts with
 *   `toLayout` / `layoutRect` / `layoutViewport`.
 * - Media queries see the real window. Because S only rises above 1 once the window is at least
 *   BASE_WIDTH × BASE_HEIGHT, the scaled box is never smaller than that either, so every width or
 *   height query in the stylesheets (all below 1800px) answers the same for both. useBreakpoint
 *   still reads the scaled size whenever S > 1.
 *
 * Both factors are measured with a probe rather than assumed, so an engine that zooms differently
 * (or not at all) still gets consistent numbers.
 */

/** The window size the layout is designed up to: past it, the UI grows instead of spreading out. */
export const BASE_WIDTH = 1920;
export const BASE_HEIGHT = 1080;
/** Beyond this the UI stops growing (an 8K screen keeps a 2.4× UI and more room). */
export const MAX_SCALE = 2.4;
/** Steps per unit of scale (0.05), so a window being dragged larger does not re-lay out on every pixel. */
const STEPS = 20;

/** The zoom for a window of width × height in CSS pixels: 1 up to the base size, proportional past it. */
export function scaleFor(width: number, height: number): number {
  const fit = Math.min(width / BASE_WIDTH, height / BASE_HEIGHT);
  if (!(fit > 1)) return 1;
  return Math.min(MAX_SCALE, Math.floor(fit * STEPS + 1e-9) / STEPS);
}

let zoom = 1;
/** Window pixels per layout pixel, as getBoundingClientRect reports it. */
let rectFactor = 1;
const listeners = new Set<() => void>();

/** The zoom on the root: 1 below the base size. */
export const uiScale = (): number => zoom;

/** A length in window pixels (a rect, clientX, innerWidth) as layout pixels, the unit styles are written in. */
export const toLayout = (px: number): number => px / rectFactor;

/** A measured rect in layout pixels. */
export function layoutRect(r: DOMRect): DOMRect {
  return new DOMRect(r.x / rectFactor, r.y / rectFactor, r.width / rectFactor, r.height / rectFactor);
}

/** The window's size in layout pixels: what the page is laid out in. */
export function layoutViewport(): { width: number; height: number } {
  return { width: window.innerWidth / rectFactor, height: window.innerHeight / rectFactor };
}

/** Called after the scale (or the window under it) changed. */
export function subscribeScale(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function supportsZoom(): boolean {
  return typeof CSS !== 'undefined' && CSS.supports('zoom', '2');
}

function apply(): void {
  const root = document.documentElement;
  const next = supportsZoom() ? scaleFor(window.innerWidth, window.innerHeight) : 1;
  if (next !== zoom) {
    zoom = next;
    if (next === 1) root.style.removeProperty('zoom');
    else root.style.setProperty('zoom', String(next));
  }
  if (zoom === 1) {
    rectFactor = 1;
    root.style.removeProperty('--vp-fix');
    root.style.removeProperty('--ui-zoom');
  } else {
    // A fixed 100px × 100vh box: its rect says how zoom maps layout pixels and viewport units here.
    const probe = document.createElement('div');
    probe.style.cssText = 'position:fixed;left:0;top:0;width:100px;height:100vh;visibility:hidden;pointer-events:none';
    root.appendChild(probe);
    const r = probe.getBoundingClientRect();
    probe.remove();
    rectFactor = r.width > 0 ? r.width / 100 : 1;
    const vpFix = window.innerHeight > 0 && r.height > 0 ? r.height / window.innerHeight : 1;
    root.style.setProperty('--vp-fix', String(vpFix));
    // Window pixels per layout pixel: the start-up splash (index.html) divides by it to keep the logo at window size.
    root.style.setProperty('--ui-zoom', String(rectFactor));
  }
  listeners.forEach((l) => l());
}

/** Scale the UI to the window now and on every resize. Call once, before the first render. */
export function startScale(): void {
  apply();
  window.addEventListener('resize', apply);
}
