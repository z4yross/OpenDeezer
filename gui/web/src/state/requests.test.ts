import assert from 'node:assert/strict';
import { test } from 'node:test';
import { requestNotice, somethingOn } from './requests.ts';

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
