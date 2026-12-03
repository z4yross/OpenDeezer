/**
 * Pure rules of the party screens: which snapshot wins, when a failed call is
 * final, what the end of the stream says. No imports, so they run under
 * `node --test` as they are.
 */

export type EndReason = 'ended' | 'kicked' | 'banned' | 'left' | 'revoked' | 'replaced' | 'expired';

const reasons: readonly string[] = ['ended', 'kicked', 'banned', 'left', 'revoked', 'replaced', 'expired'];

interface Versioned {
  partyId: string;
  version: number;
}

/**
 * The snapshot to keep. Answers and stream events race: a slower answer must
 * not put an older list back. Another party (a new `partyId`) always wins.
 */
export function newerSnapshot<T extends Versioned>(current: T | null | undefined, next: T): T {
  if (!current || current.partyId !== next.partyId) return next;
  return next.version >= current.version ? next : current;
}

/**
 * Statuses after which following a party is over: the session is gone (401),
 * the caller is not part of a party (403), there is no party (404) or it
 * ended (410). Anything else is worth another try.
 */
export function isFinalStatus(status: number): boolean {
  return status === 401 || status === 403 || status === 404 || status === 410;
}

/** The reason carried by `event: end` (`{"reason": "kicked"}`); "" when it names none this app knows. */
export function endReasonOf(data: string): EndReason | '' {
  try {
    const reason = (JSON.parse(data) as { reason?: unknown } | null)?.reason;
    return typeof reason === 'string' && reasons.includes(reason) ? (reason as EndReason) : '';
  } catch {
    return '';
  }
}

/** A blocked device as the host reads it: the name of the guest when known, the address always. */
export function banText(ban: { address: string; nick: string }): { title: string; note: string } {
  const nick = (ban.nick ?? '').trim();
  return nick ? { title: nick, note: ban.address } : { title: ban.address, note: '' };
}

/** A paired device as the host reads it: its label first, the address second. */
export function deviceText(device: { label?: string; remoteIp: string; current: boolean }): { title: string; note: string } {
  const label = (device.label ?? '').trim();
  const title = label || device.remoteIp || 'A paired device';
  const notes = [device.current ? 'this device' : '', label ? device.remoteIp : ''].filter(Boolean);
  return { title, note: notes.join(' · ') };
}

/**
 * Where a host move should send an entry. `index` is the final 0-based
 * position in `entries`, the pinned entry at 0 included; the pinned entry
 * cannot move and nothing goes above it. Null when the move is not possible.
 */
export function moveTarget(entries: readonly { pinned: boolean }[], from: number, step: -1 | 1): number | null {
  const entry = entries[from];
  if (!entry || entry.pinned) return null;
  const first = entries[0]?.pinned ? 1 : 0;
  const to = from + step;
  return to < first || to >= entries.length ? null : to;
}
