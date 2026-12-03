/**
 * Pick the three inks of a cover from its pixels. Pure and deterministic: the
 * same pixels always give the same inks. Type-only imports, so it runs under
 * `node --test` as it is.
 */
import type { Inks } from '../data/types';

/** Used while nothing is playing. */
export const IDLE_INKS: Inks = ['#3d39e0', '#ff5a36', '#ffb347'];

/** Stand-ins when a cover cannot be read (no artwork, load failure, tainted canvas). */
export const FALLBACK_PALETTES: readonly Inks[] = [
  ['#ff5a36', '#ffb347', '#3d39e0'],
  ['#2bb3a3', '#f3ead6', '#1f7f9c'],
  ['#ff6b2c', '#f3ead6', '#5b57e8'],
  ['#f6a5c6', '#1c8f6c', '#ffe9f2'],
  ['#2f6fde', '#ffffff', '#e23d3d'],
  ['#f2c230', '#e9e2cf', '#9a7a14'],
  ['#12b89a', '#f3ead6', '#0e8c76'],
  ['#3d39e0', '#f3ead6', '#ffb347'],
  ['#c83e5a', '#ffe27a', '#7a2a78'],
];

/** The same key always gets the same palette, so a track keeps its colours between visits. */
export function fallbackInks(key: string): Inks {
  let hash = 2166136261;
  for (let i = 0; i < key.length; i++) {
    hash ^= key.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  return FALLBACK_PALETTES[(hash >>> 0) % FALLBACK_PALETTES.length];
}

interface Hsl {
  h: number; // 0..360
  s: number; // 0..1
  l: number; // 0..1
}

function toHsl(r: number, g: number, b: number): Hsl {
  const rn = r / 255;
  const gn = g / 255;
  const bn = b / 255;
  const max = Math.max(rn, gn, bn);
  const min = Math.min(rn, gn, bn);
  const l = (max + min) / 2;
  const d = max - min;
  if (d === 0) return { h: 0, s: 0, l };
  const s = d / (1 - Math.abs(2 * l - 1));
  let h: number;
  if (max === rn) h = ((gn - bn) / d) % 6;
  else if (max === gn) h = (bn - rn) / d + 2;
  else h = (rn - gn) / d + 4;
  return { h: (h * 60 + 360) % 360, s: Math.min(1, s), l };
}

function hslToHex({ h, s, l }: Hsl): string {
  const c = (1 - Math.abs(2 * l - 1)) * s;
  const x = c * (1 - Math.abs(((h / 60) % 2) - 1));
  const m = l - c / 2;
  const [r, g, b] =
    h < 60 ? [c, x, 0] : h < 120 ? [x, c, 0] : h < 180 ? [0, c, x] : h < 240 ? [0, x, c] : h < 300 ? [x, 0, c] : [c, 0, x];
  return toHex((r + m) * 255, (g + m) * 255, (b + m) * 255);
}

function toHex(r: number, g: number, b: number): string {
  const part = (v: number) => Math.min(255, Math.max(0, Math.round(v))).toString(16).padStart(2, '0');
  return `#${part(r)}${part(g)}${part(b)}`;
}

interface Bin {
  key: number;
  count: number;
  r: number;
  g: number;
  b: number;
}

interface Candidate extends Hsl {
  key: number;
  share: number;
  score: number;
  hex: string;
  chromatic: boolean;
}

const HUE_STEPS = 24;
const CHROMA_MIN = 0.18;

/** Hue bins for colours, lightness bins for greys, so a cover's flat areas each land in one bin. */
function binKey({ h, s, l }: Hsl): number {
  if (s < CHROMA_MIN || l < 0.06 || l > 0.96) return 1000 + Math.min(4, Math.floor(l * 5));
  const hue = Math.floor((h / 360) * HUE_STEPS) % HUE_STEPS;
  const light = l < 0.35 ? 0 : l < 0.65 ? 1 : 2;
  return hue * 3 + light;
}

function hueGap(a: number, b: number): number {
  const d = Math.abs(a - b) % 360;
  return d > 180 ? 360 - d : d;
}

function distinct(a: Candidate, b: Candidate, hueMin: number, lightMin: number): boolean {
  if (a.chromatic !== b.chromatic) return Math.abs(a.l - b.l) >= lightMin / 2 || a.chromatic || b.chromatic;
  if (!a.chromatic) return Math.abs(a.l - b.l) >= lightMin;
  return hueGap(a.h, b.h) >= hueMin || Math.abs(a.l - b.l) >= lightMin;
}

/**
 * @param pixels RGBA bytes, any size (a 32 x 32 downscale is plenty).
 * @returns three distinct colours, the most present and most saturated first,
 *          or null when there is nothing to read (empty or fully transparent).
 */
export function pickInks(pixels: ArrayLike<number>): Inks | null {
  const bins = new Map<number, Bin>();
  let total = 0;
  for (let i = 0; i + 3 < pixels.length; i += 4) {
    if (pixels[i + 3] < 128) continue;
    const r = pixels[i];
    const g = pixels[i + 1];
    const b = pixels[i + 2];
    const key = binKey(toHsl(r, g, b));
    let bin = bins.get(key);
    if (!bin) bins.set(key, (bin = { key, count: 0, r: 0, g: 0, b: 0 }));
    bin.count += 1;
    bin.r += r;
    bin.g += g;
    bin.b += b;
    total += 1;
  }
  if (total === 0) return null;

  const candidates: Candidate[] = [...bins.values()].map((bin) => {
    const r = bin.r / bin.count;
    const g = bin.g / bin.count;
    const b = bin.b / bin.count;
    const hsl = toHsl(r, g, b);
    const share = bin.count / total;
    const chromatic = bin.key < 1000;
    // Saturated colours win over greys of the same area. Near-black comes last: on the dark
    // ground it would vanish, and lightening it only brings out the noise in its hue.
    const weight = chromatic ? 0.4 + hsl.s : 0.12;
    const dark = hsl.l < 0.12 ? 0.01 : 1;
    return { ...hsl, key: bin.key, share, score: share * weight * dark, hex: toHex(r, g, b), chromatic };
  });
  candidates.sort((a, b) => b.score - a.score || a.key - b.key);

  const picked: Candidate[] = [];
  // Loosen the rules step by step until three colours are found.
  const passes: [minShare: number, hueMin: number, lightMin: number][] = [
    [0.02, 45, 0.3],
    [0.01, 25, 0.2],
    [0, 15, 0.12],
  ];
  for (const [minShare, hueMin, lightMin] of passes) {
    for (const candidate of candidates) {
      if (picked.length === 3) break;
      if (candidate.share < minShare || picked.includes(candidate)) continue;
      if (picked.every((p) => distinct(p, candidate, hueMin, lightMin))) picked.push(candidate);
    }
  }

  const inks = picked.map((p) => p.hex);
  // A cover of one flat colour: fill up with lighter and darker cuts of it.
  const base = picked[0];
  const cuts = [Math.min(0.9, base.l + 0.28), Math.max(0.32, base.l - 0.22), Math.min(0.95, base.l + 0.45)];
  for (const l of cuts) {
    if (inks.length === 3) break;
    const hex = hslToHex({ h: base.h, s: base.s, l });
    if (!inks.includes(hex)) inks.push(hex);
  }
  while (inks.length < 3) inks.push(inks[inks.length - 1]);
  return [inks[0], inks[1], inks[2]];
}
