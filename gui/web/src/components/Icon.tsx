/** Inline SVG icons from the approved sketches. Stroke icons unless marked solid. */
const icons = {
  pause: { d: 'M6 4h4v16H6zM14 4h4v16h-4z', solid: true },
  play: { d: 'M7 4.5v15l13-7.5z', solid: true },
  next: { d: 'M5 5v14l10-7zM17 5h2.5v14H17z', solid: true },
  prev: { d: 'M19 5v14L9 12zM4.5 5H7v14H4.5z', solid: true },
  shuffle: { d: 'M4 7h3l10 10h3M4 17h3l3-3M14 10l3-3h3M18 5l2 2-2 2M18 15l2 2-2 2' },
  repeat: { d: 'M5 12V9a3 3 0 0 1 3-3h10M16 4l2 2-2 2M19 12v3a3 3 0 0 1-3 3H6M8 20l-2-2 2-2' },
  volume: { d: 'M4 10v4h3l4 3V7l-4 3zM15 9a4 4 0 0 1 0 6M17.5 6.5a7.5 7.5 0 0 1 0 11' },
  heart: { d: 'M12 20.5 4.2 12.9a4.9 4.9 0 0 1 7-6.9l.8.8.8-.8a4.9 4.9 0 0 1 7 6.9z' },
  search: { d: 'M11 18a7 7 0 1 1 0-14 7 7 0 0 1 0 14zM20 20l-4-4' },
  eq: { d: 'M6 4v6M6 14v6M12 4v2M12 10v10M18 4v9M18 17v3M4 12h4M10 8h4M16 15h4' },
  moon: { d: 'M19 14.5A8 8 0 0 1 9.5 5a8 8 0 1 0 9.5 9.5z' },
  bulb: { d: 'M9.5 17.5h5M10.5 20.5h3M12 3.5a5.5 5.5 0 0 0-3.3 9.9c.5.4.8 1 .8 1.6v.5h5V15c0-.6.3-1.2.8-1.6A5.5 5.5 0 0 0 12 3.5z' },
  device: { d: 'M7 3h10a1 1 0 0 1 1 1v16a1 1 0 0 1-1 1H7a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1zM12 17a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM12 7h.01' },
  phone: { d: 'M8 2.5h8a1.5 1.5 0 0 1 1.5 1.5v16a1.5 1.5 0 0 1-1.5 1.5H8A1.5 1.5 0 0 1 6.5 20V4A1.5 1.5 0 0 1 8 2.5zM10.5 18.5h3' },
  download: { d: 'M12 4v11M7 11l5 5 5-5M5 20h14' },
  more: { d: 'M12 6h.01M12 12h.01M12 18h.01', width: 2.6 },
  grip: { d: 'M9 6h.01M15 6h.01M9 12h.01M15 12h.01M9 18h.01M15 18h.01', width: 2.6 },
  flow: { d: 'M3 9c3-3 6 3 9 0s6-3 9 0M3 15c3-3 6 3 9 0s6-3 9 0' },
  home: { d: 'M4 11l8-7 8 7v9h-5v-6H9v6H4z' },
  chart: { d: 'M5 20V10M12 20V4M19 20v-7' },
  mic: { d: 'M12 3a3 3 0 0 1 3 3v5a3 3 0 0 1-6 0V6a3 3 0 0 1 3-3zM6 11a6 6 0 0 0 12 0M12 17v4' },
  history: { d: 'M12 7v5l3 2M4 12a8 8 0 1 0 2.5-5.8M4 5v3.5h3.5' },
  plus: { d: 'M12 5v14M5 12h14' },
  eyeOff: { d: 'M4 4l16 16M10.6 6.1A9.6 9.6 0 0 1 12 6c5 0 8.5 4 9.5 6a12.4 12.4 0 0 1-2.6 3.4M6.6 7.6C4.6 8.9 3.2 10.6 2.5 12c1 2 4.5 6 9.5 6 1.6 0 3-.4 4.3-1M9.9 9.9a3 3 0 0 0 4.2 4.2' },
  check: { d: 'M5 12.5l4.5 4.5L19 7.5' },
  queue: { d: 'M4 6h16M4 12h10M4 18h10M18 12v7M15 16l3 3 3-3' },
  close: { d: 'M6 6l12 12M18 6L6 18' },
  minimise: { d: 'M6 12h12' },
  maximise: { d: 'M6.5 6.5h11v11h-11z' },
  restore: { d: 'M5.5 9.5h9v9h-9zM9.5 9.5v-4h9v9h-4' },
  block: { d: 'M12 20.5a8.5 8.5 0 1 0 0-17 8.5 8.5 0 0 0 0 17zM6 6l12 12' },
  chevron: { d: 'M9 6l6 6-6 6' },
  up: { d: 'M12 19V5M6 11l6-6 6 6' },
  down: { d: 'M12 5v14M6 13l6 6 6-6' },
  radio: { d: 'M12 12h.01M8.8 8.8a4.5 4.5 0 0 0 0 6.4M15.2 8.8a4.5 4.5 0 0 1 0 6.4M5.9 5.9a8.6 8.6 0 0 0 0 12.2M18.1 5.9a8.6 8.6 0 0 1 0 12.2', width: 2 },
  lyrics: { d: 'M5 4.5h14a1.5 1.5 0 0 1 1.5 1.5v9.5a1.5 1.5 0 0 1-1.5 1.5h-7.5L7 20.5V17H5a1.5 1.5 0 0 1-1.5-1.5V6A1.5 1.5 0 0 1 5 4.5zM8 9h8M8 12.5h5' },
} satisfies Record<string, { d: string; solid?: boolean; width?: number }>;

export type IconName = keyof typeof icons;

interface IconProps {
  name: IconName;
  size?: number;
  /** Fill a stroke icon, for example a kept heart. */
  filled?: boolean;
  className?: string;
}

/** The round arrow with the number of seconds in it: back (counter-clockwise) or forward. */
export function SkipIcon({ forward, seconds, size = 24 }: { forward: boolean; seconds: number; size?: number }) {
  return (
    <svg
      className="icon"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      aria-hidden="true"
      focusable="false"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.8}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d={forward ? 'M20.5 12a8.5 8.5 0 1 1-2.7-6.2M18.5 2.5v3.8h-3.8' : 'M3.5 12a8.5 8.5 0 1 0 2.7-6.2M5.5 2.5v3.8h3.8'} />
      <text x="12" y="15.4" textAnchor="middle" fontSize="8.6" fontWeight="700" fill="currentColor" stroke="none" fontFamily="inherit">
        {seconds}
      </text>
    </svg>
  );
}

export function Icon({ name, size = 20, filled = false, className }: IconProps) {
  const icon: { d: string; solid?: boolean; width?: number } = icons[name];
  const stroke = !icon.solid;
  return (
    <svg
      className={`icon${className ? ` ${className}` : ''}`}
      width={size}
      height={size}
      viewBox="0 0 24 24"
      aria-hidden="true"
      focusable="false"
      fill={icon.solid || filled ? 'currentColor' : 'none'}
      stroke={stroke ? 'currentColor' : undefined}
      strokeWidth={stroke ? (icon.width ?? 1.8) : undefined}
      strokeLinecap={stroke ? 'round' : undefined}
      strokeLinejoin={stroke ? 'round' : undefined}
    >
      <path d={icon.d} />
    </svg>
  );
}
