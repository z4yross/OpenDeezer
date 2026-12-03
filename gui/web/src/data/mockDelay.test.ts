import assert from 'node:assert/strict';
import { test } from 'node:test';
import { MOCK_DELAY_MAX_MS, mockDelayFrom, parseMockDelay, waitFor } from './mockDelay.ts';

test('parseMockDelay reads a wait in milliseconds', () => {
  assert.equal(parseMockDelay('1500'), 1500);
  assert.equal(parseMockDelay('12.6'), 13);
});

test('parseMockDelay is 0 for nothing, nonsense and negative numbers', () => {
  for (const value of [null, undefined, '', '  ', 'abc', '-5', '0', 'Infinity', 'NaN']) assert.equal(parseMockDelay(value), 0, String(value));
});

test('parseMockDelay is capped', () => {
  assert.equal(parseMockDelay('99999999'), MOCK_DELAY_MAX_MS);
});

test('mockDelayFrom needs an explicit mock=1', () => {
  assert.equal(mockDelayFrom('?mock=1&mockDelay=2000'), 2000);
  assert.equal(mockDelayFrom('?mockDelay=2000&mock=1'), 2000);
  // The dev server falls back to the demo data without mock=1; that must not wait.
  assert.equal(mockDelayFrom('?mockDelay=2000'), 0);
  assert.equal(mockDelayFrom('?mock=0&mockDelay=2000'), 0);
  assert.equal(mockDelayFrom('?mock=1'), 0);
  assert.equal(mockDelayFrom(''), 0);
});

test('waitFor resolves after the wait', async () => {
  const started = Date.now();
  await waitFor(20, new AbortController().signal);
  assert.ok(Date.now() - started >= 15);
});

test('waitFor rejects with an AbortError when aborted', async () => {
  const control = new AbortController();
  const waiting = waitFor(10_000, control.signal);
  control.abort();
  await assert.rejects(waiting, (error: unknown) => (error as Error).name === 'AbortError');
  const already = new AbortController();
  already.abort();
  await assert.rejects(waitFor(10, already.signal), (error: unknown) => (error as Error).name === 'AbortError');
});
