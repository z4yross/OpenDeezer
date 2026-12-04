import assert from 'node:assert/strict';
import { test } from 'node:test';
import { episodeProgress, formatDay, isListened, mergeEpisodeMark, skipTarget } from './format.ts';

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

test('episodeProgress counts a played flag or the end of the episode as played', () => {
  assert.deepEqual(episodeProgress(0, 0, true), { label: 'Played', fraction: 1 });
  assert.deepEqual(episodeProgress(600_000, 575_000, false), { label: 'Played', fraction: 1 });
  // 95% of an hour, with three minutes still to go.
  assert.deepEqual(episodeProgress(3_600_000, 3_420_000, false), { label: 'Played', fraction: 1 });
  assert.equal(episodeProgress(3_600_000, 3_400_000, false)?.label, '3 min left');
  // Never "0 min left": 40 s left of a 10 min episode is not heard yet.
  assert.equal(episodeProgress(600_000, 560_000, false)?.label, '1 min left');
});

test('isListened: the last 5% and at most three minutes, for short and long episodes', () => {
  assert.equal(isListened(0, 5_000), false);
  assert.equal(isListened(600_000, 0), false);
  // 30 s: not on its first second.
  assert.equal(isListened(30_000, 1_000), false);
  assert.equal(isListened(30_000, 28_000), false);
  assert.equal(isListened(30_000, 28_500), true);
  // 2 min: not halfway.
  assert.equal(isListened(120_000, 60_000), false);
  assert.equal(isListened(120_000, 113_000), false);
  assert.equal(isListened(120_000, 114_000), true);
  // 60 min.
  assert.equal(isListened(3_600_000, 3_419_000), false);
  assert.equal(isListened(3_600_000, 3_420_000), true);
  // 3 h: three minutes before the end, not nine.
  assert.equal(isListened(10_800_000, 10_619_000), false);
  assert.equal(isListened(10_800_000, 10_620_000), true);
});

test('mergeEpisodeMark: a mark set by hand wins, otherwise played by either and the further position', () => {
  assert.equal(mergeEpisodeMark(undefined, undefined), undefined);
  assert.deepEqual(mergeEpisodeMark({ positionMs: 900_000, played: false }, undefined), { positionMs: 900_000, played: false });
  assert.deepEqual(mergeEpisodeMark(undefined, { positionMs: 60_000, played: false }), { positionMs: 60_000, played: false });
  assert.deepEqual(mergeEpisodeMark({ positionMs: 900_000, played: false }, { positionMs: 60_000, played: false }), { positionMs: 900_000, played: false });
  assert.deepEqual(mergeEpisodeMark({ positionMs: 900_000, played: true }, { positionMs: 60_000, played: false }), { positionMs: 900_000, played: true });
  assert.deepEqual(mergeEpisodeMark({ positionMs: 900_000, played: true }, { positionMs: 0, played: false, override: true }), { positionMs: 0, played: false });
  assert.deepEqual(mergeEpisodeMark({ positionMs: 10_000, played: false }, { positionMs: 10_000, played: true, override: true }), { positionMs: 10_000, played: true });
});

test('skipTarget stays inside the episode', () => {
  assert.equal(skipTarget(5, -10, 600), 0);
  assert.equal(skipTarget(100, 10, 600), 110);
  assert.equal(skipTarget(595, 10, 600), 599);
  assert.equal(skipTarget(100, 10, 0), 110);
});
