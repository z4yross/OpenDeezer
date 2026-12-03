/**
 * Private mode: while it is on, what plays is not reported to Deezer (so Flow
 * does not learn from it) and not kept in the listening history. The switch is
 * on Flow; the badge shows in the top bar on every screen while it holds. Both
 * are the computer's: a joined device does not see them.
 */
import { useEffect, useState } from 'react';
import { isPrivate, privateLine } from '../data/mixes';
import { mixes, useMixes } from '../state/mixes';
import { useIsDevice } from '../state/session';
import { Icon } from './Icon';

/** Re-render when private mode reaches its end time, so the badge goes without a report from the engine. */
function useNow(until: number): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const wait = until - Date.now();
    if (wait <= 0) return;
    const timer = window.setTimeout(() => setNow(Date.now()), Math.min(wait + 50, 2 ** 31 - 1));
    return () => window.clearTimeout(timer);
  }, [until]);
  return now;
}

/** The switch on Flow. */
export function PrivateChip({ look = 'chip' }: { look?: 'chip' | 'compact' }) {
  const device = useIsDevice();
  const state = useMixes((s) => s.private);
  const now = useNow(state.endsAt);
  if (device) return null;
  const on = state.on && state.endsAt > now;
  const line = privateLine(state, now);
  return (
    <button
      type="button"
      className={`chip private-chip${on ? ' is-on' : ''}${look === 'compact' ? ' nfm-compact' : ''}`}
      aria-pressed={on}
      title={line}
      aria-label={on ? `Private mode is on. ${line} Turn it off` : 'Private mode: listen without teaching Flow or keeping history'}
      onClick={() => mixes.setPrivate(!on)}
    >
      <Icon name="eyeOff" />
      {look === 'chip' && 'Private'}
    </button>
  );
}

/** The top bar's reminder while private mode (or a mix that does not learn) holds. */
export function PrivateBadge() {
  const device = useIsDevice();
  const state = useMixes((s) => s.private);
  const now = useNow(state.endsAt);
  if (device || !isPrivate(state, now)) return null;
  const line = privateLine(state, now);
  const manual = state.on && state.endsAt > now;
  if (!manual) {
    // A mix saved with learn off: nothing to switch here, the mix says so.
    return (
      <span className="chip has-label private-badge" role="status" title={line} aria-label={line}>
        <Icon name="eyeOff" />
        <span className="chip-label">Not learning</span>
      </span>
    );
  }
  return (
    <button type="button" className="chip has-label private-badge" title={line} aria-label={`${line} Turn private mode off`} onClick={() => mixes.setPrivate(false)}>
      <Icon name="eyeOff" />
      <span className="chip-label">Private</span>
    </button>
  );
}
