import { useEffect, useState } from 'react';
import type { CSSProperties } from 'react';
import type { Inks } from '../data/types';
import { useViewport } from '../hooks';

export interface BackdropContent {
  /** Changes when the letters must be replaced, normally the track id. */
  id: string;
  words: string[];
  inks: Inks;
}

/** Rows longer than this many characters are not grown further when grouping words. */
const GROUP_MAX = 10;

/**
 * Split a title into backdrop rows. Words of one or two letters ride with the
 * next one. Titles of four or more words are grouped into rows of up to
 * GROUP_MAX characters, so an article never gets a giant row to itself and more
 * of a long title fits on screen.
 */
export function backdropWords(title: string): string[] {
  const words = title.split(/\s+/).filter(Boolean);
  const out: string[] = [];
  let carry = '';
  for (const word of words) {
    if (word.length <= 2) {
      carry += `${word} `;
      continue;
    }
    out.push(carry + word);
    carry = '';
  }
  if (carry) out.push(carry.trim());
  if (!out.length) return [title];
  if (words.length < 4) return out;

  const rows: string[] = [];
  for (const part of out) {
    const last = rows[rows.length - 1];
    if (last !== undefined && last.length + 1 + part.length <= GROUP_MAX) {
      rows[rows.length - 1] = `${last} ${part}`;
    } else {
      rows.push(part);
    }
  }
  return rows;
}

/** Below this lightness an ink disappears against the dark ground. */
const MIN_INK_LIGHTNESS = 0.3;

/**
 * Keep the cover's colours as they are, except inks so dark they would vanish
 * against the ground: those are lightened just enough to read, hue and
 * saturation untouched.
 */
export function visibleInks(inks: Inks): Inks {
  return inks.map((ink) => {
    const m = /^#?([0-9a-f]{6})$/i.exec(ink.trim());
    if (!m) return ink;
    const n = parseInt(m[1], 16);
    const r = ((n >> 16) & 255) / 255;
    const g = ((n >> 8) & 255) / 255;
    const b = (n & 255) / 255;
    const max = Math.max(r, g, b);
    const min = Math.min(r, g, b);
    const l = (max + min) / 2;
    if (l >= MIN_INK_LIGHTNESS) return ink;
    const d = max - min;
    const s = d === 0 ? 0 : d / (1 - Math.abs(2 * l - 1));
    let h = 0;
    if (d !== 0) {
      if (max === r) h = ((g - b) / d) % 6;
      else if (max === g) h = (b - r) / d + 2;
      else h = (r - g) / d + 4;
    }
    return `hsl(${Math.round(h * 60 + 360) % 360} ${Math.round(s * 100)}% ${MIN_INK_LIGHTNESS * 100}%)`;
  }) as unknown as Inks;
}

/**
 * Longest swap: slide duration (700ms) plus the stagger of the last row (8 x 110ms), with some margin, so no
 * row is cut off before it lands (see shell.css).
 */
const SWAP_MS = 1800;

/** A phone's swap: one cross-fade of the whole title, 150ms delay plus 450ms (see shell.css), with some margin. */
const PHONE_SWAP_MS = 700;

let measureCtx: CanvasRenderingContext2D | null = null;

/** Width of a word in em at the backdrop face, measured on a canvas. */
function emWidth(word: string): number {
  const fallback = Math.max(1, word.length) * 0.5;
  if (typeof document === 'undefined') return fallback;
  measureCtx ??= document.createElement('canvas').getContext('2d');
  if (!measureCtx) return fallback;
  measureCtx.font = '900 200px "Big Shoulders Display", Impact, sans-serif';
  const measured = measureCtx.measureText(word.toUpperCase()).width / 200 - 0.012 * word.length;
  return measured > 0 ? measured : fallback;
}

/**
 * The wallpaper: the playing title in giant letters, one word per row, cycling
 * through the cover's three inks. It covers the whole window: rows are centred,
 * bleed off every edge, and each row's letters are sized so the word spans the
 * full width (within limits, then stretched), so no ground shows beside a short
 * word. On change each row slides out and the new one slides in, staggered.
 * Purely decorative, hidden from assistive tech.
 *
 * On a phone (`phone`) the rows do not slide: the old title and the new one
 * cross-fade as two whole layers. Sliding words are a composited layer each,
 * under the blend of the inks and under the sheets' backdrop blur; at a phone's
 * pixel density that many large layers is more than its GPU keeps up with, and
 * the background flickers while they move.
 */
export function Backdrop({ content, phone = false }: { content: BackdropContent; phone?: boolean }) {
  const { width, height } = useViewport();
  const [, setFontsReady] = useState(0);
  const [shown, setShown] = useState<{ current: BackdropContent; leaving: BackdropContent | null }>({
    current: content,
    leaving: null,
  });

  if (shown.current.id !== content.id) {
    setShown({ current: content, leaving: shown.current });
  }

  const { current, leaving } = shown;

  useEffect(() => {
    let alive = true;
    void document.fonts?.ready.then(() => {
      if (alive) setFontsReady((n) => n + 1);
    });
    return () => {
      alive = false;
    };
  }, []);

  useEffect(() => {
    if (!leaving) return;
    const timer = window.setTimeout(() => setShown((s) => ({ ...s, leaving: null })), phone ? PHONE_SWAP_MS : SWAP_MS);
    return () => window.clearTimeout(timer);
  }, [leaving, current.id, phone]);

  const base = Math.round(width * (width <= 700 ? 0.45 : 0.26));
  const span = width * 1.04;
  const wordAt = (c: BackdropContent, row: number) => c.words[row % c.words.length];

  // Each title lays out its own rows: the leaving one keeps its sizes while it slides out, so nothing behind
  // the sheets jumps or goes missing at the moment of the change.
  const layout = (c: BackdropContent) => {
    const rows: { top: number; size: number }[] = [];
    let y = 0;
    while (y < height + base * 0.4 && rows.length < 24) {
      const size = Math.min(base * 1.7, Math.max(base * 0.6, span / emWidth(wordAt(c, rows.length))));
      rows.push({ top: y, size });
      y += size * 0.795;
    }
    const offset = (height - y) / 2;
    return rows.map((r) => ({ top: offset + r.top, size: r.size }));
  };

  type Role = '' | ' is-entering' | ' is-leaving';
  // The role goes on each word (sliding rows) or, on a phone, on the whole title.
  const layer = (c: BackdropContent, role: Role) => (
    <div className={`backdrop-set${phone ? role : ''}`} key={c.id}>
      {words(c, phone ? '' : role)}
    </div>
  );

  const words = (c: BackdropContent, role: Role) =>
    layout(c).map((r, row) => {
      const word = wordAt(c, row);
      const w = emWidth(word) * r.size;
      const scale = w < span ? span / w : 1;
      return (
        // Keyed by title and row, not by role: the entering rows stay the same elements once they have landed.
        <div className="backdrop-row" key={`${c.id}-${row}`} style={{ top: r.top, fontSize: r.size }}>
          <span className={`backdrop-word${role}`} style={{ '--row': row, color: c.inks[row % 3] } as CSSProperties}>
            <span className="backdrop-fit" style={{ translate: '-50% 0', transform: `scaleX(${scale})` }}>
              {word}
            </span>
          </span>
        </div>
      );
    });

  return (
    <div className={`backdrop${phone ? ' is-phone' : ''}`} aria-hidden="true">
      {leaving && layer(leaving, ' is-leaving')}
      {layer(current, leaving ? ' is-entering' : '')}
    </div>
  );
}
