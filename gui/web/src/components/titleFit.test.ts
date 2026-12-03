/** Tests for fitting a large title to its box. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { FIT_STEPS, clampLines, fitsBox, graphemes, lineHeightPx, longestFitting, pickFit, shorten } from './titleFit.ts';

const lone = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u;

test('a cut never splits a character', () => {
  // Astral letters (two UTF-16 units each), an emoji with a skin tone, a flag, a combining accent.
  const title = '𝔐𝔞𝔯𝔟𝔩𝔢 👋🏽 🇨🇴 Café 𠜎𠜱𠝹';
  assert.deepEqual(graphemes('a👋🏽🇨🇴é'), ['a', '👋🏽', '🇨🇴', 'é']);
  for (let n = 0; n <= graphemes(title).length; n++) {
    const cut = shorten(title, n);
    assert.ok(!lone.test(cut), `half a surrogate pair at ${n}: ${JSON.stringify(cut)}`);
    assert.ok(title.startsWith(cut.slice(0, -1)), `not a prefix at ${n}`);
  }
  assert.equal(shorten('𝔐𝔞𝔯𝔟𝔩𝔢', 3), '𝔐𝔞𝔯…');
  assert.equal(shorten('👋🏽👋🏽👋🏽', 1), '👋🏽…');
  assert.equal(shorten('Cafés', 4), 'Café…');
});

test('a cut title ends at a word with an ellipsis', () => {
  assert.equal(shorten('Extremely Long Words From the Ballroom', 20), 'Extremely Long Words…');
  assert.equal(shorten('Extremely Long Words From the Ballroom', 16), 'Extremely Long…');
  // One long word: cut inside it.
  assert.equal(shorten('Pneumonoultramicroscopic', 10), 'Pneumonoul…');
  // No dangling separators before the ellipsis.
  assert.equal(shorten('Words, and more', 7), 'Words…');
  assert.equal(shorten('A - B', 3), 'A…');
  assert.equal(shorten('Ab', 0), 'A…');
});

test('the longest cut that fits, found in few questions', () => {
  let asked = 0;
  const n = longestFitting(1000, (k) => {
    asked++;
    return k <= 377;
  });
  assert.equal(n, 377);
  assert.ok(asked <= 11);
  assert.equal(longestFitting(50, () => false), 1);
  assert.equal(longestFitting(50, () => true), 50);
  assert.equal(longestFitting(0, () => true), 1);
});

test('a title that fits keeps its size', () => {
  assert.equal(pickFit(() => true), 1);
});

test('the first step that fits is taken, each step asked once at most', () => {
  const asked: number[] = [];
  const scale = pickFit((s) => {
    asked.push(s);
    return s <= 0.8;
  });
  assert.equal(scale, 0.8);
  assert.deepEqual(asked, [1, 0.9, 0.8]);
});

test('nothing fits: the smallest step, after one pass', () => {
  let calls = 0;
  const scale = pickFit(() => {
    calls++;
    return false;
  });
  assert.equal(scale, FIT_STEPS[FIT_STEPS.length - 1]);
  assert.equal(calls, FIT_STEPS.length);
  assert.equal(pickFit(() => false, []), 1);
});

test('steps go down and never below half the size', () => {
  for (let i = 1; i < FIT_STEPS.length; i++) assert.ok(FIT_STEPS[i] < FIT_STEPS[i - 1]);
  assert.equal(FIT_STEPS[0], 1);
  assert.ok(FIT_STEPS[FIT_STEPS.length - 1] >= 0.5);
});

test('line height from computed styles', () => {
  assert.equal(lineHeightPx('64px', 68), 64);
  assert.equal(lineHeightPx('0.94', 100), 94);
  assert.equal(lineHeightPx('normal', 10), 12);
  assert.equal(lineHeightPx('', 10), 12);
  assert.equal(lineHeightPx('bogus', 10), 12);
});

test('lines from the stylesheet, else the fallback', () => {
  assert.equal(clampLines('3', 2), 3);
  assert.equal(clampLines(' 2', 3), 2);
  assert.equal(clampLines('none', 3), 3);
  assert.equal(clampLines('', 3), 3);
  assert.equal(clampLines('0', 3), 3);
});

test('a box fits by its lines and its width', () => {
  const box = { textHeight: 192, lineHeight: 64, textWidth: 500, boxWidth: 500 };
  assert.equal(fitsBox(box, 3), true);
  assert.equal(fitsBox(box, 2), false);
  // Rounding: a fraction of a line over is still the same number of lines.
  assert.equal(fitsBox({ ...box, textHeight: 195 }, 3), true);
  assert.equal(fitsBox({ ...box, textHeight: 256 }, 3), false);
  // A word wider than the box does not fit, whatever the lines.
  assert.equal(fitsBox({ ...box, textWidth: 540 }, 3), false);
});
