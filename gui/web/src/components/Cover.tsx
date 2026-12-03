import { useState } from 'react';
import type { CSSProperties, ReactNode } from 'react';
import type { CoverId, CoverRef } from '../data/types';

/** Synthetic cover art from the sketches. Real artwork replaces this at runtime. */
const art: Record<CoverId, { box: number; shapes: ReactNode }> = {
  c1: {
    box: 400,
    shapes: (
      <>
        <rect width="400" height="400" fill="#2a1b78" />
        <rect y="150" width="400" height="60" fill="#c83e5a" />
        <circle cx="200" cy="210" r="112" fill="#ff5a36" />
        <circle cx="200" cy="210" r="70" fill="#ffb347" />
        <rect y="210" width="400" height="190" fill="#0c2f5e" />
        <rect x="100" y="232" width="200" height="12" fill="#ff7a45" />
        <rect x="130" y="266" width="140" height="10" fill="#ff7a45" />
        <rect x="160" y="298" width="80" height="8" fill="#ff7a45" />
      </>
    ),
  },
  c2: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#2bb3a3" />
        <circle cx="36" cy="36" r="24" fill="#f3ead6" />
        <rect y="72" width="100" height="16" fill="#0b0a24" />
      </>
    ),
  },
  c3: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#ff6b2c" />
        <circle cx="100" cy="100" r="70" fill="#17163a" />
        <rect x="12" y="12" width="26" height="6" fill="#17163a" />
      </>
    ),
  },
  c4: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#f6a5c6" />
        <path d="M50 14 86 50 50 86 14 50z" fill="#0f4d3a" />
      </>
    ),
  },
  c5: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#2f6fde" />
        <rect y="44" width="100" height="12" fill="#fff" />
        <rect x="44" width="12" height="100" fill="#e23d3d" />
      </>
    ),
  },
  c6: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#111" />
        <circle cx="50" cy="50" r="28" fill="none" stroke="#f2c230" strokeWidth="12" />
      </>
    ),
  },
  c7: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#12b89a" />
        <rect x="18" y="18" width="64" height="64" fill="none" stroke="#f3ead6" strokeWidth="6" />
        <rect x="36" y="36" width="28" height="28" fill="#f3ead6" />
      </>
    ),
  },
  c8: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#3d39e0" />
        <circle cx="28" cy="50" r="14" fill="#f3ead6" />
        <circle cx="56" cy="50" r="14" fill="#ffb347" />
        <circle cx="82" cy="50" r="10" fill="#f3ead6" />
      </>
    ),
  },
  c9: {
    box: 100,
    shapes: (
      <>
        <rect width="100" height="100" fill="#c83e5a" />
        <rect width="50" height="100" fill="#7a2a78" />
        <circle cx="50" cy="50" r="22" fill="#ffe27a" />
      </>
    ),
  },
};

/**
 * Resolves once the cover can be drawn without an empty frame: at once for a demo cover or none, after the
 * artwork is fetched and decoded otherwise (also when that fails: the blank tile is ready too).
 */
export function coverReady(id: CoverRef): Promise<void> {
  if (!id || id in art) return Promise.resolve();
  const img = new Image();
  img.src = id;
  return img.decode().catch(() => undefined);
}

interface CoverProps {
  /** A demo cover id, an artwork URL, or "" for none. */
  id: CoverRef;
  /** Fixed pixel size. Omit to fill the parent's width (square). */
  size?: number;
  radius?: number | string;
  className?: string;
}

export function Cover({ id, size, radius = 12, className }: CoverProps) {
  const [failed, setFailed] = useState('');
  const style: CSSProperties = {
    borderRadius: radius,
    ...(size ? { width: size, height: size } : { width: '100%', aspectRatio: '1' }),
  };
  const classes = `cover${className ? ` ${className}` : ''}`;
  const drawn = art[id as CoverId] as (typeof art)[CoverId] | undefined;
  if (!drawn) {
    // Real artwork, or the blank tile when there is none or it did not load.
    if (!id || failed === id) return <span className={`${classes} cover-blank`} style={style} aria-hidden="true" />;
    return (
      <img
        className={`${classes} cover-art`}
        style={style}
        src={id}
        alt=""
        loading="lazy"
        decoding="async"
        draggable={false}
        onError={() => setFailed(id)}
      />
    );
  }
  const { box, shapes } = drawn;
  return (
    <svg
      className={classes}
      style={style}
      viewBox={`0 0 ${box} ${box}`}
      aria-hidden="true"
      focusable="false"
    >
      {shapes}
    </svg>
  );
}
