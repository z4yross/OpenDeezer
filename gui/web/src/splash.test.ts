import assert from 'node:assert/strict';
import { test } from 'node:test';
import { SPLASH_MAX_MS, SPLASH_MIN_MS, splashCanLeave, splashWait } from './splash.ts';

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

test('the splash stays while the engine is still signing in on its own', () => {
  assert.equal(splashCanLeave('ready', { loggedIn: false, loggingIn: true }), false);
  assert.equal(splashCanLeave('ready', { loggedIn: true, loggingIn: false }), true);
  assert.equal(splashCanLeave('ready', { loggedIn: false, loggingIn: false }), true);
  assert.equal(splashCanLeave('ready', null), true);
});

test('the splash stays up a minimum time, and no longer than needed', () => {
  assert.equal(splashWait(0), SPLASH_MIN_MS);
  assert.equal(splashWait(400), SPLASH_MIN_MS - 400);
  assert.equal(splashWait(SPLASH_MIN_MS), 0);
  assert.equal(splashWait(SPLASH_MIN_MS + 5_000), 0);
  assert.ok(SPLASH_MIN_MS >= 1_000 && SPLASH_MIN_MS <= 2_000 && SPLASH_MIN_MS < SPLASH_MAX_MS);
});
