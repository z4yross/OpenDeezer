import assert from 'node:assert/strict';
import { test } from 'node:test';
import { dropIndex, moveItem, movedIndex, shiftFor } from './reorder.ts';

test('moveItem takes a row out and puts it back at the new place', () => {
  assert.deepEqual(moveItem(['a', 'b', 'c', 'd', 'e'], 1, 3), ['a', 'c', 'd', 'b', 'e']);
  assert.deepEqual(moveItem(['a', 'b', 'c', 'd', 'e'], 4, 0), ['e', 'a', 'b', 'c', 'd']);
  assert.deepEqual(moveItem(['a', 'b', 'c'], 0, 2), ['b', 'c', 'a']);
});

test('moveItem leaves the list alone for a no-op or an index outside it, and never changes its input', () => {
  const list = ['a', 'b', 'c'];
  assert.deepEqual(moveItem(list, 1, 1), list);
  assert.deepEqual(moveItem(list, -1, 1), list);
  assert.deepEqual(moveItem(list, 0, 3), list);
  assert.notEqual(moveItem(list, 0, 1), list);
  assert.deepEqual(list, ['a', 'b', 'c']);
});

test('movedIndex follows every row through the move, as the engine cursor does', () => {
  const before = ['a', 'b', 'c', 'd', 'e'];
  for (let from = 0; from < before.length; from++) {
    for (let to = 0; to < before.length; to++) {
      const after = moveItem(before, from, to);
      before.forEach((id, at) => assert.equal(after[movedIndex(at, from, to)], id, `${id} after ${from}->${to}`));
    }
  }
  assert.equal(movedIndex(-1, 0, 3), -1);
});

test('dropIndex counts the other rows above the dragged one', () => {
  const mids = [10, 30, 50, 70, 90];
  assert.equal(dropIndex(mids, 1, 30), 1); // not moved
  assert.equal(dropIndex(mids, 1, 49), 1); // not past the next middle yet
  assert.equal(dropIndex(mids, 1, 51), 2);
  assert.equal(dropIndex(mids, 1, 500), 4);
  assert.equal(dropIndex(mids, 3, 29), 1);
  assert.equal(dropIndex(mids, 3, -50), 0);
});

test('shiftFor slides the rows the dragged one passed, one pitch the other way', () => {
  // Row 1 held over 3: rows 2 and 3 move up.
  assert.deepEqual([0, 1, 2, 3, 4].map((i) => shiftFor(i, 1, 3, 20)), [0, 0, -20, -20, 0]);
  // Row 3 held over 1: rows 1 and 2 move down.
  assert.deepEqual([0, 1, 2, 3, 4].map((i) => shiftFor(i, 3, 1, 20)), [0, 20, 20, 0, 0]);
  assert.deepEqual([0, 1, 2].map((i) => shiftFor(i, 1, 1, 20)), [0, 0, 0]);
});
