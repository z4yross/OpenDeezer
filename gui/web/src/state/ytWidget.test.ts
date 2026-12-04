import assert from 'node:assert/strict';
import { test } from 'node:test';
import { YT_ORIGIN, createWidget } from './ytWidget.ts';

function setup() {
  const sent: Record<string, unknown>[] = [];
  const frame = {};
  const log: string[] = [];
  let clock = 1000;
  const w = createWidget(
    (text) => sent.push(JSON.parse(text)),
    () => frame,
    {
      onReady: () => log.push('ready'),
      onState: (s, t, d) => log.push(`${s} ${t} ${d}`),
      onError: (c) => log.push(`error ${c}`),
    },
    () => clock,
  );
  return { w, sent, frame, log, tick: (ms: number) => (clock += ms) };
}

const msg = (o: unknown) => JSON.stringify(o);

test('the handshake says listening until the player answers, then registers for its events', () => {
  const { w, sent, frame, log } = setup();
  w.handshake();
  w.handshake();
  assert.deepEqual(
    sent.map((m) => m.event),
    ['listening', 'listening'],
  );
  assert.equal(w.accept(YT_ORIGIN, frame, msg({ event: 'initialDelivery', info: { duration: 600, currentTime: 0 } })), true);
  w.handshake();
  assert.equal(sent.length, 2, 'no more listening once it answered');
  w.accept(YT_ORIGIN, frame, msg({ event: 'onReady', info: null }));
  w.accept(YT_ORIGIN, frame, msg({ event: 'onReady', info: null }));
  assert.deepEqual(log, ['ready']);
  assert.deepEqual(
    sent.slice(2).map((m) => [m.func, m.args]),
    [
      ['addEventListener', ['onStateChange']],
      ['addEventListener', ['onError']],
    ],
  );
  assert.equal(w.ready(), true);
});

test('messages from another origin, another frame or of another shape are ignored', () => {
  const { w, frame, log } = setup();
  const ready = msg({ event: 'onReady' });
  assert.equal(w.accept('https://evil.example', frame, ready), false);
  assert.equal(w.accept('https://www.youtube-nocookie.com', frame, ready), false);
  assert.equal(w.accept(YT_ORIGIN, {}, ready), false);
  assert.equal(w.accept(YT_ORIGIN, null, ready), false);
  assert.equal(w.accept(YT_ORIGIN, frame, '{not json'), false);
  assert.equal(w.accept(YT_ORIGIN, frame, msg(42)), false);
  assert.equal(w.accept(YT_ORIGIN, frame, msg({ info: 1 })), false);
  assert.deepEqual(log, []);
  assert.equal(w.ready(), false);
});

test('commands go out in the widget format', () => {
  const { w, sent } = setup();
  w.play();
  w.pause();
  w.seek(42.5);
  w.setVolume(0.37);
  assert.deepEqual(
    sent.map((m) => [m.event, m.func, m.args, m.channel]),
    [
      ['command', 'playVideo', [], 'widget'],
      ['command', 'pauseVideo', [], 'widget'],
      ['command', 'seekTo', [42.5, true], 'widget'],
      ['command', 'setVolume', [37], 'widget'],
    ],
  );
  assert.equal(w.time(), 42.5);
});

test('state changes, time and length follow the player; the clock runs between reports while it plays', () => {
  const { w, frame, log, tick } = setup();
  w.accept(YT_ORIGIN, frame, msg({ event: 'infoDelivery', info: { currentTime: 10, duration: 600, playerState: 1 } }));
  assert.deepEqual(log, ['playing 10 600']);
  tick(2000);
  assert.equal(w.time(), 12);
  w.accept(YT_ORIGIN, frame, msg({ event: 'onStateChange', info: 2 }));
  assert.deepEqual(log.at(-1), 'paused 12 600');
  tick(5000);
  assert.equal(w.time(), 12, 'paused: the clock stops');
  // A report of the same state says nothing new.
  w.accept(YT_ORIGIN, frame, msg({ event: 'infoDelivery', info: { currentTime: 12, playerState: 2 } }));
  assert.equal(log.length, 2);
  w.accept(YT_ORIGIN, frame, msg({ event: 'onStateChange', info: 0 }));
  assert.equal(log.at(-1), 'ended 12 600');
  w.accept(YT_ORIGIN, frame, msg({ event: 'onError', info: 150 }));
  assert.equal(log.at(-1), 'error 150');
  assert.equal(w.duration(), 600);
});
