/** Tests for the big-screen UI scale. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { BASE_HEIGHT, BASE_WIDTH, MAX_SCALE, scaleFor } from './scale.ts';

test('windows up to the base size are not scaled', () => {
  assert.equal(scaleFor(1280, 800), 1);
  assert.equal(scaleFor(1700, 1000), 1);
  assert.equal(scaleFor(BASE_WIDTH, BASE_HEIGHT), 1);
  assert.equal(scaleFor(0, 0), 1);
});

test('a tall or a wide window scales by its short side only', () => {
  assert.equal(scaleFor(1440, 2560), 1);
  assert.equal(scaleFor(5120, 1080), 1);
  assert.equal(scaleFor(3840, 1200), 1.1);
});

test('big screens scale so the layout keeps the base size', () => {
  assert.equal(scaleFor(3840, 2160), 2);
  assert.equal(scaleFor(2560, 1440), 1.3);
  for (const [w, h] of [[2560, 1440], [3840, 2160], [2200, 1300], [3440, 1440]]) {
    const s = scaleFor(w, h);
    assert.ok(w / s >= BASE_WIDTH && h / s >= BASE_HEIGHT, `${w}x${h} at ${s}`);
  }
});

test('the scale stops growing at the cap', () => {
  assert.equal(scaleFor(7680, 4320), MAX_SCALE);
});
