/**
 * Pure pieces of the event subscription: the text/event-stream parser and the
 * reconnect schedule. No imports, so they run under `node --test` as they are.
 */

export interface SseEvent {
  /** "message" when the stream names none. */
  event: string;
  data: string;
}

/**
 * Incremental parser for text/event-stream. Feed it decoded chunks as they
 * arrive, split anywhere; it calls `onEvent` once per complete event. Comment
 * lines (the engine's `: keepalive`) produce no event.
 */
export function createSseParser(onEvent: (event: SseEvent) => void): { feed(chunk: string): void } {
  let buffer = '';
  let event = '';
  let data: string[] = [];

  const dispatch = () => {
    if (data.length > 0) onEvent({ event: event || 'message', data: data.join('\n') });
    event = '';
    data = [];
  };

  const line = (text: string) => {
    if (text === '') return dispatch();
    if (text.startsWith(':')) return;
    const colon = text.indexOf(':');
    const field = colon < 0 ? text : text.slice(0, colon);
    let value = colon < 0 ? '' : text.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'event') event = value;
    else if (field === 'data') data.push(value);
  };

  return {
    feed(chunk: string) {
      buffer += chunk;
      for (;;) {
        const end = buffer.search(/\r\n|\n|\r/);
        if (end < 0) return;
        // A lone "\r" at the very end may be the first half of "\r\n": wait for more.
        if (buffer[end] === '\r' && end === buffer.length - 1) return;
        const width = buffer[end] === '\r' && buffer[end + 1] === '\n' ? 2 : 1;
        line(buffer.slice(0, end));
        buffer = buffer.slice(end + width);
      }
    },
  };
}

/** Wait before reconnect attempt `attempt` (1-based): 1 s, 2 s, 4 s, ... capped. */
export function backoffDelay(attempt: number, baseMs = 1000, maxMs = 15000): number {
  const n = Math.max(1, Math.floor(attempt));
  return Math.min(maxMs, baseMs * 2 ** Math.min(n - 1, 16));
}

/**
 * How long a joined device goes without an answer, with its page on screen, before the link counts as down. A
 * phone that was locked or in a pocket comes back with its Wi-Fi asleep: the first requests after the unlock
 * fail, and a few seconds later everything works again. That is not a lost computer.
 */
export const DEVICE_DOWN_AFTER_MS = 12_000;

/**
 * Whether failed polls mean the link is down. `failingForMs` is how long nothing has answered while the page was
 * on screen; a hidden page decides nothing (its requests are frozen or cut by the browser, whatever the engine
 * does). `graceMs` 0 is the computer's own window: two failures in a row are enough there.
 */
export function linkIsDown(failures: number, failingForMs: number, hidden: boolean, graceMs: number, minFailures = 2): boolean {
  if (failures < minFailures) return false;
  if (graceMs <= 0) return true;
  return !hidden && failingForMs >= graceMs;
}

/**
 * Counts the failed polls in a row for the poll loop and says when they mean the link is down. The time that
 * counts is time without an answer with the page on screen: a failure while the page is hidden restarts it, and
 * so does the page coming back on screen (`shownAt`, the moment it last became visible), because a phone that
 * was locked for a minute has not been failing for a minute, and its first requests after the unlock fail while
 * the Wi-Fi wakes up.
 */
export function createFailureClock(graceMs: number, minFailures = 2): {
  /** A poll was answered. */
  ok(): void;
  /** A poll failed at `now`; true when the link is to be reported down. */
  fail(now: number, hidden: boolean, shownAt: number): boolean;
  /** Failed polls in a row. */
  readonly failures: number;
} {
  let failures = 0;
  let since = 0;
  return {
    ok() {
      failures = 0;
      since = 0;
    },
    fail(now, hidden, shownAt) {
      failures += 1;
      if (since === 0 || hidden) since = now;
      // Hidden and shown again since the failures began: the count of seconds starts at the return.
      if (shownAt > since) since = Math.min(now, shownAt);
      return linkIsDown(failures, now - since, hidden, graceMs, minFailures);
    },
    get failures() {
      return failures;
    },
  };
}

/** The longest a `Retry-After` is obeyed for; a server asking for more is asked again then. */
export const RETRY_AFTER_MAX_MS = 120_000;

/**
 * Wait before trying again after a refusal that named its own delay (a `503`
 * with `Retry-After`: too many event streams for this device). Never sooner
 * than the server asked, never sooner than the usual backoff.
 */
export function retryDelay(attempt: number, retryAfterSeconds: number, baseMs = 1000, maxMs = 15000): number {
  const asked = Number.isFinite(retryAfterSeconds) && retryAfterSeconds > 0 ? Math.min(RETRY_AFTER_MAX_MS, retryAfterSeconds * 1000) : 0;
  return Math.max(backoffDelay(attempt, baseMs, maxMs), asked);
}

/**
 * Whether a queue reported by the engine (stream, poll, first snapshot) may
 * replace the one in the store. `fresh` marks the first report after a
 * (re)connect: the engine may have restarted and count from zero again.
 */
export function acceptQueue(lastVersion: number | null, version: number, fresh: boolean): boolean {
  return fresh || lastVersion === null || version >= lastVersion;
}

/**
 * The same for the queue a command answered with. An answer can arrive after a
 * newer report: it is dropped when it is older, or when it has the same
 * version but the engine has reported since the command was sent (the cursor
 * moves without bumping `version`).
 */
export function acceptQueueAnswer(lastVersion: number | null, version: number, reportedSince: boolean): boolean {
  if (lastVersion === null) return true;
  return version > lastVersion || (version === lastVersion && !reportedSince);
}

/** True when a queue document differs from the last one applied. Cursor moves do not bump `version`. */
export function queueChanged(
  previous: { version: number; index: number } | null,
  next: { version: number; index: number },
): boolean {
  return previous === null || previous.version !== next.version || previous.index !== next.index;
}

/** The longest the queue view waits for the engine's own delay before it asks for more again. */
export const MORE_WAIT_MAX_MS = 5000;

/**
 * What to do with the answer of `POST /api/queue/more`. `grew`: tracks were
 * added. `retryMs`: ask once more after this long, because the engine only
 * said "too soon" (0: do not). Anything else that added nothing ends the
 * asking until the queue changes; so does a second "too soon" in a row, and a
 * wait longer than a listener would sit through (the engine backing off).
 */
export function afterMore(
  answer: { added: number; reason: string; retryAfterMs: number },
  retried: boolean,
): { grew: boolean; retryMs: number } {
  if (answer.added > 0) return { grew: true, retryMs: 0 };
  const wait = answer.retryAfterMs;
  if (answer.reason === 'wait' && !retried && wait > 0 && wait <= MORE_WAIT_MAX_MS) return { grew: false, retryMs: wait };
  return { grew: false, retryMs: 0 };
}
