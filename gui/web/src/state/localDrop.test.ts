/**
 * The browser player's queue when the "Not for me" list changes: blocked
 * tracks leave what is still to come, nothing else moves.
 */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createLocalPlayer } from './localCore.ts';
import type { AudioLike, LocalDeps } from './localCore.ts';

/** An element that never loads anything: these tests are about the queue. */
class StillAudio implements AudioLike {
  src = '';
  currentTime = 0;
  volume = 1;
  preload = '';
  duration = NaN;
  ended = false;
  play(): Promise<void> {
    return Promise.resolve();
  }
  pause(): void {}
  load(): void {}
  removeAttribute(): void {
    this.src = '';
  }
  addEventListener(): void {}
}

function playerWith(random: () => number = () => 0) {
  const deps: LocalDeps = {
    createAudio: () => new StillAudio(),
    mint: async (id) => ({ url: `signed:${id}`, expiresAt: Date.now() + 3_600_000 }),
    probe: async () => ({ status: 200, retryAfter: 0, format: 'MP3_320', preview: false }),
    now: () => Date.now(),
    setTimer: () => 0,
    clearTimer: () => {},
    random,
    onChange: () => {},
  };
  return createLocalPlayer(deps);
}

test('blocked tracks leave the rows after the playing one; played rows and the playing row stay', () => {
  const p = playerWith();
  p.setQueue(['a', 'x', 'b', 'c', 'x2', 'd'], 2, { play: false });
  const removed = p.dropUpcoming(new Set(['a', 'b', 'x2', 'd', 'nowhere']));
  assert.equal(removed, 2);
  // "a" was played and "b" is playing: both stay although they are blocked now.
  assert.deepEqual(p.getState().queue, ['a', 'x', 'b', 'c']);
  assert.equal(p.getState().index, 2);
});

test('nothing blocked, nothing playing: the queue is left as it is', () => {
  const p = playerWith();
  assert.equal(p.dropUpcoming(new Set(['a'])), 0);
  p.setQueue(['a', 'b'], 0, { play: false });
  const before = p.getState().queue;
  assert.equal(p.dropUpcoming(new Set()), 0);
  assert.equal(p.dropUpcoming(new Set(['zzz'])), 0);
  assert.equal(p.getState().queue, before);
});

test('after a drop, next goes to the row that now follows', () => {
  const p = playerWith();
  p.setQueue(['a', 'b', 'c', 'd'], 0, { play: false });
  assert.equal(p.dropUpcoming(new Set(['b', 'c'])), 2);
  p.next();
  assert.equal(p.getState().queue[p.getState().index], 'd');
});

test('under shuffle every row not played yet can go, and the cursor follows its track', () => {
  const p = playerWith(() => 0);
  p.setQueue(['a', 'b', 'c', 'd', 'e'], 3, { play: false, shuffle: true });
  // Playing "d" (row 3). "a" and "b" come before it in the list but were not played: they are still to come.
  assert.equal(p.dropUpcoming(new Set(['a', 'b', 'd'])), 2);
  const s = p.getState();
  assert.deepEqual(s.queue, ['c', 'd', 'e']);
  assert.equal(s.queue[s.index], 'd');
});

test('a moved row takes its new place; the playing row and the way back follow their tracks', () => {
  const p = playerWith();
  p.setQueue(['a', 'b', 'c', 'd', 'e'], 1, { play: false });
  p.move(4, 2);
  assert.deepEqual(p.getState().queue, ['a', 'b', 'e', 'c', 'd']);
  assert.equal(p.getState().index, 1);
  p.move(0, 3);
  assert.deepEqual(p.getState().queue, ['b', 'e', 'c', 'a', 'd']);
  assert.equal(p.getState().queue[p.getState().index], 'b');
  const before = p.getState().queue;
  p.move(1, 1);
  p.move(0, 9);
  assert.equal(p.getState().queue, before);
});
