/** Unit tests for how the poster shares the space under the transport. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { LISTS_MIN, NOTES_MIN, SPREAD_MAX, SPREAD_MIN, STAGE_GAP, STRIP_FULL, STRIP_MIN, stagePlan, stagePlanWithNotes } from './stagePlan.ts';

test('notes: none unless asked, never more than the room, all or nothing', () => {
  assert.equal(stagePlanWithNotes(900, true, false, false).notes, 0);
  for (let h = 0; h < 1400; h += 7) {
    for (const lyrics of [true, false]) {
      const p = stagePlanWithNotes(h, true, lyrics, true);
      const parts = [p.spread, p.strip, p.notes].filter((x) => x > 0);
      const sum = parts.reduce((a, b) => a + b, 0) + Math.max(0, parts.length - 1) * STAGE_GAP;
      assert.ok(sum <= h, `height ${h}`);
      assert.ok(p.notes === 0 || p.notes >= NOTES_MIN, `height ${h}`);
      assert.ok(p.spread === 0 || p.spread >= SPREAD_MIN, `height ${h}`);
      // The strip is never given up for the notes.
      assert.equal(p.strip, stagePlan(h, true, lyrics).strip);
    }
  }
});

test('notes: the spread shrinks to make room, the rest goes to the notes', () => {
  const h = SPREAD_MAX + STAGE_GAP + 40;
  assert.deepEqual(stagePlanWithNotes(h, true, false, true), { spread: h - STAGE_GAP - NOTES_MIN, strip: 0, notes: NOTES_MIN });
  assert.deepEqual(stagePlanWithNotes(1000, true, false, true), { spread: SPREAD_MAX, strip: 0, notes: 1000 - SPREAD_MAX - STAGE_GAP });
  assert.equal(stagePlanWithNotes(SPREAD_MIN + 20, true, false, true).notes, 0);
});

test('lists: a larger smallest height, the same rules', () => {
  const h = SPREAD_MAX + STAGE_GAP + 40;
  assert.deepEqual(stagePlanWithNotes(h, true, false, true, LISTS_MIN), { spread: h - STAGE_GAP - LISTS_MIN, strip: 0, notes: LISTS_MIN });
  // Room for the notes' smallest but not the lists': the spread shrinks further, or the lists stay out.
  const both = SPREAD_MAX + STAGE_GAP + STRIP_FULL + STAGE_GAP + NOTES_MIN;
  assert.equal(stagePlanWithNotes(both, true, true, true, LISTS_MIN).notes, LISTS_MIN);
  assert.equal(stagePlanWithNotes(SPREAD_MIN + STAGE_GAP + LISTS_MIN - 1, true, false, true, LISTS_MIN).notes, 0);
  for (let h = 0; h < 1400; h += 7) {
    const p = stagePlanWithNotes(h, true, true, true, LISTS_MIN);
    assert.ok(p.notes === 0 || p.notes >= LISTS_MIN, `height ${h}`);
    assert.equal(p.strip, stagePlan(h, true, true).strip);
  }
});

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
