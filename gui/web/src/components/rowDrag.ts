/**
 * Reordering a list by dragging a row's handle, with Pointer Events: the same
 * code for a mouse (browser, desktop window) and a finger (phones, the Android
 * app). HTML5 drag and drop is not used: it does nothing on touch screens, and
 * a WebView host may take it for a file drop.
 *
 * The handle gets `touch-action: none` (styles/queue.css) so a finger on it
 * drags the row instead of scrolling the list; anywhere else the list scrolls
 * as usual. While a row is held near the top or bottom of the scrolling box,
 * the box scrolls.
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import type { KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent } from 'react';
import { toLayout } from '../scale';
import { dropIndex } from '../state/reorder';

/** What the list draws while a row is held. */
export interface RowDragView {
  /** The held row. */
  from: number;
  /** Where it would land now. */
  to: number;
  /** How far the held row is from where it started, in px. */
  dy: number;
  /** The held row's height: how far the rows it passes slide. */
  pitch: number;
}

interface Hold extends RowDragView {
  /** What the caller said the held row is (handed back to `onMove`). */
  key: string;
  pointerId: number;
  handle: HTMLElement;
  scroller: HTMLElement | null;
  /**
   * Row middles at the start, in list-content coordinates (they do not change while scrolling).
   * Layout pixels, as scrollTop and the transforms are: under the big-screen zoom (scale.ts) a
   * rect or a pointer position is in window pixels and goes through `toLayout` first.
   */
  mids: number[];
  /** Pointer position at the start, in list-content coordinates (layout pixels). */
  startY: number;
  /** Pointer position now, in window pixels (as the scrolling box's rect is). */
  clientY: number;
  frame: number;
}

/** Within this many px of the scrolling box's top or bottom, a held row scrolls it. */
const EDGE_PX = 48; // window pixels
/** Fastest auto-scroll, px per frame, reached at the very edge. */
const SCROLL_MAX_PX = 14;

function scrollParent(el: HTMLElement): HTMLElement | null {
  for (let at = el.parentElement; at; at = at.parentElement) {
    const { overflowY } = window.getComputedStyle(at);
    if ((overflowY === 'auto' || overflowY === 'scroll') && at.scrollHeight > at.clientHeight) return at;
  }
  return null;
}

/** How far up and down the held row may go: 1px past the first and the last row's middle, so it can land first or last. */
const reach = (h: Hold): [number, number] => [h.mids[0] - h.mids[h.from] - 1, h.mids[h.mids.length - 1] - h.mids[h.from] + 1];

const scrollTopOf = (scroller: HTMLElement | null): number => (scroller ? scroller.scrollTop : 0);

/**
 * `rowSelector` picks the draggable rows among the list's children, in order.
 * `onMove(from, to, key)` is called once, on release, when the row lands
 * elsewhere; also from the keyboard (arrow keys on a focused handle). `key` is
 * the one given to `handleProps` when the row was picked up, so the caller can
 * tell whether its list changed under the held row.
 */
export function useRowDrag<T extends HTMLElement>(rowSelector: string, onMove: (from: number, to: number, key: string) => void) {
  const list = useRef<T>(null);
  const hold = useRef<Hold | null>(null);
  const [view, setView] = useState<RowDragView | null>(null);
  const moveRef = useRef(onMove);
  moveRef.current = onMove;

  const show = useCallback((h: Hold) => {
    // The held row stays between the first and the last row there were when it was picked up
    // (an endless list can grow while it is held; it lands among the rows it was shown).
    const raw = toLayout(h.clientY) + scrollTopOf(h.scroller) - h.startY;
    const [low, high] = reach(h);
    const dy = Math.min(high, Math.max(low, raw));
    h.dy = dy;
    h.to = dropIndex(h.mids, h.from, h.mids[h.from] + dy);
    setView({ from: h.from, to: h.to, dy, pitch: h.pitch });
  }, []);

  const finish = useCallback((commit: boolean) => {
    const h = hold.current;
    if (!h) return;
    hold.current = null;
    window.cancelAnimationFrame(h.frame);
    if (h.handle.hasPointerCapture(h.pointerId)) h.handle.releasePointerCapture(h.pointerId);
    setView(null);
    if (commit && h.to !== h.from) moveRef.current(h.from, h.to, h.key);
  }, []);

  // Scroll the box while the held row is near one of its edges.
  const tick = useCallback(() => {
    const h = hold.current;
    if (!h) return;
    h.frame = window.requestAnimationFrame(tick);
    const box = h.scroller;
    if (!box) return;
    const r = box.getBoundingClientRect();
    let step = 0;
    if (h.clientY < r.top + EDGE_PX) step = -Math.ceil(SCROLL_MAX_PX * Math.min(1, (r.top + EDGE_PX - h.clientY) / EDGE_PX));
    else if (h.clientY > r.bottom - EDGE_PX) step = Math.ceil(SCROLL_MAX_PX * Math.min(1, (h.clientY - (r.bottom - EDGE_PX)) / EDGE_PX));
    // Not past the first or the last row: there is nowhere further to land.
    const [low, high] = reach(h);
    if (step === 0 || (step > 0 && h.dy >= high) || (step < 0 && h.dy <= low)) return;
    const before = box.scrollTop;
    box.scrollTop = before + step;
    if (box.scrollTop !== before) show(h);
  }, [show]);

  useEffect(() => () => finish(false), [finish]);

  // Escape drops the row back where it was.
  useEffect(() => {
    if (!view) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      finish(false);
    };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [view, finish]);

  /** Props for the handle of row `at` of `count`. */
  const handleProps = (at: number, count: number, key: string) => ({
    onPointerDown: (e: ReactPointerEvent<HTMLElement>) => {
      if (hold.current || !e.isPrimary || (e.pointerType === 'mouse' && e.button !== 0)) return;
      const ul = list.current;
      if (!ul) return;
      const rows = [...ul.querySelectorAll<HTMLElement>(rowSelector)];
      if (!rows[at]) return;
      // No text selection, no native image drag, no focus ring from the press.
      e.preventDefault();
      const scroller = scrollParent(ul);
      const top = scrollTopOf(scroller);
      const mids = rows.map((row) => {
        const b = row.getBoundingClientRect();
        return toLayout(b.top + b.height / 2) + top;
      });
      const handle = e.currentTarget;
      handle.setPointerCapture(e.pointerId);
      const h: Hold = {
        key,
        from: at,
        to: at,
        dy: 0,
        pitch: toLayout(rows[at].getBoundingClientRect().height),
        pointerId: e.pointerId,
        handle,
        scroller,
        mids,
        startY: toLayout(e.clientY) + top,
        clientY: e.clientY,
        frame: 0,
      };
      hold.current = h;
      setView({ from: at, to: at, dy: 0, pitch: h.pitch });
      h.frame = window.requestAnimationFrame(tick);
    },
    onPointerMove: (e: ReactPointerEvent<HTMLElement>) => {
      const h = hold.current;
      if (!h || e.pointerId !== h.pointerId) return;
      e.preventDefault();
      h.clientY = e.clientY;
      show(h);
    },
    onPointerUp: (e: ReactPointerEvent<HTMLElement>) => {
      if (hold.current?.pointerId === e.pointerId) finish(true);
    },
    onPointerCancel: (e: ReactPointerEvent<HTMLElement>) => {
      if (hold.current?.pointerId === e.pointerId) finish(false);
    },
    onLostPointerCapture: (e: ReactPointerEvent<HTMLElement>) => {
      if (hold.current?.pointerId === e.pointerId) finish(true);
    },
    onKeyDown: (e: ReactKeyboardEvent<HTMLElement>) => {
      if (hold.current) return;
      const to = e.key === 'ArrowUp' ? at - 1 : e.key === 'ArrowDown' ? at + 1 : e.key === 'Home' ? 0 : e.key === 'End' ? count - 1 : -1;
      if (to < 0 || to >= count || to === at) return;
      e.preventDefault();
      moveRef.current(at, to, key);
    },
  });

  return { list, view, handleProps };
}
