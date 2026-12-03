/** Unit tests for the ink sampler. Run with `pnpm test` (Node's own test runner). */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { FALLBACK_PALETTES, fallbackInks, pickInks } from './inks.ts';

type Rgb = [number, number, number];

/** A cover made of flat areas: [colour, number of pixels]. */
function cover(areas: [Rgb, number][]): Uint8ClampedArray {
  const total = areas.reduce((sum, [, n]) => sum + n, 0);
  const pixels = new Uint8ClampedArray(total * 4);
  let at = 0;
  for (const [[r, g, b], n] of areas) {
    for (let i = 0; i < n; i++) {
      pixels.set([r, g, b, 255], at);
      at += 4;
    }
  }
  return pixels;
}

const ORANGE: Rgb = [255, 90, 54];
const YELLOW: Rgb = [255, 179, 71];
const BLUE: Rgb = [61, 57, 224];
const NAVY: Rgb = [12, 47, 94];

test('three flat areas give back their three colours, the largest first', () => {
  assert.deepEqual(pickInks(cover([[BLUE, 300], [ORANGE, 500], [YELLOW, 224]])), ['#ff5a36', '#3d39e0', '#ffb347']);
});

test('the same pixels always give the same inks', () => {
  const pixels = cover([[ORANGE, 400], [NAVY, 380], [YELLOW, 150], [[240, 240, 240], 94]]);
  const first = pickInks(pixels);
  for (let i = 0; i < 5; i++) assert.deepEqual(pickInks(pixels), first);
  assert.deepEqual(pickInks(Array.from(pixels)), first, 'a plain array is read the same way');
});

test('a saturated colour wins over a larger grey area, and near-black hardly counts', () => {
  const inks = pickInks(cover([[[128, 128, 128], 560], [ORANGE, 200], [[4, 4, 4], 264]]));
  assert.equal(inks?.[0], '#ff5a36');
});

test('the inks are distinct even when the cover has one colour', () => {
  for (const pixels of [cover([[ORANGE, 1024]]), cover([[[128, 128, 128], 1024]]), cover([[[0, 0, 0], 1024]])]) {
    const inks = pickInks(pixels);
    assert.ok(inks);
    assert.equal(new Set(inks).size, 3, inks.join(' '));
    for (const ink of inks) assert.match(ink, /^#[0-9a-f]{6}$/);
  }
});

test('two shades of one hue are not taken for two inks when a third colour is there', () => {
  const inks = pickInks(cover([[[255, 90, 54], 400], [[250, 96, 60], 300], [BLUE, 200], [[20, 160, 120], 124]]));
  assert.ok(inks);
  assert.equal(inks.filter((ink) => ink.startsWith('#f')).length, 1, inks.join(' '));
});

test('transparent pixels are ignored; nothing opaque means no inks', () => {
  const pixels = cover([[ORANGE, 10]]);
  for (let i = 3; i < pixels.length; i += 4) pixels[i] = 0;
  assert.equal(pickInks(pixels), null);
  assert.equal(pickInks(new Uint8ClampedArray(0)), null);
});

test('the fallback palette depends only on the key', () => {
  const url = 'https://cdn.example/cover/abc/250x250.jpg';
  assert.deepEqual(fallbackInks(url), fallbackInks(url));
  assert.ok(FALLBACK_PALETTES.includes(fallbackInks(url)));
  const spread = new Set(Array.from({ length: 60 }, (_, i) => fallbackInks(`track-${i}`).join()));
  assert.ok(spread.size > 3, 'different keys land on different palettes');
});
