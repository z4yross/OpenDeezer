import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  EDGE_PX,
  FLICK_PX_PER_MS,
  MIN_DISTANCE_PX,
  RUBBER_PX,
  SLOP_PX,
  coverAfterSkip,
  dragOffset,
  lockAxis,
  neighbours,
  releaseWay,
  skipIgnored,
  skipOutcome,
  startsAtEdge,
  velocityOf,
  wayOf,
} from './swipe.ts';
import type { QueueView } from './swipe.ts';

test('startsAtEdge leaves the strips along both sides to the system back gesture', () => {
  assert.equal(startsAtEdge(0, 390), true);
  assert.equal(startsAtEdge(EDGE_PX - 1, 390), true);
  assert.equal(startsAtEdge(EDGE_PX, 390), false);
  assert.equal(startsAtEdge(195, 390), false);
  assert.equal(startsAtEdge(390 - EDGE_PX, 390), false);
  assert.equal(startsAtEdge(390 - EDGE_PX + 1, 390), true);
  assert.equal(startsAtEdge(30, 390, 40), true);
});

test('lockAxis waits for the slop, then picks the larger axis; a tie scrolls', () => {
  assert.equal(lockAxis(0, 0), 'pending');
  assert.equal(lockAxis(SLOP_PX - 1, -(SLOP_PX - 1)), 'pending');
  assert.equal(lockAxis(SLOP_PX, 2), 'x');
  assert.equal(lockAxis(-SLOP_PX - 4, 6), 'x');
  assert.equal(lockAxis(3, SLOP_PX), 'y');
  assert.equal(lockAxis(-5, -SLOP_PX - 2), 'y');
  assert.equal(lockAxis(12, 12), 'y');
});

test('wayOf: left is next, right is previous', () => {
  assert.equal(wayOf(-1), 'next');
  assert.equal(wayOf(1), 'prev');
  assert.equal(wayOf(0), null);
});

test('dragOffset follows the finger towards a side it can skip to', () => {
  assert.equal(dragOffset(-120, true, true), -120);
  assert.equal(dragOffset(80, true, true), 80);
  assert.equal(dragOffset(0, true, true), 0);
});

test('dragOffset holds back towards a side with nothing, never past the rubber band', () => {
  const small = dragOffset(20, false, true);
  const big = dragOffset(400, false, true);
  assert.ok(small > 0 && small < 20);
  assert.ok(big > small && big < RUBBER_PX);
  const left = dragOffset(-400, true, false);
  assert.ok(left < 0 && left > -RUBBER_PX);
});

test('velocityOf measures the last stretch only', () => {
  assert.equal(velocityOf([]), 0);
  assert.equal(velocityOf([{ x: 10, t: 0 }]), 0);
  assert.equal(velocityOf([{ x: 0, t: 0 }, { x: -50, t: 50 }]), -1);
  // A slow start long ago does not water down a fast end.
  const samples = [
    { x: 0, t: 0 },
    { x: 2, t: 400 },
    { x: 4, t: 900 },
    { x: 64, t: 960 },
    { x: 104, t: 1000 },
  ];
  assert.equal(velocityOf(samples), 1);
  assert.equal(velocityOf([{ x: 5, t: 10 }, { x: 9, t: 10 }]), 0);
});

test('velocityOf: a pause before letting go is no flick once the release is a sample', () => {
  const moves = [
    { x: 0, t: 0 },
    { x: -40, t: 30 },
    { x: -80, t: 60 },
  ];
  assert.ok(velocityOf(moves) <= -FLICK_PX_PER_MS);
  // Held still for 250 ms, then released where it stood.
  assert.equal(velocityOf([...moves, { x: -80, t: 310 }]), 0);
  // Held 60 ms: what is left of the throw is too slow to count.
  assert.ok(Math.abs(velocityOf([...moves, { x: -80, t: 120 }])) < FLICK_PX_PER_MS);
  assert.equal(releaseWay({ width: 340, canPrev: true, canNext: true, dx: -80, velocity: velocityOf([...moves, { x: -80, t: 310 }]) }), null);
});

const base = { width: 340, canPrev: true, canNext: true };

test('releaseWay skips past the distance threshold, either way', () => {
  assert.equal(releaseWay({ ...base, dx: -110, velocity: 0 }), 'next');
  assert.equal(releaseWay({ ...base, dx: 110, velocity: 0 }), 'prev');
});

test('releaseWay sends a short slow drag back', () => {
  assert.equal(releaseWay({ ...base, dx: -90, velocity: -0.1 }), null);
  assert.equal(releaseWay({ ...base, dx: 40, velocity: 0.2 }), null);
  assert.equal(releaseWay({ ...base, dx: 0, velocity: 0 }), null);
});

test('releaseWay: a small cover still needs the minimum distance', () => {
  assert.equal(releaseWay({ ...base, width: 120, dx: -(MIN_DISTANCE_PX - 1), velocity: 0 }), null);
  assert.equal(releaseWay({ ...base, width: 120, dx: -MIN_DISTANCE_PX, velocity: 0 }), 'next');
});

test('releaseWay takes a quick flick even when short, not a twitch', () => {
  assert.equal(releaseWay({ ...base, dx: -40, velocity: -FLICK_PX_PER_MS }), 'next');
  assert.equal(releaseWay({ ...base, dx: 40, velocity: 0.9 }), 'prev');
  assert.equal(releaseWay({ ...base, dx: -12, velocity: -2 }), null);
});

test('releaseWay cancels a drag thrown back towards the middle', () => {
  assert.equal(releaseWay({ ...base, dx: -200, velocity: 0.8 }), null);
  assert.equal(releaseWay({ ...base, dx: 200, velocity: -0.8 }), null);
});

test('releaseWay never skips towards a side with nothing', () => {
  assert.equal(releaseWay({ ...base, canNext: false, dx: -300, velocity: -2 }), null);
  assert.equal(releaseWay({ ...base, canPrev: false, dx: 300, velocity: 2 }), null);
  assert.equal(releaseWay({ ...base, canPrev: false, dx: -300, velocity: 0 }), 'next');
});

const view = (patch: Partial<QueueView>): QueueView => ({
  queue: ['a', 'b', 'c'],
  index: 1,
  currentId: 'b',
  shuffle: false,
  repeatMode: 'off',
  endless: false,
  ...patch,
});

test('neighbours: the tracks on either side of the queue', () => {
  assert.deepEqual(neighbours(view({})), { canPrev: true, canNext: true, prevId: 'a', nextId: 'c' });
  assert.deepEqual(neighbours(view({ index: 0, currentId: 'a' })), { canPrev: false, canNext: true, prevId: '', nextId: 'b' });
  assert.deepEqual(neighbours(view({ index: 2, currentId: 'c' })), { canPrev: true, canNext: false, prevId: 'b', nextId: '' });
});

test('neighbours: repeat all wraps forwards only, an endless queue always has a next', () => {
  assert.deepEqual(neighbours(view({ index: 2, currentId: 'c', repeatMode: 'all' })), { canPrev: true, canNext: true, prevId: 'b', nextId: 'a' });
  // The engine does not go back from the first track, even on repeat all: no swipe there.
  assert.deepEqual(neighbours(view({ index: 0, currentId: 'a', repeatMode: 'all' })), { canPrev: false, canNext: true, prevId: '', nextId: 'b' });
  assert.deepEqual(neighbours(view({ index: 2, currentId: 'c', endless: true })), { canPrev: true, canNext: true, prevId: 'b', nextId: '' });
  // One track on repeat has nothing to wrap to.
  assert.deepEqual(neighbours(view({ queue: ['a'], index: 0, currentId: 'a', repeatMode: 'all' })), { canPrev: false, canNext: false, prevId: '', nextId: '' });
});

test('neighbours: shuffle can skip but cannot tell what comes, and never back from the first track', () => {
  assert.deepEqual(neighbours(view({ shuffle: true, index: 2, currentId: 'c' })), { canPrev: true, canNext: true, prevId: '', nextId: '' });
  assert.deepEqual(neighbours(view({ shuffle: true, index: 0, currentId: 'a', repeatMode: 'all' })), { canPrev: false, canNext: true, prevId: '', nextId: '' });
});

test('neighbours: nothing playing, or a track outside the queue, cannot be swiped', () => {
  const none = { canPrev: false, canNext: false, prevId: '', nextId: '' };
  assert.deepEqual(neighbours(view({ currentId: '' })), none);
  assert.deepEqual(neighbours(view({ currentId: 'episode-1' })), none);
  assert.deepEqual(neighbours(view({ queue: [], index: -1 })), none);
});

const at = (currentId: string, index: number, position: number) => ({ currentId, index, position });

test('skipOutcome tells a change of track from a restart and from a wait', () => {
  assert.equal(skipOutcome(at('b', 1, 40), at('a', 0, 0)), 'changed');
  // The same track again further down the queue is still a skip.
  assert.equal(skipOutcome(at('b', 1, 40), at('b', 2, 0)), 'changed');
  assert.equal(skipOutcome(at('b', 1, 40), at('b', 1, 0)), 'restarted');
  assert.equal(skipOutcome(at('b', 1, 2), at('b', 1, 2)), 'pending');
  assert.equal(skipOutcome(at('b', 1, 0), at('b', 1, 0)), 'pending');
});

test('coverAfterSkip: slides for a change or an answer to come, goes back for a restart or a refusal', () => {
  assert.equal(coverAfterSkip('changed', false), 'slide');
  assert.equal(coverAfterSkip('changed', true), 'slide');
  assert.equal(coverAfterSkip('restarted', true), 'back');
  assert.equal(coverAfterSkip('restarted', false), 'back');
  // The demo or this browser at the end of a shuffled round: nothing happened, and nothing will.
  assert.equal(coverAfterSkip('pending', false), 'back');
  // The engine: its answer is on its way.
  assert.equal(coverAfterSkip('pending', true), 'slide');
});

test('skipIgnored: the answer kept the same track at the same place', () => {
  assert.equal(skipIgnored(at('b', 1, 4), at('b', 1, 5)), true);
  assert.equal(skipIgnored(at('b', 1, 4), at('c', 2, 0)), false);
  assert.equal(skipIgnored(at('b', 1, 4), at('b', 3, 0)), false);
});
