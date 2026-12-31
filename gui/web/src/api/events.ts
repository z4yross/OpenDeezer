/**
 * Live engine state: `GET /api/events` with reconnect and backoff, falling
 * back to polling `GET /api/state` where a stream cannot be had.
 *
 * The stream is read with fetch, not EventSource: EventSource cannot send the
 * client header every call has to carry.
 */
import { ApiError, api, http, isAbort } from './client';
import { backoffDelay, createFailureClock, createSseParser, queueChanged, retryDelay } from './sse';
import type { SseEvent } from './sse';
import type { ConnectStatus } from './connect';
import type { ApiAmbient, ApiPlayerState, ApiQueue, ApiSnapshot, AuthStatus } from './types';

/** stream: events are arriving. polling: the fallback is working. down: neither answers. */
export type Link = 'stream' | 'polling' | 'down';

export interface EventHandlers {
  onAuth(auth: AuthStatus): void;
  /** `fresh`: the first queue after a (re)connect, to be taken whatever its version. */
  onQueue(queue: ApiQueue, fresh: boolean): void;
  onState(state: ApiPlayerState): void;
  onLink(link: Link): void;
  /** The owner's devices (Connect), pushed by an engine that has them, to the computer's own window only. */
  onConnect?(status: ConnectStatus): void;
  /** The ambient lights switch and inks, from an engine that has them. */
  onAmbient?(status: ApiAmbient): void;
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

const pageHidden = (): boolean => typeof document !== 'undefined' && document.visibilityState === 'hidden';

/** When the page last came back on screen; 0 while it never left. */
let pageShownAt = 0;
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => {
    if (!pageHidden()) pageShownAt = Date.now();
  });
}

/**
 * Wait `ms`. With `untilBack`, the wait also ends when the page comes back on screen or the browser reports the
 * network back: a retry is worth making at that moment, not when the timer says.
 */
const sleep = (ms: number, signal: AbortSignal, untilBack = false) =>
  new Promise<void>((resolve) => {
    if (signal.aborted) return resolve();
    const timer = setTimeout(done, ms);
    const shown = () => {
      if (!pageHidden()) done();
    };
    const listen = untilBack && typeof window !== 'undefined' && typeof document !== 'undefined';
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      if (listen) {
        document.removeEventListener('visibilitychange', shown);
        window.removeEventListener('online', done);
      }
      resolve();
    }
    signal.addEventListener('abort', done);
    if (listen) {
      document.addEventListener('visibilitychange', shown);
      window.addEventListener('online', done);
    }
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

/**
 * Start following the engine. Returns the function that stops it.
 *
 * @param downAfterMs how long nothing may answer, with the page on screen, before the link is reported down;
 *                    0 reports it after POLL_FAILURES failed polls (the computer's own window).
 */
export function followEngine(handlers: EventHandlers, downAfterMs = 0): () => void {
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
      else if (event === 'connect') handlers.onConnect?.(body as ConnectStatus);
      else if (event === 'ambient') handlers.onAmbient?.(body as ApiAmbient);
    });
  }

  /** Poll until `until` (a timestamp) passes; forever when it is Infinity. */
  async function poll(until: number): Promise<void> {
    let etag = '';
    const failing = createFailureClock(downAfterMs, POLL_FAILURES);
    // Past `until` only while nothing answers: the failures in a row are what decides the link is down, and
    // going back to the stream would start that count again.
    while (!stop.signal.aborted && (Date.now() < until || failing.failures > 0)) {
      try {
        const response = await http.send('/state', {
          signal: stop.signal,
          headers: etag ? { 'If-None-Match': etag } : undefined,
        });
        failing.ok();
        setLink('polling');
        if (response.status !== 304) {
          etag = response.headers.get('ETag') ?? '';
          const body = (await response.json()) as ApiSnapshot;
          handlers.onAuth(body.auth);
          queue(body.queue);
          handlers.onState(body.state);
          if (body.ambient) handlers.onAmbient?.(body.ambient);
        }
        await sleep(POLL_MS, stop.signal);
      } catch (error) {
        if (isAbort(error)) return;
        if (failing.fail(Date.now(), pageHidden(), pageShownAt)) setLink('down');
        await sleep(backoffDelay(failing.failures, POLL_MS, 5000), stop.signal, true);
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
        await sleep(backoffDelay(failures), stop.signal, true);
      }
    }
  }

  void run();
  return () => stop.abort();
}
