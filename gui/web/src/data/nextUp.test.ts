import assert from 'node:assert/strict';
import { test } from 'node:test';
import { nextUp, nextUpAction, oldestFirst, stepIndex } from './nextUp.ts';

interface Ep {
  id: string;
  released?: string;
  played?: boolean;
  progress?: number;
}

const fresh = (id: string, released?: string): Ep => ({ id, released });
const heard = (id: string, released?: string): Ep => ({ id, released, played: true, progress: 1 });
const half = (id: string, released?: string): Ep => ({ id, released, progress: 0.4 });

const pick = (list: Ep[]) => {
  const n = nextUp(list);
  return n && `${n.episode.id} ${n.state}`;
};

test('nextUp: nothing heard yet offers the newest episode', () => {
  assert.equal(pick([fresh('3'), fresh('2'), fresh('1')]), '3 latest');
  assert.equal(pick([]), null);
});

test('nextUp: the newest episode touched, when half heard, is resumed', () => {
  assert.equal(pick([fresh('4'), half('3'), heard('2'), fresh('1')]), '3 resume');
  assert.equal(pick([half('2'), heard('1')]), '2 resume');
});

test('nextUp: after the last one heard comes the oldest newer one not heard', () => {
  assert.equal(pick([fresh('4'), fresh('3'), heard('2'), fresh('1')]), '3 next');
  // A newer episode skipped is not jumped over.
  assert.equal(pick([fresh('4'), heard('3'), fresh('2'), heard('1')]), '4 next');
  // An older one left half heard is left behind.
  assert.equal(pick([fresh('3'), heard('2'), half('1')]), '3 next');
});

test('nextUp: every episode heard waits on the newest', () => {
  assert.equal(pick([heard('3'), heard('2'), fresh('1')]), '3 waiting');
});

test('nextUp orders by release date when every episode has one', () => {
  // Out of order on purpose: 2026-03 is the newest.
  const list = [heard('a', '2026-01-01'), fresh('c', '2026-03-01'), fresh('b', '2026-02-01')];
  assert.equal(pick(list), 'b next');
  // A missing date: the list order (newest first) stands.
  assert.equal(pick([fresh('x'), heard('y', '2026-01-01'), fresh('z', '2025-01-01')]), 'x next');
});

test('oldestFirst is the queue order of a show', () => {
  const ids = (l: Ep[]) => l.map((e) => e.id).join(' ');
  assert.equal(ids(oldestFirst([fresh('3'), fresh('2'), fresh('1')])), '1 2 3');
  assert.equal(ids(oldestFirst([fresh('b', '2026-02-01'), fresh('c', '2026-03-01'), fresh('a', '2026-01-01')])), 'a b c');
});

test('stepIndex moves through a queue, next-unheard past episodes already heard', () => {
  const heard = [false, true, true, false, true];
  assert.equal(stepIndex(heard, 0, 'next'), 1);
  assert.equal(stepIndex(heard, 0, 'next-unheard'), 3);
  assert.equal(stepIndex(heard, 3, 'next-unheard'), -1);
  assert.equal(stepIndex(heard, 4, 'next'), -1);
  assert.equal(stepIndex(heard, 3, 'prev'), 2);
  assert.equal(stepIndex(heard, 0, 'prev'), -1);
});

test('nextUpAction names the primary button', () => {
  assert.equal(nextUpAction('resume'), 'Continue');
  assert.equal(nextUpAction('next'), 'Play next');
  assert.equal(nextUpAction('latest'), 'Play latest');
  assert.equal(nextUpAction('waiting'), 'Play again');
});
