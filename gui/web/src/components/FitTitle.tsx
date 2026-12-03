/**
 * A large title that fits its box: drawn at the stylesheet's size when it fits in the lines the stylesheet gives it
 * (--title-lines), else a step smaller (titleFit.ts); a title too long even at the smallest step is cut at a word,
 * with an ellipsis, to those lines. The full title stays its tooltip and accessible name.
 *
 * The cut is measured rather than left to line-clamp: the display type's leading is tighter than its letters, so a
 * clamped box either clips the last line's descenders or shows the tops of the hidden line under it.
 */
import { useLayoutEffect, useRef } from 'react';
import type { RefObject } from 'react';
import { clampLines, fitsBox, lineHeightPx, longestFitting, pickFit, shorten } from './titleFit';

/** Lines a title may take when its rule does not say (--title-lines). */
const DEFAULT_LINES = 3;

/** Whether the title, as drawn now, fits in `lines` lines. */
function fitsAt(el: HTMLElement, padY: number, lines: number): boolean {
  const css = getComputedStyle(el);
  return fitsBox(
    {
      textHeight: el.scrollHeight - padY,
      lineHeight: lineHeightPx(css.lineHeight, parseFloat(css.fontSize)),
      textWidth: el.scrollWidth,
      boxWidth: el.clientWidth,
    },
    lines,
  );
}

function fit(el: HTMLElement, text: string): void {
  // The text is React's single text node; a cut from the last fit is put back first (React only rewrites it when
  // `text` changes, and then this runs again).
  const node = el.firstChild;
  if (!(node instanceof Text)) return;
  if (node.data !== text) node.data = text;
  el.style.removeProperty('font-size');
  const lines = clampLines(getComputedStyle(el).getPropertyValue('--title-lines').trim(), DEFAULT_LINES);
  // While measuring: no clamp and no breaks inside words, so every line and a too-wide word show in the sizes read.
  el.dataset.fitting = 'size';
  const css = getComputedStyle(el);
  const base = parseFloat(css.fontSize);
  const padY = parseFloat(css.paddingTop) + parseFloat(css.paddingBottom);
  const draw = (scale: number) => {
    if (scale === 1) el.style.removeProperty('font-size');
    else el.style.fontSize = `${Math.round(base * scale * 10) / 10}px`;
  };
  const scale = pickFit((s) => {
    draw(s);
    return fitsAt(el, padY, lines);
  });
  draw(scale);
  // Still too long at the smallest step: words may break now (one word wider than the box), and the title is cut.
  el.dataset.fitting = 'cut';
  if (!fitsAt(el, padY, lines)) {
    const n = longestFitting(text.length - 1, (k) => {
      node.data = shorten(text, k);
      return fitsAt(el, padY, lines);
    });
    node.data = shorten(text, n);
  }
  delete el.dataset.fitting;
}

/** Fit `ref`'s title again whenever its text, its box's width or the window changes. */
export function useFitTitle(ref: RefObject<HTMLElement | null>, text: string): void {
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    let width = -1;
    const run = () => fit(el, text);
    run();
    const box = el.parentElement;
    const ro = new ResizeObserver(() => {
      // Only a change of width: the title's own height changing its box's height must not fit it again.
      const w = box?.clientWidth ?? 0;
      if (w === width) return;
      width = w;
      run();
    });
    if (box) ro.observe(box);
    window.addEventListener('resize', run);
    let alive = true;
    // The display font may arrive after the first layout; its widths are the ones that count.
    void document.fonts?.ready.then(() => alive && run());
    return () => {
      alive = false;
      ro.disconnect();
      window.removeEventListener('resize', run);
    };
  }, [ref, text]);
}

interface FitTitleProps {
  /** What is drawn large. */
  text: string;
  /** The whole title, for the tooltip and the accessible name, when `text` is only part of it or may be cut. */
  full?: string;
  className?: string;
}

/** An h1 that fits its box (see the module comment). */
export function FitTitle({ text, full = text, className }: FitTitleProps) {
  const ref = useRef<HTMLHeadingElement>(null);
  useFitTitle(ref, text);
  return (
    <h1 ref={ref} className={className ? `fit-title ${className}` : 'fit-title'} title={full} aria-label={full}>
      {text}
    </h1>
  );
}
