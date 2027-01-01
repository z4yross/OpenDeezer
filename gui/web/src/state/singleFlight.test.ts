import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createSingleFlight } from './singleFlight.ts';

/** A run whose end the test decides. */
function manual() {
  const ends: (() => void)[] = [];
  const run = () => new Promise<void>((resolve) => ends.push(resolve));
  return { run, ends };
}
const tick = () => new Promise<void>((resolve) => setImmediate(resolve));

test('starts that arrive together make one run', async () => {
  const { run, ends } = manual();
  let settled = 0;
  const flight = createSingleFlight(run, () => settled++);
  flight.start();
  flight.start();
  flight.start();
  assert.equal(ends.length, 1);
  assert.equal(flight.busy, true);
  ends[0]();
  await tick();
  assert.equal(settled, 1);
  assert.equal(flight.busy, false);
  flight.start();
  assert.equal(ends.length, 2);
});

test('a run that hangs does not block the starts after a manual retry took over', async () => {
  const { run, ends } = manual();
  let settled = 0;
  const flight = createSingleFlight(run, () => settled++);
  flight.start(); // A: its request hangs
  flight.supersede(); // the person tapped "Try again", and that try failed
  flight.start(); // the timer armed by that failure
  assert.equal(ends.length, 2, 'the timer started a new run although A never settled');
  ends[1]();
  await tick();
  assert.equal(flight.busy, false);
  assert.equal(settled, 1);
  // A settles at last: it must not mark a later run as over, and `settled` still runs so a retry gets armed.
  flight.start();
  assert.equal(ends.length, 3);
  ends[0]();
  await tick();
  assert.equal(flight.busy, true, 'the run under way is not A');
  assert.equal(settled, 2);
});

test('a run that rejects is over like any other', async () => {
  let settled = 0;
  const flight = createSingleFlight(() => Promise.reject(new Error('no')), () => settled++);
  flight.start();
  await tick();
  assert.equal(flight.busy, false);
  assert.equal(settled, 1);
});
