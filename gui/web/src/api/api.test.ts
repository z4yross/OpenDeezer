/**
 * Unit tests for the pure parts of the data layer. No test runner is
 * installed: these run on Node's own (`pnpm test`, Node 22.18 or newer, which
 * strips the types itself).
 */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ApiError, CLIENT_HEADER, SESSION_HEADER, createHttp, errorText } from './http.ts';
import { TOKEN_KEY, clearToken, getToken, loadToken, saveToken, useTokenStore } from './token.ts';
import type { TokenStore } from './token.ts';
import { DRIFT_TOLERANCE_MS, nextAnchor, positionAt, sleepLabel, viewOf } from './reduce.ts';
import {
  DEVICE_DOWN_AFTER_MS,
  MORE_WAIT_MAX_MS,
  acceptQueue,
  acceptQueueAnswer,
  afterMore,
  backoffDelay,
  createFailureClock,
  createSseParser,
  linkIsDown,
  queueChanged,
  retryDelay,
} from './sse.ts';
import type { SseEvent } from './sse.ts';
import type { ApiPlayerState } from './types.ts';

/* ---------- http ---------- */

const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });

test('every call carries the client header, also when a caller passes its own headers', async () => {
  const seen: RequestInit[] = [];
  const http = createHttp('http://127.0.0.1:7655', async (_url, init) => {
    seen.push(init);
    return json(200, { ok: true });
  });
  await http.request('/state');
  await http.request('/player/seek', { method: 'POST', body: { positionMs: 5 }, headers: { [CLIENT_HEADER]: '0', 'If-None-Match': 'x' } });
  for (const init of seen) assert.equal((init.headers as Record<string, string>)[CLIENT_HEADER], '1');
  assert.equal((seen[1].headers as Record<string, string>)['Content-Type'], 'application/json');
  assert.equal(seen[1].body, '{"positionMs":5}');
  assert.equal(seen[0].body, undefined);
});

test('urls are built from the base and the /api prefix', () => {
  assert.equal(createHttp('', fetch).url('/state'), '/api/state');
  assert.equal(createHttp('http://localhost:7655', fetch).url('/album/12'), 'http://localhost:7655/api/album/12');
});

test('an engine error becomes an ApiError with its status, message and login kind', async () => {
  const http = createHttp('', async () => json(401, { error: 'the ARL is invalid or expired', kind: 'expired' }));
  await assert.rejects(http.request('/auth/login', { method: 'POST', body: {} }), (error: unknown) => {
    assert.ok(error instanceof ApiError);
    assert.equal(error.status, 401);
    assert.equal(error.kind, 'expired');
    assert.equal(error.unauthorized, true);
    assert.equal(error.unreachable, false);
    assert.equal(error.message, 'the ARL is invalid or expired');
    return true;
  });
});

test('no answer, a proxy error page and a non-JSON 200 all count as unreachable', async () => {
  const cases: (() => Promise<Response>)[] = [
    async () => {
      throw new TypeError('fetch failed');
    },
    async () => new Response('proxy error', { status: 502 }),
    async () => new Response('<!doctype html>', { status: 200 }),
  ];
  for (const answer of cases) {
    const errors: ApiError[] = [];
    const http = createHttp('', answer, (error) => errors.push(error));
    await assert.rejects(http.request('/state'), (error: unknown) => error instanceof ApiError && error.unreachable);
    assert.equal(errors.length, 1);
  }
});

test('a 500 written by the engine is not mistaken for an unreachable engine', async () => {
  const http = createHttp('', async () => json(500, { error: 'internal error' }));
  await assert.rejects(http.request('/home'), (error: unknown) => error instanceof ApiError && error.status === 500 && !error.unreachable);
});

test('an aborted request rejects with the AbortError itself', async () => {
  const control = new AbortController();
  const http = createHttp('', (_url, init) => {
    return new Promise((_resolve, reject) => {
      init.signal?.addEventListener('abort', () => reject(init.signal?.reason));
    });
  });
  const pending = http.request('/search?q=a', { signal: control.signal });
  control.abort();
  await assert.rejects(pending, (error: unknown) => !(error instanceof ApiError) && (error as Error).name === 'AbortError');
});

test('304 is handed back as a response, not as an error', async () => {
  const http = createHttp('', async () => new Response(null, { status: 304 }));
  assert.equal((await http.send('/state', { headers: { 'If-None-Match': '"a"' } })).status, 304);
});

/* ---------- event stream ---------- */

function parse(chunks: string[]): SseEvent[] {
  const events: SseEvent[] = [];
  const parser = createSseParser((event) => events.push(event));
  chunks.forEach((chunk) => parser.feed(chunk));
  return events;
}

test('events are parsed whatever way the stream is cut into chunks', () => {
  const stream = 'event: auth\ndata: {"loggedIn":false}\n\n: keepalive\n\nevent: state\ndata: {"state":"stopped"}\n\n';
  const whole = parse([stream]);
  assert.deepEqual(whole, [
    { event: 'auth', data: '{"loggedIn":false}' },
    { event: 'state', data: '{"state":"stopped"}' },
  ]);
  for (let size = 1; size < 12; size++) {
    const chunks = stream.match(new RegExp(`[\\s\\S]{1,${size}}`, 'g')) ?? [];
    assert.deepEqual(parse(chunks), whole, `chunks of ${size}`);
  }
});

test('CRLF, multi-line data and unnamed events follow the event-stream rules', () => {
  assert.deepEqual(parse(['event: queue\r\ndata: a\r\ndata: b\r\n\r\ndata:c\n\n']), [
    { event: 'queue', data: 'a\nb' },
    { event: 'message', data: 'c' },
  ]);
  // An event is only delivered once its blank line has arrived.
  assert.deepEqual(parse(['event: state\ndata: {}\n']), []);
});

test('reconnect delays double and stop at the cap', () => {
  assert.deepEqual([1, 2, 3, 4, 5, 6, 40].map((n) => backoffDelay(n)), [1000, 2000, 4000, 8000, 15000, 15000, 15000]);
  assert.equal(backoffDelay(0), 1000);
  assert.equal(backoffDelay(3, 1000, 5000), 4000);
});

test('a refusal that names its own delay is obeyed, within bounds', () => {
  assert.equal(retryDelay(1, 0), 1000);
  assert.equal(retryDelay(1, 10), 10_000);
  assert.equal(retryDelay(5, 2), 15_000);
  assert.equal(retryDelay(1, 3600), 120_000);
  assert.equal(retryDelay(1, Number.NaN), 1000);
  assert.equal(retryDelay(1, 5, 30_000, 30_000), 30_000);
  assert.equal(retryDelay(1, 45, 30_000, 30_000), 45_000);
});

test('a failed call said in one sentence', () => {
  assert.equal(errorText(new ApiError(0, 'fetch failed')), 'The engine is not answering.');
  assert.equal(errorText(new ApiError(401, 'login required')), 'Sign in to see this.');
  assert.equal(errorText(new ApiError(502, 'bad gateway')), 'The engine could not load this.');
  assert.equal(errorText(new ApiError(400, 'mix name taken')), 'Mix name taken.');
  assert.equal(errorText(new ApiError(400, 'Already done!')), 'Already done!');
  assert.equal(errorText(new ApiError(400, '  ')), 'That did not work.');
  assert.equal(errorText(new Error('boom')), 'That did not work.');
});

test('a 503 with Retry-After from the event stream is an ApiError that carries the delay', async () => {
  const http = createHttp('', async () => json(503, { error: 'too many event streams' }, { 'Retry-After': '7' }));
  await assert.rejects(http.send('/events'), (error: unknown) => {
    assert.ok(error instanceof ApiError);
    assert.equal(error.status, 503);
    assert.equal(error.unreachable, false);
    assert.equal(error.retryAfter, 7);
    return true;
  });
});

test('asking an endless queue for more: go on when it grew, wait out one short delay, otherwise stop', () => {
  assert.deepEqual(afterMore({ added: 12, reason: '', retryAfterMs: 2000 }, false), { grew: true, retryMs: 0 });
  // "Too soon": once, and only for a delay worth sitting through.
  assert.deepEqual(afterMore({ added: 0, reason: 'wait', retryAfterMs: 1500 }, false), { grew: false, retryMs: 1500 });
  assert.deepEqual(afterMore({ added: 0, reason: 'wait', retryAfterMs: 1500 }, true), { grew: false, retryMs: 0 });
  assert.deepEqual(afterMore({ added: 0, reason: 'wait', retryAfterMs: MORE_WAIT_MAX_MS + 1 }, false), { grew: false, retryMs: 0 });
  assert.deepEqual(afterMore({ added: 0, reason: 'wait', retryAfterMs: 0 }, false), { grew: false, retryMs: 0 });
  // Nothing more to give: the delay the engine names is its own, not a reason to ask again.
  for (const reason of ['not_endless', 'unavailable', 'full', 'nothing_new', 'failed', 'changed']) {
    assert.deepEqual(afterMore({ added: 0, reason, retryAfterMs: 2000 }, false), { grew: false, retryMs: 0 }, reason);
  }
});

test('a queue document is applied when its version or cursor moved', () => {
  assert.equal(queueChanged(null, { version: 0, index: -1 }), true);
  assert.equal(queueChanged({ version: 3, index: 1 }, { version: 3, index: 1 }), false);
  assert.equal(queueChanged({ version: 3, index: 1 }, { version: 3, index: 2 }), true);
  assert.equal(queueChanged({ version: 3, index: 1 }, { version: 4, index: 1 }), true);
});

/* ---------- player state ---------- */

const engine = (patch: Partial<ApiPlayerState> = {}): ApiPlayerState => ({
  state: 'playing',
  positionMs: 0,
  durationMs: 200_000,
  volume: 0.5,
  format: 'FLAC',
  formatLabel: 'FLAC · lossless',
  isPreview: false,
  repeat: 'off',
  shuffle: false,
  track: { id: '1', name: 'One', durationMs: 200_000, artists: null, artistLine: 'A', albumName: 'B', artworkUrl: '', explicit: false },
  kind: 'track',
  queueIndex: 0,
  queueLength: 1,
  queueVersion: 1,
  sleep: { active: false, endOfTrack: false, remainingMs: 0 },
  error: '',
  ...patch,
});

test('the position runs on the local clock between two reports, and stops at the end', () => {
  const anchor = nextAnchor(null, engine({ positionMs: 10_000 }), 1000);
  assert.equal(positionAt(anchor, 1000), 10_000);
  assert.equal(positionAt(anchor, 1750), 10_750);
  assert.equal(positionAt(anchor, 1_000_000), 200_000);
  assert.equal(positionAt(null, 5), 0);
});

test('a paused or loading track does not advance', () => {
  for (const state of ['paused', 'loading', 'stopped'] as const) {
    const anchor = nextAnchor(null, engine({ state, positionMs: 3000 }), 0);
    assert.equal(positionAt(anchor, 9000), 3000, state);
  }
});

test('a report that agrees with the local clock leaves the anchor alone', () => {
  const first = nextAnchor(null, engine({ positionMs: 10_000 }), 0);
  // One second later the engine says 11.1 s: 100 ms of drift, inside the tolerance.
  const second = nextAnchor(first, engine({ positionMs: 11_100 }), 1000);
  assert.equal(second.at, first.at);
  assert.equal(positionAt(second, 1000), 11_000);
  assert.ok(100 < DRIFT_TOLERANCE_MS);
});

test('a seek, a pause or another track moves the anchor', () => {
  const first = nextAnchor(null, engine({ positionMs: 10_000 }), 0);
  assert.equal(positionAt(nextAnchor(first, engine({ positionMs: 90_000 }), 1000), 1000), 90_000);
  const paused = nextAnchor(first, engine({ state: 'paused', positionMs: 10_900 }), 1000);
  assert.equal(positionAt(paused, 5000), 10_900);
  const other = nextAnchor(first, engine({ positionMs: 0, track: { ...engine().track!, id: '2' } }), 1000);
  assert.deepEqual([other.trackId, positionAt(other, 1000)], ['2', 0]);
});

test('the store view of an engine state', () => {
  const view = viewOf(engine({ repeat: 'all', isPreview: true, sleep: { active: true, endOfTrack: false, remainingMs: 61_000 } }));
  assert.deepEqual(view, {
    status: 'playing',
    playing: true,
    currentId: '1',
    duration: 200,
    volume: 0.5,
    shuffle: false,
    repeatMode: 'all',
    repeat: true,
    format: 'FLAC · lossless · preview',
    sleep: '2 min',
    error: '',
  });
});

test('nothing loaded: no track, no format, the duration falls back to zero', () => {
  const view = viewOf(engine({ state: 'stopped', track: null, kind: '', durationMs: 0, format: '', formatLabel: '' }));
  assert.deepEqual([view.currentId, view.format, view.duration, view.playing], ['', '', 0, false]);
  assert.equal(viewOf(engine({ durationMs: 0 })).duration, 200, 'the track length stands in for an unknown decoder length');
  assert.equal(viewOf(engine({ state: 'error', error: '' })).error, 'Playback failed.');
});

test('sleep timer labels', () => {
  assert.equal(sleepLabel(undefined), 'Off');
  assert.equal(sleepLabel({ active: false, endOfTrack: false, remainingMs: 9 }), 'Off');
  assert.equal(sleepLabel({ active: true, endOfTrack: true, remainingMs: 0 }), 'end of track');
  assert.equal(sleepLabel({ active: true, endOfTrack: false, remainingMs: 30 * 60_000 }), '30 min');
  assert.equal(sleepLabel({ active: true, endOfTrack: false, remainingMs: 60 * 60_000 }), '1 h');
  assert.equal(sleepLabel({ active: true, endOfTrack: false, remainingMs: 1 }), '1 min');
});

/* ---------- web session ---------- */

test('the session token is sent when there is one, and only then', async () => {
  const seen: Record<string, string>[] = [];
  let token = '';
  const http = createHttp(
    '',
    async (_url, init) => {
      seen.push(init.headers as Record<string, string>);
      return json(200, {});
    },
    () => {},
    () => token,
  );
  await http.request('/state');
  token = 'abc';
  await http.request('/state');
  assert.equal(SESSION_HEADER in seen[0], false);
  assert.equal(seen[1][SESSION_HEADER], 'abc');
  assert.equal(seen[1][CLIENT_HEADER], '1');
});

test('a refusal carries its Retry-After; a lost web session is told from a missing Deezer session', async () => {
  const answers: Response[] = [
    json(429, { error: 'rate_limited' }, { 'Retry-After': '17' }),
    json(403, { error: 'forbidden_for_devices' }),
    json(401, { error: 'invalid_session' }),
    json(401, { error: 'not logged in' }),
    json(503, { error: 'search_unavailable' }),
  ];
  const http = createHttp('', async () => answers.shift() as Response);
  const fail = async () => {
    try {
      await http.request('/x');
    } catch (error) {
      return error as ApiError;
    }
    throw new Error('expected a failure');
  };
  const limited = await fail();
  assert.deepEqual([limited.status, limited.message, limited.retryAfter], [429, 'rate_limited', 17]);
  const denied = await fail();
  assert.deepEqual([denied.status, denied.message, denied.retryAfter, denied.sessionLost], [403, 'forbidden_for_devices', 0, false]);
  assert.equal((await fail()).sessionLost, true);
  const deezer = await fail();
  assert.deepEqual([deezer.unauthorized, deezer.sessionLost], [true, false]);
  const search = await fail();
  assert.deepEqual([search.status, search.unreachable, search.message], [503, false, 'search_unavailable']);
});

test('a joined device keeps its token in the store, and clearing removes it', () => {
  const data = new Map<string, string>();
  const local: TokenStore = { getItem: (k) => data.get(k) ?? null, setItem: (k, v) => void data.set(k, v), removeItem: (k) => void data.delete(k) };
  useTokenStore(local);

  assert.equal(loadToken(), '');
  saveToken('phone-token');
  assert.equal(data.get(TOKEN_KEY), 'phone-token');
  assert.equal(getToken(), 'phone-token');

  // A reload reads it back.
  useTokenStore(local);
  assert.equal(getToken(), '');
  assert.equal(loadToken(), 'phone-token');
  clearToken();
  assert.equal(getToken(), '');
  assert.equal(data.size, 0);

  // Storage that is blocked: the token still works for this page.
  useTokenStore(null);
  saveToken('memory-only');
  assert.equal(getToken(), 'memory-only');
});

test('a reported queue is taken unless it is older; the first after a reconnect always is', () => {
  assert.equal(acceptQueue(null, 3, false), true);
  assert.equal(acceptQueue(5, 5, false), true);
  assert.equal(acceptQueue(5, 6, false), true);
  assert.equal(acceptQueue(5, 4, false), false);
  // The engine restarted and counts from zero.
  assert.equal(acceptQueue(5, 0, true), true);
});

test('the queue a command answered with loses to a newer report', () => {
  assert.equal(acceptQueueAnswer(null, 1, false), true);
  assert.equal(acceptQueueAnswer(5, 6, true), true);
  assert.equal(acceptQueueAnswer(5, 4, false), false);
  // Same version: only the cursor can differ, and the report that came in meanwhile is the newer word.
  assert.equal(acceptQueueAnswer(5, 5, false), true);
  assert.equal(acceptQueueAnswer(5, 5, true), false);
});

test("the computer's own window reports a lost engine after two failed polls", () => {
  assert.equal(linkIsDown(1, 0, false, 0), false);
  assert.equal(linkIsDown(2, 0, false, 0), true);
  assert.equal(linkIsDown(2, 0, true, 0), true);
});

test('a joined device rides out a short outage and reports a long one', () => {
  const grace = DEVICE_DOWN_AFTER_MS;
  assert.equal(linkIsDown(2, 2000, false, grace), false);
  assert.equal(linkIsDown(5, grace - 1, false, grace), false);
  assert.equal(linkIsDown(5, grace, false, grace), true);
  assert.equal(linkIsDown(1, grace * 2, false, grace), false);
});

test('a hidden page never decides that the link is down', () => {
  assert.equal(linkIsDown(50, 10 * DEVICE_DOWN_AFTER_MS, true, DEVICE_DOWN_AFTER_MS), false);
});

test('the poll loop: a phone unlocked after a long lock gets the full grace again', () => {
  const grace = DEVICE_DOWN_AFTER_MS;
  const clock = createFailureClock(grace);
  // Two failures on screen, then the phone is locked for a minute; polls fail (or freeze) meanwhile.
  assert.equal(clock.fail(1000, false, 0), false);
  assert.equal(clock.fail(2000, false, 0), false);
  assert.equal(clock.fail(20_000, true, 0), false);
  // Unlocked at 62 s: the first failures after it do not report the link down...
  assert.equal(clock.fail(62_100, false, 62_000), false);
  assert.equal(clock.fail(64_000, false, 62_000), false);
  assert.equal(clock.fail(62_000 + grace - 1, false, 62_000), false);
  // ...only a full grace on screen without an answer does.
  assert.equal(clock.fail(62_000 + grace, false, 62_000), true);
});

test('the poll loop: a page frozen while hidden, with no failure in between, restarts the clock too', () => {
  const grace = DEVICE_DOWN_AFTER_MS;
  const clock = createFailureClock(grace);
  assert.equal(clock.fail(1000, false, 0), false);
  assert.equal(clock.fail(2000, false, 0), false);
  // Frozen from 3 s to 90 s: nothing ran. The next failure is the first one seen after the return.
  assert.equal(clock.fail(90_500, false, 90_000), false);
  assert.equal(clock.fail(90_000 + grace, false, 90_000), true);
});

test('the poll loop: an answer starts the count again, and the computer keeps two failures', () => {
  const device = createFailureClock(DEVICE_DOWN_AFTER_MS);
  device.fail(0, false, 0);
  device.fail(DEVICE_DOWN_AFTER_MS - 1, false, 0);
  device.ok();
  assert.equal(device.failures, 0);
  assert.equal(device.fail(DEVICE_DOWN_AFTER_MS + 5, false, 0), false);
  const host = createFailureClock(0);
  assert.equal(host.fail(0, false, 0), false);
  assert.equal(host.fail(1000, false, 0), true);
});
