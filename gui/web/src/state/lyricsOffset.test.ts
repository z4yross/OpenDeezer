import assert from 'node:assert/strict';
import { test } from 'node:test';
import { clampOffset, lyricsPosition, offsetLabel, parseOffsets, stepOffset, withOffset } from './lyricsOffset.ts';

test('clampOffset keeps a 0.1 s grid within ±5 s', () => {
  assert.equal(clampOffset(0.34), 0.3);
  assert.equal(clampOffset(-0.36), -0.4);
  assert.equal(clampOffset(7), 5);
  assert.equal(clampOffset(-12.3), -5);
  assert.equal(clampOffset(Number.NaN), 0);
  assert.ok(Object.is(clampOffset(-0.01), 0), 'no negative zero');
});

test('stepOffset walks in exact tenths and stops at the ends', () => {
  let v = 0;
  for (let i = 0; i < 3; i++) v = stepOffset(v, 1);
  assert.equal(v, 0.3); // not 0.30000000000000004
  for (let i = 0; i < 6; i++) v = stepOffset(v, -1);
  assert.equal(v, -0.3);
  assert.equal(stepOffset(5, 1), 5);
  assert.equal(stepOffset(-5, -1), -5);
  assert.equal(stepOffset(4.95, 1), 5);
});

test('lyricsPosition: earlier lights a line before its stamp, later after it', () => {
  assert.equal(lyricsPosition(10, 0), 10);
  // Lyrics 0.5 s earlier: at 9.5 s of playback, the line stamped 10 s is already the sung one.
  assert.equal(lyricsPosition(9.5, -0.5), 10);
  // Lyrics 1 s later: the line stamped 10 s waits until 11 s.
  assert.equal(lyricsPosition(11, 1), 10);
  assert.equal(lyricsPosition(10, 99), 5, 'the offset is clamped');
});

test('offsetLabel says which way and how far', () => {
  assert.equal(offsetLabel(0), 'On time');
  assert.equal(offsetLabel(-0.3), '0.3 s earlier');
  assert.equal(offsetLabel(1.2), '1.2 s later');
});

test('withOffset sets, forgets at zero, moves the latest last and stays bounded', () => {
  const start: [string, number][] = [
    ['30', 0.2],
    ['10', -1],
  ];
  assert.deepEqual(withOffset(start, '20', 0.5), [
    ['30', 0.2],
    ['10', -1],
    ['20', 0.5],
  ]);
  assert.deepEqual(withOffset(start, '30', 0.4), [
    ['10', -1],
    ['30', 0.4],
  ]);
  assert.deepEqual(withOffset(start, '10', 0), [['30', 0.2]]);
  assert.deepEqual(withOffset(start, '40', 1, 2), [
    ['10', -1],
    ['40', 1],
  ]);
  assert.deepEqual(start, [
    ['30', 0.2],
    ['10', -1],
  ]);
});

test('parseOffsets drops what is broken', () => {
  assert.deepEqual(parseOffsets(null), []);
  assert.deepEqual(parseOffsets('not json'), []);
  assert.deepEqual(parseOffsets('{"1":2}'), []);
  assert.deepEqual(parseOffsets('[["1",0.25],["2","x"],[3,1],"junk",["4",9]]'), [
    ['1', 0.3],
    ['4', 5],
  ]);
});
