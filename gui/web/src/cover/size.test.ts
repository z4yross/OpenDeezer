/** Unit tests for the artwork size helper. Run with `pnpm test` (Node's own test runner). */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { artworkAt } from './size.ts';

const small = 'https://e-cdns-images.dzcdn.net/images/cover/0a1b2c3d4e5f60718293a4b5c6d7e8f9/250x250-000000-80-0-0.jpg';

test('a Deezer cover is asked for at the larger size, the rest of the path kept', () => {
  assert.equal(
    artworkAt(small, 1000),
    'https://e-cdns-images.dzcdn.net/images/cover/0a1b2c3d4e5f60718293a4b5c6d7e8f9/1000x1000-000000-80-0-0.jpg',
  );
  assert.equal(
    artworkAt('https://cdn-images.dzcdn.net/images/artist/abc123/56x56.jpg', 500),
    'https://cdn-images.dzcdn.net/images/artist/abc123/500x500.jpg',
  );
});

test('the size is capped and never lowered', () => {
  assert.ok(artworkAt(small, 4000).includes('/1000x1000-'));
  const big = small.replace('250x250', '1200x1200');
  assert.equal(artworkAt(big, 1000), big);
});

test('other addresses and demo covers come back unchanged', () => {
  for (const url of ['', 'c1', 'https://example.com/images/cover/abc/250x250.jpg', 'https://api.deezer.com/album/1/image', small.replace('250x250', '250x300')]) {
    assert.equal(artworkAt(url, 1000), url);
  }
});
