import { useId } from 'react';

/**
 * The OpenDeezer mark: a D too big for its tile, with the O as its counter.
 * Lit from the right edge by the three inks of the playing cover, with film
 * grain inside the letter. Colours come from the --ink-N custom properties.
 */
/** `bare` drops the dark app-icon tile: just the mark, for places where it stands on the page itself. */
export function Logo({ size = 28, className, bare = false }: { size?: number; className?: string; bare?: boolean }) {
  const id = useId().replace(/:/g, '');
  const clip = `${id}-clip`;
  const blur = `${id}-blur`;
  const grain = `${id}-grain`;
  return (
    <svg
      className={className}
      width={size}
      height={size}
      viewBox="0 0 240 240"
      aria-hidden="true"
      style={{ borderRadius: bare ? undefined : '22.5%', flex: 'none', display: 'block' }}
    >
      <defs>
        <clipPath id={clip}>
          <path
            clipRule="evenodd"
            d="M-20-14h124a134 134 0 0 1 0 268H-20zM112 54a42 42 0 0 0-42 42v48a42 42 0 0 0 84 0V96a42 42 0 0 0-42-42z"
          />
        </clipPath>
        <filter id={blur} x="-50%" y="-50%" width="200%" height="200%">
          <feGaussianBlur stdDeviation="26" />
        </filter>
        <filter id={grain} x="0" y="0" width="100%" height="100%">
          <feTurbulence type="fractalNoise" baseFrequency=".75" numOctaves="3" seed="11" />
          <feColorMatrix type="matrix" values="0 0 0 0 1  0 0 0 0 1  0 0 0 0 1  2.4 0 0 0 -.9" />
        </filter>
      </defs>
      {!bare && <rect width="240" height="240" fill="#0b0a16" />}
      <g clipPath={`url(#${clip})`}>
        <rect width="240" height="240" fill="#16132a" />
        <g filter={`url(#${blur})`}>
          <circle cx="230" cy="120" r="110" fill="var(--ink-1, #ff5a36)" />
          <circle cx="150" cy="250" r="80" fill="var(--ink-3, #3d39e0)" />
          <circle cx="170" cy="-10" r="70" fill="var(--ink-2, #ffb347)" />
        </g>
        <rect
          width="240"
          height="240"
          filter={`url(#${grain})`}
          opacity=".7"
          style={{ mixBlendMode: 'overlay' }}
        />
      </g>
    </svg>
  );
}
