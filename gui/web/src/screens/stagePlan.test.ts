/** Unit tests for how the poster shares the space under the transport. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { SPREAD_MAX, SPREAD_MIN, STAGE_GAP, STRIP_FULL, STRIP_MIN, stagePlan } from './stagePlan.ts';

test('too little room shows nothing', () => {
  assert.deepEqual(stagePlan(0), { spread: 0, strip: 0 });
  assert.deepEqual(stagePlan(STRIP_MIN - 1), { spread: 0, strip: 0 });
});

test('room for the strip but not the spread: the lyrics take the space', () => {
  assert.deepEqual(stagePlan(STRIP_MIN), { spread: 0, strip: STRIP_MIN });
  assert.deepEqual(stagePlan(SPREAD_MIN - 1), { spread: 0, strip: SPREAD_MIN - 1 });
});

test('the spread shows whole as soon as it fits, and never past its own height', () => {
  assert.deepEqual(stagePlan(SPREAD_MIN), { spread: SPREAD_MIN, strip: 0 });
  const both = SPREAD_MIN + STAGE_GAP + STRIP_FULL;
  assert.deepEqual(stagePlan(both - 1), { spread: Math.min(SPREAD_MAX, both - 1), strip: 0 });
  assert.deepEqual(stagePlan(both), { spread: SPREAD_MIN, strip: STRIP_FULL });
  assert.equal(stagePlan(5000).spread, SPREAD_MAX);
});

test('the parts never add up to more than the room', () => {
  for (let h = 0; h < 900; h += 7) {
    const p = stagePlan(h);
    assert.ok(p.spread + p.strip + (p.spread && p.strip ? STAGE_GAP : 0) <= h, `height ${h}`);
  }
});

test('nothing playing: the strip only', () => {
  assert.deepEqual(stagePlan(400, false), { spread: 0, strip: STRIP_FULL });
});

test('lyrics on screen elsewhere: never the strip, the spread alone when it fits', () => {
  assert.deepEqual(stagePlan(STRIP_MIN, true, false), { spread: 0, strip: 0 });
  assert.deepEqual(stagePlan(SPREAD_MIN, true, false), { spread: SPREAD_MIN, strip: 0 });
  assert.deepEqual(stagePlan(SPREAD_MIN + STAGE_GAP + STRIP_FULL, true, false), { spread: SPREAD_MAX, strip: 0 });
  assert.deepEqual(stagePlan(400, false, false), { spread: 0, strip: 0 });
  for (let h = 0; h < 900; h += 7) assert.equal(stagePlan(h, true, false).strip, 0);
});
