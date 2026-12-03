/**
 * The phone's big cover as a carousel: drag it left for the next track, right for the previous one. The cover
 * follows the finger with its neighbours at its sides; let go far or fast enough and it slides out while the
 * neighbour slides in, otherwise it goes back. The skip itself is the transport's (`player.next` /
 * `player.prev`), so a late "previous" restarts the track there as the button does, and the cover goes back.
 *
 * Pointer Events, so a finger, a pen and a mouse all work. `touch-action: pan-y` (screens.css) leaves vertical
 * scrolling to the browser, which cancels the pointer when it takes over. A touch starting at the very edge
 * of the screen is left alone: Android's back gesture starts there. The arithmetic is in state/swipe.ts.
 */
import { useEffect, useRef, useState } from 'react';
import type { CSSProperties, PointerEvent as ReactPointerEvent, ReactNode, TransitionEvent } from 'react';
import { getTrack } from '../data/catalog';
import type { CoverRef } from '../data/types';
import { toLayout } from '../scale';
import { player, usePlayer } from '../state/player';
import { dragOffset, lockAxis, neighbours, releaseWay, skipOutcome, startsAtEdge, velocityOf } from '../state/swipe';
import type { Axis, Neighbours, Sample, SkipWay } from '../state/swipe';
import { Cover } from './Cover';

/** Space between the cover and a neighbour, px. */
const GAP_PX = 24;
const OUT_MS = 260;
const BACK_MS = 320;
/** The longest the slid-out cover waits for the engine to change track before it comes back. */
const WAIT_MS = 2500;

interface Hold {
  pointerId: number;
  x: number;
  y: number;
  axis: Axis;
  samples: Sample[];
  dx: number;
}

/**
 * idle: at rest. drag: under a finger. out: slid out after a skip, until the new track's cover is drawn.
 * back: on its way back to the middle.
 */
type Phase = 'idle' | 'drag' | 'out' | 'back';

const reducedMotion = (): boolean => window.matchMedia('(prefers-reduced-motion: reduce)').matches;

interface CoverSwipeProps {
  /** The cover drawn in the middle now (it can lag behind the track while the new artwork loads). */
  cover: CoverRef;
  /** Radius of the neighbours, as the cover's. */
  radius: number;
  children: ReactNode;
}

export function CoverSwipe({ cover, radius, children }: CoverSwipeProps) {
  const box = useRef<HTMLDivElement>(null);
  const hold = useRef<Hold | null>(null);
  /** Set by a drag, so the click that ends it does not open the album. */
  const dragged = useRef(false);
  const [phase, setPhase] = useState<Phase>('idle');
  /** While the cover moves, its neighbours stay the ones it started with, whatever the queue does meanwhile. */
  const [frozen, setFrozen] = useState<Neighbours | null>(null);
  /** After a skip: the track it left, and whether the slide out is over. */
  const [left, setLeft] = useState<{ from: string; slid: boolean } | null>(null);

  const queue = usePlayer((s) => s.queue);
  const index = usePlayer((s) => s.index);
  const currentId = usePlayer((s) => s.currentId);
  const shuffle = usePlayer((s) => s.shuffle);
  const repeatMode = usePlayer((s) => s.repeatMode);
  const endless = usePlayer((s) => s.endless);
  const live = neighbours({ queue, index, currentId, shuffle, repeatMode, endless });
  const sides = frozen ?? live;

  const place = (x: number, ms: number) => {
    const el = box.current;
    if (!el) return;
    el.style.transition = ms > 0 ? `transform ${ms}ms var(--swap-ease)` : 'none';
    el.style.transform = x === 0 ? '' : `translate3d(${x}px, 0, 0)`;
  };

  const settle = () => {
    place(0, 0);
    setPhase('idle');
    setFrozen(null);
    setLeft(null);
  };

  const goBack = () => {
    const el = box.current;
    if (!el || reducedMotion() || !el.style.transform) return settle();
    setPhase('back');
    place(0, BACK_MS);
  };

  // Slid out: back to the middle, at once, as soon as the new track's cover is the one drawn there.
  const newCover = getTrack(currentId).cover;
  useEffect(() => {
    if (phase !== 'out' || !left) return;
    if (left.slid && currentId !== left.from && cover === newCover) settle();
  }, [phase, left, currentId, cover, newCover]);

  // An engine that never answers: the old cover comes back.
  useEffect(() => {
    if (phase !== 'out') return;
    const timer = window.setTimeout(goBack, WAIT_MS);
    return () => window.clearTimeout(timer);
  }, [phase]);

  const skip = (way: SkipWay) => {
    const before = player.getState();
    if (way === 'next') player.next();
    else player.prev();
    const after = player.getState();
    // The same track from its start: the cover stays.
    if (skipOutcome(before, after) === 'restarted' || reducedMotion()) return goBack();
    const width = box.current?.offsetWidth ?? 0;
    setLeft({ from: before.currentId, slid: false });
    setPhase('out');
    place((way === 'next' ? -1 : 1) * (width + GAP_PX), OUT_MS);
  };

  const onPointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (phase === 'out' || hold.current || !e.isPrimary || (e.pointerType === 'mouse' && e.button !== 0)) return;
    dragged.current = false;
    if (startsAtEdge(e.clientX, window.innerWidth)) return;
    if (!live.canPrev && !live.canNext) return;
    hold.current = { pointerId: e.pointerId, x: e.clientX, y: e.clientY, axis: 'pending', samples: [], dx: 0 };
  };

  const onPointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const h = hold.current;
    if (!h || e.pointerId !== h.pointerId) return;
    const dx = toLayout(e.clientX - h.x);
    if (h.axis === 'pending') {
      h.axis = lockAxis(dx, toLayout(e.clientY - h.y));
      if (h.axis === 'y') {
        hold.current = null;
        return;
      }
      if (h.axis === 'pending') return;
      e.currentTarget.setPointerCapture(e.pointerId);
      dragged.current = true;
      setFrozen(live);
      setPhase('drag');
    }
    h.dx = dx;
    h.samples.push({ x: dx, t: e.timeStamp });
    if (h.samples.length > 8) h.samples.shift();
    place(dragOffset(dx, sides.canPrev, sides.canNext), 0);
  };

  const onPointerUp = (e: ReactPointerEvent<HTMLDivElement>) => {
    const h = hold.current;
    if (!h || e.pointerId !== h.pointerId) return;
    hold.current = null;
    if (h.axis !== 'x') return;
    // The click that may follow this release is swallowed (onClickCapture); a later one is not.
    window.setTimeout(() => (dragged.current = false), 400);
    const way = releaseWay({
      dx: h.dx,
      velocity: velocityOf(h.samples),
      width: box.current?.offsetWidth ?? 0,
      canPrev: sides.canPrev,
      canNext: sides.canNext,
    });
    if (way) skip(way);
    else goBack();
  };

  const onPointerCancel = (e: ReactPointerEvent<HTMLDivElement>) => {
    const h = hold.current;
    if (!h || e.pointerId !== h.pointerId) return;
    hold.current = null;
    if (h.axis === 'x') goBack();
  };

  const onTransitionEnd = (e: TransitionEvent<HTMLDivElement>) => {
    if (e.target !== e.currentTarget || e.propertyName !== 'transform') return;
    if (phase === 'back') settle();
    else if (phase === 'out') setLeft((l) => (l ? { ...l, slid: true } : l));
  };

  const ghost = (id: string, side: 'prev' | 'next') => (
    <div className={`cover-swipe-ghost is-${side}`} aria-hidden="true">
      <Cover id={id ? getTrack(id).cover : ''} radius={radius} />
    </div>
  );

  return (
    <div
      ref={box}
      className={`cover-swipe${phase === 'idle' ? '' : ' is-moving'}`}
      style={{ '--cover-swipe-gap': `${GAP_PX}px` } as CSSProperties}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={onPointerUp}
      onPointerCancel={onPointerCancel}
      onTransitionEnd={onTransitionEnd}
      onDragStart={(e) => e.preventDefault()}
      onClickCapture={(e) => {
        if (!dragged.current) return;
        dragged.current = false;
        e.preventDefault();
        e.stopPropagation();
      }}
    >
      {sides.canPrev && ghost(sides.prevId, 'prev')}
      {children}
      {sides.canNext && ghost(sides.nextId, 'next')}
    </div>
  );
}
