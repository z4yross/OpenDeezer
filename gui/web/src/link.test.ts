/** Tests for reading the link a device was opened with. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readLink } from './link.ts';

/** Shaped like the engine's: 43 base64url characters. Not a working secret. */
const KEY = 'AbCdEfGhIjKlMnOpQrStUvWxYz0123456789-_AbCdE';

test('the key is read from the fragment of the join link', () => {
  assert.equal(KEY.length, 43);
  assert.deepEqual(readLink('/join', '', `#k=${KEY}`), { key: KEY, stale: false, replaceWith: '/' });
  // The same without the leading "#", and with a trailing slash on the path.
  assert.deepEqual(readLink('/join/', '', `k=${KEY}`), { key: KEY, stale: false, replaceWith: '/' });
});

test('the address that replaces the link has no fragment and no join path, so the key leaves the address bar and the history', () => {
  const link = readLink('/join', '?mock=1', `#k=${KEY}`);
  assert.equal(link.replaceWith, '/?mock=1');
  assert.equal(link.replaceWith?.includes(KEY), false);
  assert.equal(link.replaceWith?.includes('#'), false);
  // Served under a prefix: only the last segment goes.
  assert.equal(readLink('/player/join', '', `#k=${KEY}`).replaceWith, '/player/');
  // A key on the plain address is taken, and removed, as well.
  assert.deepEqual(readLink('/', '', `#k=${KEY}`), { key: KEY, stale: false, replaceWith: '/' });
});

test('old links with a code are rejected, and the code is removed from the address without being read', () => {
  assert.deepEqual(readLink('/remote', '', '#code=123456'), { key: '', stale: true, replaceWith: '/' });
  assert.deepEqual(readLink('/join', '', '#code=ABCDEF'), { key: '', stale: true, replaceWith: '/' });
  assert.deepEqual(readLink('/', '', '#code=123456'), { key: '', stale: true, replaceWith: '/' });
  // A code is never promoted to a key, whatever it looks like.
  assert.equal(readLink('/join', '', `#code=${KEY}`).key, '');
});

test('a join address without a usable key is stale', () => {
  assert.deepEqual(readLink('/join', '', ''), { key: '', stale: true, replaceWith: '/' });
  assert.deepEqual(readLink('/remote', '', ''), { key: '', stale: true, replaceWith: '/' });
  // Cut off, empty, or with characters a key never has.
  for (const bad of ['#k=', '#k=short', `#k=${KEY.slice(0, 20)}`, `#k=${KEY.slice(0, 42)}%20`, `#k=${KEY}!`, `#k=${'a'.repeat(200)}`]) {
    const link = readLink('/join', '', bad);
    assert.deepEqual([link.key, link.stale, link.replaceWith], ['', true, '/'], bad);
  }
});

test('the app\'s own routes and plain addresses are left alone', () => {
  assert.deepEqual(readLink('/', '', ''), { key: '', stale: false, replaceWith: null });
  assert.deepEqual(readLink('/', '?mock=1', '#/album/low-tide'), { key: '', stale: false, replaceWith: null });
  assert.deepEqual(readLink('/index.html', '', '#/search?q=k%3Dx'), { key: '', stale: false, replaceWith: null });
  // A route never yields a key, even one that names it.
  assert.equal(readLink('/', '', `#/search?k=${KEY}`).key, '');
  // On the join page a route fragment is dropped with the page: there is nothing to keep.
  assert.deepEqual(readLink('/join', '', '#/home'), { key: '', stale: true, replaceWith: '/' });
});
