import assert from 'node:assert/strict';
import { test } from 'node:test';
import { asksBeforeReplacing, replaceNotice, requestNotice, somethingOn } from './requests.ts';

// A saved mix started from a joined device's mix list goes through the same door as an album or Flow
// (startMix -> player.play -> replacing): asked for again while the room listens, started at once otherwise.
test('a guest starting a mix while music is on is asked first; nobody else is', () => {
  const on = { currentId: 'a', status: 'playing' } as const;
  const paused = { currentId: 'a', status: 'paused' } as const;
  const off = { currentId: '', status: 'stopped' } as const;
  assert.equal(asksBeforeReplacing(true, on), true);
  assert.equal(asksBeforeReplacing(true, paused), true);
  assert.equal(asksBeforeReplacing(true, off), false);
  assert.equal(asksBeforeReplacing(false, on), false);
  assert.equal(replaceNotice('Evening'), 'Playing Evening replaces the queue for everybody.');
  assert.equal(replaceNotice(''), 'This replaces the queue for everybody.');
});

test('something is on while a track plays, loads or is paused', () => {
  assert.equal(somethingOn({ currentId: 'a', status: 'playing' }), true);
  assert.equal(somethingOn({ currentId: 'a', status: 'paused' }), true);
  assert.equal(somethingOn({ currentId: 'a', status: 'loading' }), true);
  assert.equal(somethingOn({ currentId: 'a', status: 'stopped' }), false);
  assert.equal(somethingOn({ currentId: 'a', status: 'error' }), false);
  assert.equal(somethingOn({ currentId: '', status: 'stopped' }), false);
});

test('the notice says where the request landed', () => {
  assert.equal(requestNotice('Song', 'x', ['a', 'x', 'b'], 0), 'Up next: Song');
  assert.equal(requestNotice('Song', 'x', ['a', 'r', 'x', 'b'], 0), 'Added to the queue: Song · after 1 song');
  assert.equal(requestNotice('Song', 'x', ['a', 'r', 's', 'x'], 0), 'Added to the queue: Song · after 2 songs');
});

test('a request that started playing needs no notice', () => {
  assert.equal(requestNotice('Song', 'x', ['x'], 0), '');
});

test('the playing song asked for again is counted from its waiting copy', () => {
  assert.equal(requestNotice('Song', 'x', ['x', 'r', 'x'], 0), 'Added to the queue: Song · after 1 song');
});

test('a request taken by another device is confirmed without a place', () => {
  assert.equal(requestNotice('Song', 'x', [], -1), 'Added to the queue: Song');
  assert.equal(requestNotice('Song', 'x', ['x', 'a'], 1), 'Added to the queue: Song');
});
