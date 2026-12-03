/** Tests for the resize edges of the frameless desktop window. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { EDGE_BAND, edgeAt } from './edges.ts';

test('the middle of the page is no edge', () => {
  assert.equal(edgeAt(640, 400, 1280, 820), null);
  assert.equal(edgeAt(EDGE_BAND, EDGE_BAND, 1280, 820), null);
});

test('each side has its band', () => {
  assert.equal(edgeAt(640, 0, 1280, 820), 'n-resize');
  assert.equal(edgeAt(640, 819, 1280, 820), 's-resize');
  assert.equal(edgeAt(0, 400, 1280, 820), 'w-resize');
  assert.equal(edgeAt(1279, 400, 1280, 820), 'e-resize');
  assert.equal(edgeAt(640, EDGE_BAND - 1, 1280, 820), 'n-resize');
});

test('corners win over sides', () => {
  assert.equal(edgeAt(2, 2, 1280, 820), 'nw-resize');
  assert.equal(edgeAt(1278, 2, 1280, 820), 'ne-resize');
  assert.equal(edgeAt(2, 818, 1280, 820), 'sw-resize');
  assert.equal(edgeAt(1278, 818, 1280, 820), 'se-resize');
});
