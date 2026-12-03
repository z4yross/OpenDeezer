/**
 * Deezer's image hosts serve one picture at any square size named in the path
 * (`.../images/cover/<hash>/250x250-000000-80-0-0.jpg`). The engine hands out
 * 250x250, which is right for a list row and soft on a large cover, so the
 * large covers ask for a bigger one here.
 */

/** The largest size the image hosts are known to serve for every cover. */
export const MAX_ART_PX = 1000;

const DEEZER_ART = /^(https:\/\/(?:[a-z0-9-]+\.)*dzcdn\.net\/images\/[a-z_]+\/[0-9a-f]+\/)(\d+)x(\d+)(?=[-.])/i;

/**
 * The same artwork at `px` × `px` (capped at MAX_ART_PX). Anything that is not a
 * square Deezer image URL, or already at least that size, comes back unchanged.
 */
export function artworkAt(url: string, px: number): string {
  const m = DEEZER_ART.exec(url);
  if (!m) return url;
  const [whole, base, w, h] = m;
  const want = Math.min(MAX_ART_PX, Math.round(px));
  if (w !== h || Number(w) >= want) return url;
  return base + `${want}x${want}` + url.slice(whole.length);
}
