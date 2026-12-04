import assert from 'node:assert/strict';
import { test } from 'node:test';
import { showState } from './showState.ts';

const newFeed = { id: '4299157', title: 'Tipos Míticos', link: '/podcasts/4299157' };

test('showState: a show with episodes lists them', () => {
  assert.deepEqual(showState({ episodes: [{}] }), { kind: 'episodes' });
});

test('showState: an available show without episodes says there are none yet', () => {
  const s = showState({ episodes: [], unavailable: false });
  assert.equal(s.kind, 'empty');
  assert.equal(s.kind === 'empty' && s.title, 'No episodes yet');
  assert.equal(showState({ episodes: [] }).kind, 'empty');
});

test('showState: a disabled show says so, even with no replacement', () => {
  const s = showState({ episodes: [], unavailable: true });
  assert.equal(s.kind, 'unavailable');
  assert.equal(s.kind === 'unavailable' && s.title, 'This show is no longer available on Deezer');
  assert.equal(s.kind === 'unavailable' && s.replacement, undefined);
});

test('showState: a disabled show offers its new feed, and following it only when not followed yet', () => {
  const s = showState({ episodes: [], unavailable: true, replacement: newFeed, replacementFollowed: false });
  assert.equal(s.kind, 'unavailable');
  assert.deepEqual(s.kind === 'unavailable' && s.replacement, { ...newFeed, canFollow: true });

  const followed = showState({ episodes: [], unavailable: true, replacement: newFeed, replacementFollowed: true });
  assert.equal(followed.kind === 'unavailable' && followed.replacement?.canFollow, false);

  // Whether it is followed cannot be told: the link stays, the follow control goes.
  const unknown = showState({ episodes: [], unavailable: true, replacement: newFeed });
  assert.equal(unknown.kind === 'unavailable' && unknown.replacement?.canFollow, false);
  assert.equal(unknown.kind === 'unavailable' && unknown.replacement?.link, '/podcasts/4299157');
});
