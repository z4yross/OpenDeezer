import assert from 'node:assert/strict';
import { test } from 'node:test';
import { episodeProgress, formatDay } from './format.ts';

test('formatDay reads both date shapes the engine sends and ignores anything else', () => {
  assert.equal(formatDay('2023-12-26 18:16:52'), '26 Dec 2023');
  assert.equal(formatDay('2021-04-08T05:00:52.000Z'), '8 Apr 2021');
  assert.equal(formatDay(''), '');
  assert.equal(formatDay('yesterday'), '');
});

test('episodeProgress says how much is left, and nothing for an episode that was not started', () => {
  assert.deepEqual(episodeProgress(3_600_000, 900_000, false), { label: '45 min left', fraction: 0.25 });
  assert.equal(episodeProgress(3_600_000, 0, false), null);
  assert.equal(episodeProgress(0, 5_000, false), null);
});

test('episodeProgress counts a played flag or the last seconds as played', () => {
  assert.deepEqual(episodeProgress(0, 0, true), { label: 'Played', fraction: 1 });
  assert.deepEqual(episodeProgress(600_000, 590_000, false), { label: 'Played', fraction: 1 });
  // Never "0 min left".
  assert.equal(episodeProgress(600_000, 560_000, false)?.label, '1 min left');
});
