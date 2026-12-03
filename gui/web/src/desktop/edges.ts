/**
 * Which window edge a point is on, for resizing the frameless desktop window
 * from inside the page. Pure, no imports, so it runs under `node --test`.
 *
 * The names are the CSS cursors, which are also what the Wails window takes
 * in its "resize:<edge>" message (see shell.ts).
 */
export type Edge = 'n-resize' | 's-resize' | 'e-resize' | 'w-resize' | 'ne-resize' | 'nw-resize' | 'se-resize' | 'sw-resize';

/** Width of the band along each edge that resizes, in CSS pixels. Wails uses the same. */
export const EDGE_BAND = 6;

/** The edge under (x, y) in a page of width × height, or null away from the edges. Corners win over sides. */
export function edgeAt(x: number, y: number, width: number, height: number, band: number = EDGE_BAND): Edge | null {
  const left = x < band;
  const right = width - x < band;
  const top = y < band;
  const bottom = height - y < band;
  if (top && left) return 'nw-resize';
  if (top && right) return 'ne-resize';
  if (bottom && left) return 'sw-resize';
  if (bottom && right) return 'se-resize';
  if (top) return 'n-resize';
  if (bottom) return 's-resize';
  if (left) return 'w-resize';
  if (right) return 'e-resize';
  return null;
}
