/**
 * Live engine state: `GET /api/events` with reconnect and backoff, falling
 * back to polling `GET /api/state` where a stream cannot be had.
 *
 * The stream is read with fetch, not EventSource: EventSource cannot send the
 * client header every call has to carry.
 */
import { ApiError, api, http, isAbort } from './client';
import { backoffDelay, createSseParser, queueChanged, retryDelay } from './sse';
import type { SseEvent } from './sse';
import { endReasonOf, isFinalStatus } from '../party/merge';
import type { ApiPlayerState, ApiQueue, ApiSnapshot, AuthStatus, PartyEndReason, PartySnapshot } from './types';

/** stream: events are arriving. polling: the fallback is working. down: neither answers. */
export type Link = 'stream' | 'polling' | 'down';

export interface EventHandlers {
  onAuth(auth: AuthStatus): void;
  /** `fresh`: the first queue after a (re)connect, to be taken whatever its version. */
  onQueue(queue: ApiQueue, fresh: boolean): void;
  onState(state: ApiPlayerState): void;
  onLink(link: Link): void;
}

/** Stream attempts that may fail in a row before polling takes over. */
const STREAM_ATTEMPTS = 3;
/** The engine sends a keepalive every 20 s; a stream silent for longer than this is dead. */
const STREAM_SILENCE_MS = 45_000;
/**
 * A stream that has been silent for longer than the engine's keepalive (20 s) gets a cheap
 * request sent beside it, then one every STREAM_PROBE_MS until bytes arrive again. A proxy in
 * between (the Vite dev server) can keep a stream open after the engine behind it is gone.
 * A healthy stream is never probed.
 */
const STREAM_PROBE_AFTER_MS = 25_000;
const STREAM_PROBE_MS = 6000;
const POLL_MS = 1000;
/** Failed polls in a row before the link counts as down. */
const POLL_FAILURES = 2;
/** While polling, how often to try the stream again. */
const STREAM_RETRY_MS = 30_000;

const sleep = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    if (signal.aborted) return resolve();
    const timer = setTimeout(done, ms);
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      resolve();
    }
    signal.addEventListener('abort', done);
  });

/**
 * A single-use ticket for one stream connection, asked for before every
 * connect and reconnect. "" only when the engine does not know tickets (an
 * older build).
 */
async function streamTicket(signal: AbortSignal): Promise<string> {
  try {
    const answer = await api.sseTicket(signal);
    return answer.ticket ?? '';
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return '';
    throw error;
  }
}

/**
 * Open one event stream and feed its events to `onEvent` until it ends.
 * Resolves "unsupported" when the host cannot stream (501); rejects when the
 * connection fails or `signal` aborts it.
 *
 * @param probePath a cheap GET this caller is allowed to make, used to tell a
 *                  quiet stream from a dead one.
 */
async function readStream(
  path: string,
  probePath: string,
  signal: AbortSignal,
  onEvent: (event: SseEvent) => void,
): Promise<'ended' | 'unsupported'> {
  const attempt = new AbortController();
  const abort = () => attempt.abort();
  signal.addEventListener('abort', abort);
  let watchdog = setTimeout(abort, STREAM_SILENCE_MS);
  let lastByteAt = Date.now();
  const probe = setInterval(() => {
    if (Date.now() - lastByteAt < STREAM_PROBE_AFTER_MS) return;
    http.send(probePath, { signal: attempt.signal }).catch((error: unknown) => {
      if (error instanceof ApiError && error.unreachable) abort();
    });
  }, STREAM_PROBE_MS);
  try {
    let response: Response;
    try {
      const ticket = await streamTicket(attempt.signal);
      const url = ticket ? `${path}?ticket=${encodeURIComponent(ticket)}` : path;
      response = await http.send(url, { signal: attempt.signal, headers: { Accept: 'text/event-stream' } });
    } catch (error) {
      if (error instanceof ApiError && error.status === 501) return 'unsupported';
      throw error;
    }
    if (!response.body) return 'unsupported';
    const parser = createSseParser(onEvent);
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return 'ended';
      clearTimeout(watchdog);
      watchdog = setTimeout(abort, STREAM_SILENCE_MS);
      lastByteAt = Date.now();
      parser.feed(decoder.decode(value, { stream: true }));
    }
  } finally {
    clearInterval(probe);
    clearTimeout(watchdog);
    signal.removeEventListener('abort', abort);
    attempt.abort();
  }
}

function parseJson(data: string): unknown {
  try {
    return JSON.parse(data);
  } catch {
    return undefined;
  }
}

export interface PartyHandlers {
  onParty(snapshot: PartySnapshot): void;
  /**
   * It is over for this caller; the stream is not reopened. `reason` is what
   * the host said, "" when it gave none (an older engine, or a refusal).
   */
  onEnd(reason: PartyEndReason | ''): void;
}

/**
 * Follow a party: `event: party` carries a snapshot, `event: end` is final.
 * A refusal that cannot change by trying again (401, 403, 404, 410) is final
 * too. Any other close reconnects with backoff (and a fresh ticket). Where the
 * host cannot stream, the snapshot is polled instead. Returns the stop function.
 */
export function followParty(handlers: PartyHandlers): () => void {
  const stop = new AbortController();
  void (async () => {
    let failures = 0;
    let ended = false;
    let reason: PartyEndReason | '' = '';
    const final = (error: unknown): boolean => {
      if (!(error instanceof ApiError) || !isFinalStatus(error.status)) return false;
      ended = true;
      if (error.status === 410) reason = 'ended';
      return true;
    };
    while (!stop.signal.aborted && !ended) {
      let delivered = false;
      let retryAfter = 0;
      let result: 'ended' | 'unsupported' | 'failed' = 'failed';
      try {
        result = await readStream('/party/events', '/party/snapshot', stop.signal, ({ event, data }) => {
          if (event === 'end') {
            ended = true;
            reason = endReasonOf(data);
            return;
          }
          const body = event === 'party' ? parseJson(data) : undefined;
          if (body === undefined) return;
          delivered = true;
          handlers.onParty(body as PartySnapshot);
        });
      } catch (error) {
        // The ticket or the stream was refused for good; anything else is counted below.
        final(error);
        // Too many streams for this device (503): wait at least as long as the host asks.
        if (error instanceof ApiError) retryAfter = error.retryAfter;
      }
      if (stop.signal.aborted) return;
      if (ended) break;
      if (result === 'unsupported') {
        try {
          const snapshot = await api.partySnapshot(stop.signal);
          handlers.onParty(snapshot);
          if (snapshot.ended) {
            reason = 'ended';
            break;
          }
          failures = 0;
        } catch (error) {
          if (final(error)) break;
          failures += 1;
        }
        await sleep(failures ? backoffDelay(failures) : POLL_MS * 2, stop.signal);
        continue;
      }
      failures = delivered ? 1 : failures + 1;
      await sleep(retryDelay(failures, retryAfter), stop.signal);
    }
    if (!stop.signal.aborted) handlers.onEnd(reason);
  })();
  return () => stop.abort();
}

/** Start following the engine. Returns the function that stops it. */
export function followEngine(handlers: EventHandlers): () => void {
  const stop = new AbortController();
  let link: Link | null = null;
  let lastQueue: { version: number; index: number } | null = null;

  const setLink = (next: Link) => {
    if (link === next || stop.signal.aborted) return;
    link = next;
    handlers.onLink(next);
  };
  const queue = (q: ApiQueue) => {
    if (!queueChanged(lastQueue, q)) return;
    const fresh = lastQueue === null;
    lastQueue = { version: q.version, index: q.index };
    handlers.onQueue(q, fresh);
  };

  /** Read the stream until it ends or fails. Resolves "unsupported" on 501. */
  function stream(): Promise<'ended' | 'unsupported'> {
    let first = true;
    return readStream('/events', '/version', stop.signal, ({ event, data }) => {
      const body = parseJson(data);
      if (body === undefined) return;
      // The first events are a full snapshot, so every reconnect starts from the truth.
      if (first) lastQueue = null;
      first = false;
      setLink('stream');
      if (event === 'auth') handlers.onAuth(body as AuthStatus);
      else if (event === 'queue') queue(body as ApiQueue);
      else if (event === 'state') handlers.onState(body as ApiPlayerState);
    });
  }

  /** Poll until `until` (a timestamp) passes; forever when it is Infinity. */
  async function poll(until: number): Promise<void> {
    let etag = '';
    let failures = 0;
    while (!stop.signal.aborted && Date.now() < until) {
      try {
        const response = await http.send('/state', {
          signal: stop.signal,
          headers: etag ? { 'If-None-Match': etag } : undefined,
        });
        failures = 0;
        setLink('polling');
        if (response.status !== 304) {
          etag = response.headers.get('ETag') ?? '';
          const body = (await response.json()) as ApiSnapshot;
          handlers.onAuth(body.auth);
          queue(body.queue);
          handlers.onState(body.state);
        }
        await sleep(POLL_MS, stop.signal);
      } catch (error) {
        if (isAbort(error)) return;
        failures += 1;
        if (failures >= POLL_FAILURES) setLink('down');
        await sleep(backoffDelay(failures, POLL_MS, 5000), stop.signal);
      }
    }
  }

  async function run(): Promise<void> {
    let failures = 0;
    while (!stop.signal.aborted) {
      const startedAt = Date.now();
      let unreachable = false;
      let busy = false;
      let retryAfter = 0;
      try {
        if ((await stream()) === 'unsupported') return poll(Infinity);
      } catch (error) {
        unreachable = error instanceof ApiError && error.unreachable;
        // 503: this device already holds as many streams as it may (other tabs), or the host is full.
        busy = error instanceof ApiError && error.status === 503;
        if (error instanceof ApiError) retryAfter = error.retryAfter;
      }
      if (stop.signal.aborted) return;
      // Nothing answered: go straight to polling, which is what decides the link is down.
      // No stream to be had right now: poll as well, and do not ask for one again before the host said.
      // A stream that delivered events for a while and then dropped starts the count again.
      if (unreachable || busy) failures = STREAM_ATTEMPTS;
      else failures = link === 'stream' && Date.now() - startedAt > 5000 ? 1 : failures + 1;
      if (failures >= STREAM_ATTEMPTS) {
        await poll(Date.now() + retryDelay(1, retryAfter, STREAM_RETRY_MS, STREAM_RETRY_MS));
        failures = STREAM_ATTEMPTS - 1;
      } else {
        await sleep(backoffDelay(failures), stop.signal);
      }
    }
  }

  void run();
  return () => stop.abort();
}
