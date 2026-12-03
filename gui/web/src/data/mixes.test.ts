import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ApiMixProfile } from '../api/types.ts';
import {
  addArtist,
  addSeedLane,
  draftBody,
  draftOf,
  draftProblem,
  emptyDraft,
  hasProfile,
  isPrivate,
  laneLine,
  mixLine,
  privateLine,
  spotifyLine,
  toggleFlow,
  toggleProfile,
} from './mixes.ts';

const bot: ApiMixProfile = { id: '2', name: 'bot', picture: '', label: 'Techno', hidden: false };
const unnamed: ApiMixProfile = { id: '3', name: 'Mercurio', picture: '', label: ' ', hidden: false };

test('a new draft starts from the listener’s own Flow and needs a name', () => {
  const d = emptyDraft();
  assert.equal(d.lanes.length, 1);
  assert.equal(d.lanes[0].kind, 'flow');
  assert.equal(draftProblem(d), 'Give the mix a name.');
  assert.equal(draftProblem({ ...d, name: 'Mine' }), '');
  assert.equal(draftProblem(toggleFlow({ ...d, name: 'Mine' }, false)), 'Pick at least one lane.');
});

test('profiles go in and out once, labelled by their style or else their name', () => {
  let d = toggleProfile(emptyDraft(), bot, true);
  d = toggleProfile(d, bot, true);
  assert.equal(d.lanes.filter((l) => l.kind === 'profile').length, 1);
  assert.equal(d.lanes[1].label, 'Techno');
  d = toggleProfile(d, unnamed, true);
  assert.equal(d.lanes[2].label, 'Mercurio');
  d = toggleProfile(d, bot, false);
  assert.ok(!hasProfile(d, '2'));
  assert.equal(laneLine(d.lanes[1], [unnamed]), 'Flow of Mercurio');
});

test('seed lanes: a suggestion is added once, artists are added to it, and an empty one cannot be saved', () => {
  const lane = { id: 's1', kind: 'seeds' as const, label: 'Metal', artists: [{ id: '27', name: 'Metallica' }], tracks: [{ id: '9', name: 'One' }] };
  let d = { ...emptyDraft(), name: 'x' };
  d = addSeedLane(d, lane);
  d = addSeedLane(d, { ...lane, artists: [...lane.artists], tracks: [...lane.tracks] });
  assert.equal(d.lanes.length, 2);
  assert.equal(d.lanes[1].id, undefined, 'the import id is not a lane id');
  d = addArtist(d, 1, { id: '27', name: 'Metallica' });
  d = addArtist(d, 1, { id: '30', name: 'Slayer' });
  assert.deepEqual(d.lanes[1].artists?.map((a) => a.id), ['27', '30']);
  assert.match(laneLine(d.lanes[1], []), /Metallica, Slayer, One/);
  const empty = addSeedLane(d, { kind: 'seeds', label: 'Picked', artists: [] });
  assert.match(draftProblem(empty), /Add an artist to Picked/);
});

test('the saved body leaves weights of 1 out and keeps only what a kind uses', () => {
  const d = draftOf({
    id: 'm1',
    name: '  Metal + Techno ',
    learn: false,
    lanes: [
      { id: 'l1', kind: 'flow', label: 'My Flow', weight: 1 },
      { id: 'l2', kind: 'profile', profileId: '2', label: 'Techno', weight: 2 },
    ],
  });
  const body = draftBody(d);
  assert.equal(body.name, 'Metal + Techno');
  assert.equal(body.learn, false);
  assert.deepEqual(body.lanes[0], { kind: 'flow', label: 'My Flow', id: 'l1' });
  assert.deepEqual(body.lanes[1], { kind: 'profile', label: 'Techno', id: 'l2', profileId: '2', weight: 2 });
  assert.equal(mixLine({ id: 'm1', ...body }), 'My Flow · Techno · not learned from');
});

test('private mode reads its end time and counts a mix that does not learn', () => {
  const now = new Date(2026, 0, 1, 15, 0).getTime();
  const on = { on: true, endsAt: new Date(2026, 0, 1, 21, 5).getTime(), noLearn: false };
  assert.match(privateLine(on, now), /^Private until 21:05\./);
  assert.ok(isPrivate(on, now));
  // Past its end it is off, whatever the last report said.
  assert.ok(!isPrivate(on, on.endsAt + 1));
  assert.match(privateLine({ on: false, endsAt: 0, noLearn: true }, now), /does not learn/);
  assert.match(privateLine({ on: false, endsAt: 0, noLearn: false }, now), /^Off\./);
});

test('the Spotify line follows the import', () => {
  const base = { configured: true, done: 0, total: 0, redirectUri: 'http://127.0.0.1:7655/api/spotify/callback' };
  assert.match(spotifyLine({ ...base, state: 'idle' }), /once/);
  assert.match(spotifyLine({ ...base, state: 'waiting' }), /browser/);
  assert.equal(spotifyLine({ ...base, state: 'running', done: 3, total: 10 }), 'Matching on Deezer: 3 of 10');
  assert.equal(spotifyLine({ ...base, state: 'error', error: 'spotify refused the sign-in' }), 'Spotify refused the sign-in.');
  assert.match(spotifyLine({ ...base, configured: false, state: 'idle' }), /No Spotify app/);
});
