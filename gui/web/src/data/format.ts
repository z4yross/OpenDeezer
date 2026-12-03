/** Text formatting shared by every screen. */

export function formatClock(totalSeconds: number): string {
  const s = Number.isFinite(totalSeconds) ? Math.max(0, Math.floor(totalSeconds)) : 0;
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}

export function formatMinutes(totalSeconds: number): string {
  const minutes = Math.round(totalSeconds / 60);
  if (minutes < 60) return `${minutes} min`;
  return `${Math.floor(minutes / 60)} h ${String(minutes % 60).padStart(2, '0')} min`;
}

export const plural = (n: number, word: string): string => `${n} ${word}${n === 1 ? '' : 's'}`;

/** Position of `position` in `duration` as a CSS percentage. Safe when the duration is unknown. */
export function percent(position: number, duration: number): string {
  if (!(duration > 0)) return '0%';
  return `${Math.min(100, Math.max(0, (position / duration) * 100))}%`;
}

/** "3 min ago", "2 h ago", "yesterday", then a date. Both arguments are milliseconds. */
export function formatAgo(then: number, now: number): string {
  const minutes = Math.floor((now - then) / 60000);
  if (minutes < 1) return 'just now';
  if (minutes < 60) return `${minutes} min ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} h ago`;
  if (hours < 48) return 'yesterday';
  return new Date(then).toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
}

/** "26 Dec 2023" from the start of an API date ("2023-12-26 18:16:52", "2021-04-08T05:00:52.000Z"). Empty when it is not one. */
export function formatDay(value: string): string {
  const match = /^(\d{4})-(\d{2})-(\d{2})/.exec(value);
  if (!match) return '';
  const date = new Date(Number(match[1]), Number(match[2]) - 1, Number(match[3]));
  return date.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric' });
}

/**
 * Where a listener is in an episode, as the row shows it. Nothing when the
 * episode was not started, or when its length is unknown and it is not played.
 */
export function episodeProgress(durationMs: number, positionMs: number, played: boolean): { label: string; fraction: number } | null {
  if (played) return { label: 'Played', fraction: 1 };
  if (!(durationMs > 0) || !(positionMs > 0)) return null;
  const left = Math.max(0, durationMs - positionMs);
  // Within the last half minute counts as heard to the end.
  if (left < 30_000) return { label: 'Played', fraction: 1 };
  return { label: `${formatMinutes(Math.max(60, left / 1000))} left`, fraction: Math.min(1, positionMs / durationMs) };
}
