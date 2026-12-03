/** Pieces shared by the Remote screen, its "other apps" section and the screens a joining device sees. */
import { useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Icon } from '../components/Icon';
import { ApiError } from '../api/http';
import { isMock } from '../api/config';
import { demoCodeMatrix } from '../data/mock';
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
  if (error.unreachable) return 'The engine is not answering.';
  switch (error.message) {
    case 'rate_limited':
      return `That was a lot at once.${wait}`;
    case 'sync_off':
      return 'Remote is off, so there is no link to replace. Switch it on first.';
    case 'too_many_tokens':
      return 'That is as many connections as this computer keeps. Remove one you no longer use first.';
    case 'local_only':
    case 'forbidden_for_devices':
      return 'That can only be changed on the computer itself.';
    case 'no_such_token':
    case 'no_such_session':
    case 'not_found':
      return 'That is no longer there.';
    default:
      if (error.status === 429) return `That was a lot at once.${wait}`;
      if (error.status === 403) return 'That is not allowed from this device.';
      return 'That did not work.';
  }
}

/** Run an action of the Remote screen; a refusal becomes the one-line notice. Resolves undefined when it failed. */
export async function attempt<T>(call: () => Promise<T>): Promise<T | undefined> {
  try {
    return await call();
  } catch (error) {
    // A lost session or a lost engine changes the whole screen; the session handles those.
    if (!(error instanceof ApiError && (error.sessionLost || error.unreachable))) notify(explain(error));
    return undefined;
  }
}

/** A date and time as the owner reads it; "" for none. */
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
        {demoCodeMatrix.flatMap((row, y) =>
          [...row].map((cell, x) => (cell === '1' ? <rect key={`${x}-${y}`} x={x} y={y} width="1" height="1" /> : null)),
        )}
      </svg>
      <small>Demo pattern, cannot be scanned</small>
    </span>
  );
}

/**
 * A QR code, large, for a phone held up from across the room: the Remote screen's link, or an invite shown on the
 * owner's phone. A modal dialog: focus goes in, stays among its buttons and returns to where it was when the dialog
 * goes away. Escape and the Close button call onClose; `children` are more buttons under the code.
 */
export function BigCode({
  qr, title, text, label, onClose, children,
}: { qr: string; title: string; text: string; label: string; onClose: () => void; children?: ReactNode }) {
  const root = useRef<HTMLDivElement>(null);
  const close = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const before = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    close.current?.focus();
    const buttons = () => [...(root.current?.querySelectorAll<HTMLButtonElement>('button:not(:disabled)') ?? [])];
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        onClose();
      } else if (event.key === 'Tab') {
        event.preventDefault();
        const list = buttons();
        if (list.length === 0) return;
        const at = list.indexOf(document.activeElement as HTMLButtonElement);
        list[(at + (event.shiftKey ? list.length - 1 : 1)) % list.length].focus();
      }
    };
    const onFocus = (event: FocusEvent) => {
      if (!root.current?.contains(event.target as Node)) close.current?.focus();
    };
    window.addEventListener('keydown', onKey);
    document.addEventListener('focusin', onFocus);
    return () => {
      window.removeEventListener('keydown', onKey);
      document.removeEventListener('focusin', onFocus);
      if (before?.isConnected) before.focus();
    };
  }, [onClose]);
  return (
    <div ref={root} className="pp-big" role="dialog" aria-modal="true" aria-label={label}>
      <button ref={close} type="button" className="pp-btn pp-big-close" onClick={onClose}>
        <Icon name="close" size={18} />
        Close
      </button>
      <h2>{title}</h2>
      <p>{text}</p>
      <QrCode qr={qr} size={360} label={`QR code: ${label}`} />
      {children}
    </div>
  );
}
