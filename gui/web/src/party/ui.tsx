/** Pieces shared by the host screen, the pairing screen and the guest page. */
import { useEffect, useState } from 'react';
import { ApiError } from '../api/http';
import { isMock } from '../api/config';
import type { PartyTrack } from '../api/types';
import { Cover } from '../components/Cover';
import { partyCodeMatrix } from '../data/mock';
import { notify } from '../state/notice';

/** "12 s" for a short wait, "5 min" for a long one. */
export const waitText = (seconds: number): string => (seconds > 90 ? `${Math.ceil(seconds / 60)} min` : `${seconds} s`);

/**
 * A sentence for a refused or failed call. Error codes come from the engine
 * (docs/web-api.md); the text shown is always written here, never taken from
 * the answer.
 */
export function explain(error: unknown): string {
  if (!(error instanceof ApiError)) return 'That did not work.';
  const wait = error.retryAfter > 0 ? ` Try again in ${waitText(error.retryAfter)}.` : ' Try again in a moment.';
  if (error.unreachable) return 'The computer running the party is not answering. Check that you are on the same Wi-Fi.';
  switch (error.message) {
    case 'skip_cooldown':
      return `A song was just skipped. Skip votes open again${error.retryAfter > 0 ? ` in ${waitText(error.retryAfter)}` : ' shortly'}.`;
    case 'rate_limited':
      return `That was a lot at once.${wait}`;
    case 'invalid_code':
      return 'That code is not right, or it has expired. Check the one shown on the host computer.';
    case 'banned':
      return 'The host has blocked this device from the party.';
    case 'invalid_nick':
      return 'Pick a name of 1 to 24 letters or numbers.';
    case 'too_many_sessions':
      return 'Too many devices have joined from this network. Ask the host.';
    case 'limit_reached':
      return 'You already have as many songs waiting as the host allows. Add another once one has played.';
    case 'duplicate':
      return 'That song is already waiting, or was played a moment ago.';
    case 'search_unavailable':
      return 'Search is not available right now: the host computer is not signed in to Deezer.';
    case 'party_exists':
      return 'A party is already running.';
    case 'ended':
      return 'The party is over.';
    case 'too_many_tokens':
      return 'That is as many connections as this computer keeps. Remove one you no longer use first.';
    case 'local_only':
      return 'That can only be changed on the computer itself.';
    case 'no_such_token':
    case 'not_found':
    case 'no_party':
    case 'no_such_session':
    case 'no_such_ban':
      return 'That is no longer there.';
    case 'not_allowed':
      if (error.reason === 'not_enough_guests') return 'Skipping needs at least two people at the party.';
      return 'The host’s rules do not allow that.';
    case 'invalid':
      return 'The host refused that.';
    default:
      if (error.status === 429) return `That was a lot at once.${wait}`;
      if (error.status === 403) return 'That is not allowed from this device.';
      if (error.status >= 500) return 'The host computer could not do that.';
      return 'That did not work.';
  }
}

/** Run a host action; a refusal becomes the one-line notice. Resolves undefined when it failed. */
export async function attempt<T>(call: () => Promise<T>): Promise<T | undefined> {
  try {
    return await call();
  } catch (error) {
    // A lost pairing or a lost engine changes the whole screen; the session handles those.
    if (!(error instanceof ApiError && (error.sessionLost || error.unreachable))) notify(explain(error));
    return undefined;
  }
}

/** A date and time as the host reads it; "" for none. */
export const when = (iso: string | null | undefined): string => {
  const date = new Date(iso ?? '');
  return Number.isNaN(date.getTime()) ? '' : date.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
};

/** Seconds left until `until` (a timestamp in ms), ticking down to 0. */
export function useCountdown(until: number): number {
  const left = () => Math.max(0, Math.ceil((until - Date.now()) / 1000));
  const [seconds, setSeconds] = useState(left);
  useEffect(() => {
    setSeconds(left());
    if (until <= Date.now()) return;
    const timer = window.setInterval(() => {
      const next = left();
      setSeconds(next);
      if (next === 0) window.clearInterval(timer);
    }, 500);
    return () => window.clearInterval(timer);
  }, [until]);
  return seconds;
}

/** "1 person", "3 people". */
export const people = (n: number): string => (n === 1 ? '1 person' : `${n} people`);

export const clockOf = (seconds: number): string => `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;

/** Artwork of a party track. Only http(s) addresses are loaded; the demo uses its drawn covers. */
export function PartyCover({ track, size }: { track: PartyTrack | null; size: number }) {
  const url = track?.coverUrl ?? '';
  const safe = isMock || /^https?:\/\//i.test(url) ? url : '';
  return <Cover id={safe} size={size} radius={Math.round(size * 0.22)} />;
}

/**
 * The QR code the engine drew (a PNG data URL). The demo has no engine, so it
 * shows a pattern that is not a code and says so.
 */
export function QrCode({ qr, size, label }: { qr: string; size: number; label: string }) {
  if (qr.startsWith('data:image/png;base64,')) {
    return <img className="pp-qr" src={qr} width={size} height={size} alt={label} draggable={false} />;
  }
  if (!isMock) return null;
  return (
    <span className="pp-qr-fake">
      <svg className="pp-qr" width={size} height={size} viewBox="0 0 25 25" role="img" aria-label="Demo pattern, not a real code">
        {partyCodeMatrix.flatMap((row, y) =>
          [...row].map((cell, x) => (cell === '1' ? <rect key={`${x}-${y}`} x={x} y={y} width="1" height="1" /> : null)),
        )}
      </svg>
      <small>Demo pattern, cannot be scanned</small>
    </span>
  );
}
