import assert from 'node:assert/strict';
import { test } from 'node:test';
import { SPLASH_MAX_MS, splashCanLeave } from './splash.ts';

test('the splash stays while the engine is being reached', () => {
  assert.equal(splashCanLeave('connecting'), false);
  assert.equal(splashCanLeave('joining'), false);
});

test('the splash goes once there is something to show', () => {
  for (const phase of ['ready', 'unreachable', 'outside', 'mock'] as const) assert.equal(splashCanLeave(phase), true, phase);
});

test('the splash has a time limit', () => {
  assert.ok(SPLASH_MAX_MS > 0 && SPLASH_MAX_MS <= 20_000);
});
