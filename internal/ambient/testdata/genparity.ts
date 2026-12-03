/**
 * Writes parity.json: pixels and what the web UI's pickInks and fallbackInks
 * answer for them, for the Go port's test (TestParityWithWebUI).
 *
 *   node --experimental-strip-types internal/ambient/testdata/genparity.ts
 *
 * Run it again after changing gui/web/src/cover/inks.ts.
 */
import { writeFileSync } from 'node:fs';
import { fallbackInks, pickInks } from '../../../gui/web/src/cover/inks.ts';

let seed = 0x1234abcd;
function rand(): number {
  // mulberry32
  seed = (seed + 0x6d2b79f5) | 0;
  let t = seed;
  t = Math.imul(t ^ (t >>> 15), t | 1);
  t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
  return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
}
const int = (n: number) => Math.floor(rand() * n);

/** A few flat areas with noise, and some pixels too transparent to count. */
function cover(size: number): Uint8Array {
  const areas = Array.from({ length: 1 + int(5) }, () => [int(256), int(256), int(256)]);
  const noise = int(40);
  const px = new Uint8Array(size * size * 4);
  for (let i = 0; i < size * size; i++) {
    const x = (i % size) / size;
    const y = Math.floor(i / size) / size;
    const area = areas[Math.min(areas.length - 1, Math.floor(((x + y) * areas.length) / 2))];
    for (let c = 0; c < 3; c++) px[i * 4 + c] = Math.max(0, Math.min(255, area[c] + int(noise * 2 + 1) - noise));
    px[i * 4 + 3] = rand() < 0.03 ? int(128) : 255;
  }
  return px;
}

const cases = [];
for (let n = 0; n < 60; n++) {
  const pixels = cover(n % 3 === 0 ? 32 : 16);
  cases.push({ pixels: Buffer.from(pixels).toString('base64'), inks: pickInks(pixels) });
}
const keys = ['https://e-cdns-images.dzcdn.net/images/cover/abc/500x500-000000-80-0-0.jpg', '3135556', '', 'é✓', 'track-42'];
const fallbacks = keys.map((key) => ({ key, inks: fallbackInks(key) }));
writeFileSync(new URL('./parity.json', import.meta.url), JSON.stringify({ cases, fallbacks }) + '\n');
