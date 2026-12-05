import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ApiMix, ApiMixProfile, MixMode } from '../api/types.ts';
import {
  MIX_MODES,
  ModeSender,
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
  mixMode,
  playingMix,
  privateLine,
  spotifyLine,
  toggleFlow,
  toggleProfile,
  withMode,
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

test('a mix without a mode is Discover, and the mode goes through the editor', () => {
  const old: ApiMix = { id: 'm1', name: 'Me', learn: true, lanes: [{ id: 'l1', kind: 'flow', label: 'My Flow' }] };
  assert.equal(mixMode(old), 'discover');
  assert.equal(mixMode(null), 'discover');
  assert.equal(mixMode({ ...old, mode: 'comfy' }), 'comfy');
  assert.equal(emptyDraft().mode, 'discover');
  const d = draftOf({ ...old, mode: 'comfy' });
  assert.equal(d.mode, 'comfy');
  assert.equal(draftBody(d).mode, 'comfy');
  assert.equal(draftBody({ ...d, mode: 'discover' }).mode, 'discover');
  assert.equal(mixLine({ ...old, mode: 'comfy' }), 'My Flow · Comfy');
  assert.equal(mixLine(old), 'My Flow');
  assert.deepEqual(
    MIX_MODES.map((m) => m.label),
    ['Comfy', 'Discover'],
  );
});

test('the switch saves the whole mix with only its mode changed', () => {
  const mix: ApiMix = {
    id: 'm1',
    name: 'Me',
    learn: false,
    createdAt: '2026-12-01T00:00:00Z',
    lanes: [
      { id: 'l1', kind: 'flow', label: 'My Flow' },
      { id: 'l2', kind: 'seeds', label: 'Alt', artists: [{ id: '27', name: 'Daft Punk' }], weight: 2 },
    ],
  };
  const body = withMode(mix, 'comfy');
  assert.equal(body.mode, 'comfy');
  assert.equal(body.name, 'Me');
  assert.equal(body.learn, false);
  assert.deepEqual(body.lanes, [
    { id: 'l1', kind: 'flow', label: 'My Flow' },
    { id: 'l2', kind: 'seeds', label: 'Alt', artists: [{ id: '27', name: 'Daft Punk' }], weight: 2 },
  ]);
  assert.ok(!('id' in body));
});

test('the switch follows the saved mix that plays, by id only', () => {
  const a: ApiMix = { id: 'a', name: 'Me', learn: true, lanes: [] };
  const b: ApiMix = { id: 'b', name: 'Me', learn: true, lanes: [] }; // the same name
  // The queue's source names it.
  assert.equal(playingMix([a, b], 'b', null)?.id, 'b');
  // Else the engine's report on the lanes.
  assert.equal(playingMix([a, b], '', { mixId: 'a', lanes: [] })?.id, 'a');
  // Flow, an album, a deleted mix, a name: no switch.
  assert.equal(playingMix([a, b], '', null), null);
  assert.equal(playingMix([a], 'gone', null), null);
  assert.equal(playingMix([a, b], 'Me', null), null);
  assert.equal(playingMix(null, 'a'), null);
});

/** A request the test answers when it wants. */
function deferred(): { promise: Promise<unknown>; resolve: () => void; reject: (e: unknown) => void } {
  let resolve = () => {};
  let reject: (e: unknown) => void = () => {};
  const promise = new Promise<unknown>((ok, ko) => {
    resolve = () => ok(undefined);
    reject = ko;
  });
  return { promise, resolve, reject };
}

test('mode clicks go out one at a time, the latest last', async () => {
  const sent: { mode: MixMode; req: ReturnType<typeof deferred> }[] = [];
  const shown: MixMode[] = [];
  const failures: unknown[] = [];
  const s = new ModeSender(
    'discover',
    (mode) => {
      const req = deferred();
      sent.push({ mode, req });
      return req.promise;
    },
    (mode) => shown.push(mode),
    (e) => failures.push(e),
  );
  const done = s.set('comfy');
  void s.set('discover');
  void s.set('comfy');
  assert.equal(sent.length, 1, 'a second request while one is out');
  assert.deepEqual(shown, ['comfy', 'discover', 'comfy']);
  sent[0].req.resolve();
  await done;
  // The wish equals what the engine confirmed: nothing more to send.
  assert.equal(sent.length, 1);
  assert.equal(s.pending, false);

  // A failure of an older request does not undo a newer click: Discover is
  // asked for, then Comfy again while it is out; Discover fails.
  const back = s.set('discover');
  void s.set('comfy');
  sent[1].req.reject(new Error('offline'));
  await back;
  assert.equal(failures.length, 0, 'the newer click was overruled by an older failure');
  assert.equal(shown.at(-1), 'comfy');
  assert.equal(sent.length, 2, 'Comfy is what the engine has: nothing to send');

  // A failure with nothing newer asked for shows the engine's mode again.
  const last = s.set('discover');
  sent[2].req.reject(new Error('still offline'));
  await last;
  assert.equal(failures.length, 1);
  assert.equal(shown.at(-1), 'comfy');
});

test('the Spotify line follows the import', () => {
  const base = { configured: true, done: 0, total: 0, redirectUri: 'http://127.0.0.1:7655/api/spotify/callback' };
  assert.match(spotifyLine({ ...base, state: 'idle' }), /once/);
  assert.match(spotifyLine({ ...base, state: 'waiting' }), /browser/);
  assert.equal(spotifyLine({ ...base, state: 'running', done: 3, total: 10 }), 'Matching on Deezer: 3 of 10');
  assert.equal(spotifyLine({ ...base, state: 'error', error: 'spotify refused the sign-in' }), 'Spotify refused the sign-in.');
  assert.match(spotifyLine({ ...base, configured: false, state: 'idle' }), /No Spotify app/);
});
