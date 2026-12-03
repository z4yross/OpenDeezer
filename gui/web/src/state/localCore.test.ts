/**
 * The browser player's state machine, with a fake audio element and a fake
 * API. Runs on Node's own test runner (`pnpm test`).
 */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  MAX_RECOVERIES,
  MAX_SKIPS,
  MAX_WAITS,
  URL_MARGIN_MS,
  createLocalPlayer,
  localMessage,
  streamFormatLabel,
} from './localCore.ts';
import type { AudioLike, LocalDeps, LocalState, Probe } from './localCore.ts';
import { OUTPUT_KEY, getOutputMode, rememberedOutput, setOutputMode, useOutputStore } from './output.ts';

class FakeAudio implements AudioLike {
  src = '';
  currentTime = 0;
  volume = 1;
  preload = '';
  duration = NaN;
  ended = false;
  paused = true;
  plays = 0;
  loads = 0;
  /** Set to make `play()` reject, as a browser does without a user gesture. */
  refuse: { name: string } | null = null;
  private listeners = new Map<string, (() => void)[]>();

  play(): Promise<void> {
    this.plays += 1;
    if (this.refuse) return Promise.reject(this.refuse);
    this.paused = false;
    this.ended = false;
    return Promise.resolve();
  }
  pause(): void {
    this.paused = true;
  }
  load(): void {
    this.loads += 1;
  }
  removeAttribute(name: string): void {
    if (name !== 'src') return;
    this.src = '';
    this.duration = NaN;
    this.currentTime = 0;
    this.ended = false;
  }
  addEventListener(type: string, listener: () => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }
  emit(type: string): void {
    (this.listeners.get(type) ?? []).forEach((listener) => listener());
  }

  /** The browser has the metadata and sound is coming out. */
  start(duration = 200): void {
    this.duration = duration;
    this.emit('loadedmetadata');
    this.emit('playing');
  }
  at(seconds: number): void {
    this.currentTime = seconds;
    this.emit('timeupdate');
  }
  finish(): void {
    this.currentTime = this.duration;
    this.ended = true;
    this.paused = true;
    this.emit('pause');
    this.emit('ended');
  }
}

const HOUR = 3_600_000;
const good: Probe = { status: 200, retryAfter: 0, format: 'MP3_320', preview: false };
const answer = (status: number, retryAfter = 0): Probe => ({ status, retryAfter, format: '', preview: false });

function harness(options: { probe?: (id: string, n: number) => Probe; mint?: (id: string) => void; refill?: () => Promise<string[]>; random?: () => number } = {}) {
  const audios: FakeAudio[] = [];
  const minted: string[] = [];
  const probed: string[] = [];
  const skipped: string[] = [];
  const timers: { run: () => void; ms: number }[] = [];
  const states: LocalState[] = [];
  let clock = 1_000_000;
  const deps: LocalDeps = {
    createAudio: () => {
      const audio = new FakeAudio();
      audios.push(audio);
      return audio;
    },
    mint: async (id) => {
      options.mint?.(id);
      minted.push(id);
      return { url: `signed:${id}:${minted.length}`, expiresAt: clock + 6 * HOUR };
    },
    probe: async (url) => {
      const id = url.split(':')[1];
      probed.push(id);
      return options.probe?.(id, probed.filter((p) => p === id).length) ?? good;
    },
    now: () => clock,
    setTimer: (run, ms) => {
      const timer = { run, ms };
      timers.push(timer);
      return timer;
    },
    clearTimer: (handle) => {
      const at = timers.indexOf(handle as { run: () => void; ms: number });
      if (at >= 0) timers.splice(at, 1);
    },
    random: options.random ?? (() => 0),
    onChange: (state) => states.push(state),
    onSkip: (id) => skipped.push(id),
    refill: options.refill,
  };
  const player = createLocalPlayer(deps);
  return {
    player,
    audios,
    minted,
    probed,
    skipped,
    timers,
    states,
    advance: (ms: number) => (clock += ms),
    /** The element that holds a track's signed URL. */
    holding: (id: string) => audios.find((a) => a.src.startsWith(`signed:${id}:`)),
    state: () => player.getState(),
  };
}

/** Let the promises of a sign + probe run. */
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));

test('a queue starts on its first track: one signed URL, one probe, then the element plays', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b', 'c'], 0, { play: true });
  assert.equal(h.state().status, 'loading');
  await settle();
  const audio = h.holding('a');
  assert.ok(audio, 'the playing element has the signed URL');
  assert.equal(audio.plays, 1);
  assert.deepEqual(h.minted, ['a']);
  assert.deepEqual(h.probed, ['a']);
  audio.start(180);
  assert.equal(h.state().status, 'playing');
  assert.equal(h.state().duration, 180);
  assert.equal(h.state().format, 'MP3_320');
});

test('nothing is signed or fetched for a queue that is put in place paused', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 1, { play: false, position: 42 });
  await settle();
  assert.deepEqual(h.minted, []);
  assert.equal(h.state().status, 'paused');
  assert.equal(h.state().index, 1);
  assert.equal(h.state().position, 42);

  // "Play" loads it and resumes where it was.
  h.player.toggle();
  await settle();
  const audio = h.holding('b')!;
  audio.start(200);
  assert.equal(audio.currentTime, 42);
  assert.equal(h.state().status, 'playing');
});

test('the end of a track starts the next one, and the end of the queue stops', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  h.holding('a')!.start(4);
  h.holding('a')!.finish();
  assert.equal(h.state().index, 1);
  await settle();
  const second = h.holding('b')!;
  second.start(4);
  assert.equal(h.state().status, 'playing');
  second.finish();
  assert.equal(h.state().status, 'stopped');
  assert.equal(h.state().index, 1);
  assert.equal(h.holding('b'), undefined, 'the element was let go');
});

test('near the end the next track is loaded into the second element and the change needs no request', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b', 'c'], 0, { play: true });
  await settle();
  const first = h.holding('a')!;
  first.start(200);
  first.at(100);
  await settle();
  assert.equal(h.holding('b'), undefined, 'too early to preload');
  first.at(185);
  first.at(186);
  await settle();
  const second = h.holding('b')!;
  assert.notEqual(second, first);
  assert.equal(second.plays, 0);
  assert.deepEqual(h.minted, ['a', 'b']);

  first.finish();
  // Synchronous: this is what lets it happen with the screen off.
  assert.equal(second.plays, 1);
  assert.equal(h.state().index, 1);
  assert.equal(first.src, '', 'the finished element let go of its stream');
  await settle();
  assert.deepEqual(h.minted, ['a', 'b']);
  assert.deepEqual(h.probed, ['a', 'b']);
});

test('repeat one restarts the same element; repeat all wraps; no track is preloaded under repeat one', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 1, { play: true, repeatMode: 'one' });
  await settle();
  const audio = h.holding('b')!;
  audio.start(10);
  audio.at(9);
  await settle();
  audio.finish();
  assert.equal(audio.plays, 2);
  assert.equal(audio.currentTime, 0);
  assert.equal(h.state().index, 1);
  assert.deepEqual(h.minted, ['b']);

  h.player.setRepeat('all');
  audio.start(10);
  audio.finish();
  assert.equal(h.state().index, 0);
});

test('shuffle plays every track once, then stops; previous walks back the way it came', async () => {
  const h = harness({ random: () => 0.99 });
  h.player.setQueue(['a', 'b', 'c', 'd'], 0, { play: true, shuffle: true });
  const seen = ['a'];
  for (let i = 0; i < 3; i++) {
    await settle();
    const audio = h.holding(h.state().queue[h.state().index])!;
    audio.start(5);
    audio.finish();
    seen.push(h.state().queue[h.state().index]);
  }
  assert.deepEqual([...seen].sort(), ['a', 'b', 'c', 'd']);
  await settle();
  const last = h.holding(seen[3])!;
  last.start(5);
  h.player.prev();
  assert.equal(h.state().queue[h.state().index], seen[2]);
  await settle();
  h.player.prev();
  assert.equal(h.state().queue[h.state().index], seen[1]);
});

test('with shuffle on, the track that was preloaded is the one that plays next', async () => {
  let roll = 0.9;
  const h = harness({ random: () => roll });
  h.player.setQueue(['a', 'b', 'c', 'd'], 0, { play: true, shuffle: true });
  await settle();
  const first = h.holding('a')!;
  first.start(30);
  first.at(15);
  await settle();
  const preloaded = h.minted[1];
  roll = 0;
  first.finish();
  assert.equal(h.state().queue[h.state().index], preloaded);
});

test('a URL close to its expiry is signed again before it is used', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  h.player.next();
  await settle();
  h.player.prev();
  await settle();
  assert.deepEqual(h.minted, ['a', 'b'], 'a fresh URL is reused');

  h.advance(6 * HOUR - URL_MARGIN_MS + 1);
  h.player.next();
  await settle();
  assert.deepEqual(h.minted, ['a', 'b', 'b']);
});

test('a URL the engine refuses (expired, or the engine restarted) is signed again once', async () => {
  const h = harness({ probe: (_id, n) => (n === 1 ? answer(401) : good) });
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  assert.deepEqual(h.minted, ['a', 'a']);
  assert.ok(h.holding('a'));
  assert.equal(h.state().error, '');
});

test('a URL refused twice stops playback instead of signing in a loop', async () => {
  const h = harness({ probe: () => answer(401) });
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  assert.deepEqual(h.minted, ['a', 'a']);
  assert.equal(h.state().status, 'error');
  assert.equal(h.state().error, 'unavailable');
});

test('a stream that breaks mid-track is signed again and resumed at the same position', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  const audio = h.holding('a')!;
  audio.start(200);
  audio.at(73);
  audio.emit('error');
  assert.equal(h.state().status, 'loading');
  await settle();
  assert.deepEqual(h.minted, ['a', 'a']);
  const again = h.holding('a')!;
  assert.equal(again.src, 'signed:a:2');
  again.start(200);
  assert.equal(again.currentTime, 73);
  assert.equal(h.state().index, 0);
  assert.equal(h.state().status, 'playing');
});

test('a stream that keeps breaking without playing on stops after a few attempts', async () => {
  const h = harness();
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  h.holding('a')!.start(200);
  h.holding('a')!.at(50);
  for (let i = 0; i < MAX_RECOVERIES; i++) {
    h.holding('a')!.emit('error');
    await settle();
    assert.equal(h.state().status, 'loading');
  }
  h.holding('a')!.emit('error');
  assert.equal(h.state().status, 'error');
  assert.equal(h.state().error, 'unreachable');
  assert.equal(h.state().position, 50, 'the position is kept for a later retry');
  assert.equal(h.minted.length, 1 + MAX_RECOVERIES);
});

test('a stream that breaks while paused is not set up again until the listener presses play', async () => {
  const h = harness();
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  const audio = h.holding('a')!;
  audio.start(200);
  audio.at(30);
  h.player.pause();
  audio.emit('error');
  await settle();
  assert.deepEqual(h.minted, ['a']);
  assert.equal(h.state().status, 'paused');

  h.player.play();
  await settle();
  assert.deepEqual(h.minted, ['a', 'a']);
  h.holding('a')!.start(200);
  assert.equal(h.holding('a')!.currentTime, 30);
});

test('a track that cannot be streamed is skipped, and the count starts over once one plays', async () => {
  const h = harness({ probe: (id) => (id === 'bad1' || id === 'bad2' ? answer(502) : good) });
  h.player.setQueue(['bad1', 'bad2', 'ok', 'bad1'], 0, { play: true });
  await settle();
  await settle();
  await settle();
  assert.deepEqual(h.skipped, ['bad1', 'bad2']);
  assert.equal(h.state().index, 2);
  h.holding('ok')!.start(5);
  assert.equal(h.state().status, 'playing');
  assert.equal(h.state().error, '');
});

test('a track the preload found unavailable is skipped at the change of track without a second probe', async () => {
  const h = harness({ probe: (id) => (id === 'bad' ? answer(502) : good) });
  h.player.setQueue(['a', 'bad', 'c'], 0, { play: true });
  await settle();
  const first = h.holding('a')!;
  first.start(30);
  first.at(15);
  await settle();
  assert.deepEqual(h.probed, ['a', 'bad']);
  first.finish();
  await settle();
  await settle();
  assert.deepEqual(h.probed, ['a', 'bad', 'c']);
  assert.deepEqual(h.skipped, ['bad']);
  assert.equal(h.state().index, 2);
  assert.ok(h.holding('c'));
});

test('after a few failures in a row playback stops: the lookup budget is not spent on a dead queue', async () => {
  const h = harness({ probe: () => answer(502) });
  h.player.setQueue(['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h'], 0, { play: true, repeatMode: 'all' });
  for (let i = 0; i < 12; i++) await settle();
  assert.equal(h.probed.length, MAX_SKIPS);
  assert.equal(h.state().status, 'error');
  assert.equal(h.state().error, 'unavailable');
  assert.equal(h.timers.length, 0);
});

test('a spent lookup budget (429) waits for Retry-After and tries the same track again', async () => {
  const h = harness({ probe: (_id, n) => (n === 1 ? answer(429, 4) : good) });
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  assert.equal(h.state().status, 'loading');
  assert.equal(h.state().error, 'budget');
  assert.equal(h.timers.length, 1);
  assert.equal(h.timers[0].ms, 4000);
  assert.deepEqual(h.skipped, [], 'a wait is not a skip');

  h.timers.shift()!.run();
  await settle();
  assert.ok(h.holding('a'));
  assert.equal(h.state().error, '');
  assert.deepEqual(h.minted, ['a'], 'the URL is still good: nothing is signed again');
});

test('a budget that stays spent stops playback after a few waits; pausing cancels a wait', async () => {
  const h = harness({ probe: () => answer(429, 2) });
  h.player.setQueue(['a'], 0, { play: true });
  for (let i = 0; i < MAX_WAITS; i++) {
    await settle();
    assert.equal(h.timers.length, 1);
    h.timers.shift()!.run();
  }
  await settle();
  assert.equal(h.state().status, 'error');
  assert.equal(h.state().error, 'budget');
  assert.equal(h.probed.length, MAX_WAITS + 1);

  h.player.play();
  await settle();
  assert.equal(h.timers.length, 1);
  h.player.pause();
  assert.equal(h.timers.length, 0);
  assert.equal(h.state().status, 'paused');
});

test('too many streams (503) waits too', async () => {
  const h = harness({ probe: (_id, n) => (n === 1 ? answer(503, 2) : good) });
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  assert.equal(h.state().error, 'busy');
  h.timers.shift()!.run();
  await settle();
  assert.ok(h.holding('a'));
});

test('signed out of Deezer: playback stops with that reason and nothing is probed or skipped', async () => {
  const h = harness({
    mint: () => {
      throw Object.assign(new Error('not logged in'), { status: 401 });
    },
  });
  h.player.setQueue(['a', 'b', 'c'], 0, { play: true });
  await settle();
  assert.equal(h.state().status, 'error');
  assert.equal(h.state().error, 'signed_out');
  assert.deepEqual(h.probed, []);
  assert.deepEqual(h.skipped, []);
  assert.equal(h.state().index, 0);
});

test('an engine that does not answer stops playback as unreachable', async () => {
  const h = harness({ probe: () => answer(0) });
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  assert.equal(h.state().error, 'unreachable');
  assert.equal(h.probed.length, 1);
});

test('a browser that refuses to start sound leaves the track paused and says so', async () => {
  const h = harness();
  h.audios.forEach((audio) => (audio.refuse = { name: 'NotAllowedError' }));
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  await settle();
  assert.equal(h.state().status, 'paused');
  assert.equal(h.state().error, 'blocked');

  // A tap later it works, without another request.
  h.audios.forEach((audio) => (audio.refuse = null));
  h.player.toggle();
  h.holding('a')!.start();
  assert.equal(h.state().status, 'playing');
  assert.deepEqual(h.minted, ['a']);
});

test('a pause that comes from outside the page (lock screen, a call) shows as paused', async () => {
  const h = harness();
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  const audio = h.holding('a')!;
  audio.start();
  audio.pause();
  audio.emit('pause');
  assert.equal(h.state().status, 'paused');
  h.player.toggle();
  assert.equal(audio.plays, 2);
});

test('pausing while a track is still being signed does not start it afterwards', async () => {
  const h = harness();
  h.player.setQueue(['a'], 0, { play: true });
  h.player.pause();
  await settle();
  assert.equal(h.holding('a'), undefined);
  assert.equal(h.state().status, 'paused');
});

test('seek, volume, and previous restarting a track that is under way', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 1, { play: true });
  await settle();
  const audio = h.holding('b')!;
  audio.start(100);
  h.player.seek(60);
  assert.equal(audio.currentTime, 60);
  assert.equal(h.state().position, 60);
  h.player.seek(500);
  assert.equal(audio.currentTime, 100);
  h.player.setVolume(0.3);
  assert.equal(audio.volume, 0.3);
  h.audios.forEach((a) => assert.equal(a.volume, 0.3));

  audio.currentTime = 60;
  h.player.prev();
  assert.equal(h.state().index, 1);
  assert.equal(audio.currentTime, 0);
  h.player.prev();
  assert.equal(h.state().index, 0);
});

test('play one track: jump to it when queued, otherwise slot it in after the playing one; clear what is up next', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b', 'c'], 0, { play: true });
  await settle();
  h.player.playTrack('c');
  assert.equal(h.state().index, 2);
  h.player.playTrack('x');
  assert.deepEqual(h.state().queue, ['a', 'b', 'c', 'x']);
  assert.equal(h.state().index, 3);
  h.player.playTrack('a');
  h.player.playTrack('y');
  assert.deepEqual(h.state().queue, ['a', 'y', 'b', 'c', 'x']);
  assert.equal(h.state().index, 1);
  h.player.clearUpNext();
  assert.deepEqual(h.state().queue, ['a', 'y']);
  await settle();
  h.holding('y')!.start(5);
  h.holding('y')!.finish();
  assert.equal(h.state().status, 'stopped');
});

test('another recording takes the playing row: the rest of the queue stays, playing or paused as before', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b', 'c'], 1, { play: true });
  await settle();
  h.holding('b')!.start(200);
  h.player.seek(60);
  assert.equal(h.player.replaceCurrent('a', 'z'), false, 'only the playing track is replaced');
  assert.equal(h.player.replaceCurrent('b', 'z'), true);
  assert.deepEqual(h.state().queue, ['a', 'z', 'c']);
  assert.equal(h.state().index, 1);
  assert.equal(h.state().position, 0);
  await settle();
  const audio = h.holding('z')!;
  assert.ok(audio, 'the new recording is signed and plays');
  audio.start(180);
  assert.equal(h.state().status, 'playing');
  assert.equal(h.holding('b'), undefined, 'the old one is let go');

  h.player.pause();
  const minted = h.minted.length;
  assert.equal(h.player.replaceCurrent('z', 'y'), true);
  await settle();
  assert.equal(h.state().status, 'paused');
  assert.equal(h.minted.length, minted, 'paused: nothing is fetched until play');
  h.player.next();
  assert.equal(h.state().index, 2, 'what comes next is unchanged');
});

test('Flow goes on: when the queue runs out more tracks are asked for, once per dry answer', async () => {
  const batches = [['b', 'c', 'a'], []];
  let asked = 0;
  const h = harness({
    refill: async () => {
      asked += 1;
      return batches.shift() ?? [];
    },
  });
  h.player.setQueue(['a'], 0, { play: true });
  await settle();
  h.holding('a')!.start(5);
  h.holding('a')!.finish();
  await settle();
  assert.deepEqual(h.state().queue, ['a', 'b', 'c'], 'tracks already queued are not added twice');
  assert.equal(h.state().index, 1);
  await settle();
  h.player.next();
  await settle();
  h.holding('c')!.start(5);
  h.holding('c')!.finish();
  await settle();
  assert.equal(h.state().status, 'stopped');
  h.player.next();
  await settle();
  assert.equal(asked, 2, 'a dry Flow is not asked again and again');
});

test('more tracks on request: the queue grows ahead of its end, and an answer for a replaced queue is dropped', async () => {
  const answers: ((ids: string[]) => void)[] = [];
  const h = harness({ refill: () => new Promise((done) => answers.push(done)) });
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();

  // Two requests while one is on its way share it.
  const first = h.player.more();
  const second = h.player.more();
  await settle();
  assert.equal(answers.length, 1);
  answers[0](['b', 'c', 'd']);
  assert.deepEqual([await first, await second], [true, true]);
  assert.deepEqual(h.state().queue, ['a', 'b', 'c', 'd']);
  assert.equal(h.state().index, 0, 'the playing track stays');

  // The listener starts something else before the answer is there.
  const late = h.player.more();
  await settle();
  h.player.setQueue(['x', 'y'], 0, { play: true });
  answers[1](['e', 'f']);
  assert.equal(await late, false);
  assert.deepEqual(h.state().queue, ['x', 'y']);

  // Nothing new: false, and it is not asked again for this queue.
  const dry = h.player.more();
  await settle();
  answers[2](['x']);
  assert.equal(await dry, false);
  assert.equal(await h.player.more(), false);
  assert.equal(answers.length, 3);
});

test('releasing lets go of both elements and of every signed URL', async () => {
  const h = harness();
  h.player.setQueue(['a', 'b'], 0, { play: true });
  await settle();
  const first = h.holding('a')!;
  first.start(30);
  first.at(20);
  await settle();
  assert.ok(h.holding('b'));
  h.player.release();
  h.audios.forEach((audio) => assert.equal(audio.src, ''));
  assert.equal(h.state().status, 'paused');
  h.player.play();
  await settle();
  assert.deepEqual(h.minted, ['a', 'b', 'a']);
});

test('messages are plain sentences and name the device', () => {
  assert.equal(localMessage('', 'this phone'), '');
  assert.match(localMessage('signed_out', 'this phone'), /signed out of Deezer.*this phone/);
  assert.match(localMessage('budget', 'this phone', 3.2), /continues in 4 s\./);
  assert.match(localMessage('session', 'this phone'), /^This phone is not connected/);
  assert.equal(streamFormatLabel('MP3_320', false), 'MP3 · 320 kbps');
  assert.equal(streamFormatLabel('FLAC', true), 'FLAC · lossless · preview');
  assert.equal(streamFormatLabel('', true), '');
});

test('the output choice is remembered per browser and defaults to the computer', () => {
  const kept = new Map<string, string>();
  useOutputStore({ getItem: (key) => kept.get(key) ?? null, setItem: (key, value) => void kept.set(key, value) });
  assert.equal(rememberedOutput(), 'engine');
  setOutputMode('local');
  assert.equal(getOutputMode(), 'local');
  assert.equal(kept.get(OUTPUT_KEY), 'local');
  assert.equal(rememberedOutput(), 'local');
  setOutputMode('engine');
  assert.equal(rememberedOutput(), 'engine');
  kept.set(OUTPUT_KEY, 'something else');
  assert.equal(rememberedOutput(), 'engine');
});
