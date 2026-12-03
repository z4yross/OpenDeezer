/** The "Not for me" list as plain data. Runs on Node's own test runner (`pnpm test`). */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  activeSummary,
  addedNotice,
  blocks,
  countLine,
  countOf,
  entriesOf,
  findEntry,
  genreChoices,
  isBlocked,
  newestFirst,
  withAllEnabled,
  withEnabled,
  withEntry,
  withoutEntry,
} from './blocklist.ts';
import type { BlockEntry } from './blocklist.ts';

const AT = '2026-12-02T10:00:00Z';
const list = (): BlockEntry[] => [
  { kind: 'genre', id: '116', name: 'Rap/Hip Hop', enabled: true, addedAt: AT },
  { kind: 'genre', id: '152', name: 'Rock', enabled: false, addedAt: AT },
  { kind: 'artist', id: '27', name: 'Daft Punk', enabled: true, addedAt: AT },
  { kind: 'track', id: '9', name: 'One', enabled: true, addedAt: AT },
];

test('adding appends an entry in force; the id stands in for a missing name', () => {
  const next = withEntry(list(), 'artist', '5', '  New One ', AT);
  assert.equal(next.length, 5);
  assert.deepEqual(next[4], { kind: 'artist', id: '5', name: 'New One', enabled: true, addedAt: AT });
  assert.equal(withEntry([], 'track', '77', ' ', AT)[0].name, '77');
});

test('adding what is already listed switches it back on and keeps its date', () => {
  const next = withEntry(list(), 'genre', '152', '', 'later');
  assert.equal(next.length, 4);
  assert.deepEqual(next[1], { kind: 'genre', id: '152', name: 'Rock', enabled: true, addedAt: AT });
  assert.equal(withEntry(list(), 'genre', '152', 'Rock & Roll', 'later')[1].name, 'Rock & Roll');
});

test('an id only counts within its kind', () => {
  const entries = withEntry(list(), 'track', '27', 'Same id, a song', AT);
  assert.equal(entries.length, 5);
  assert.equal(withoutEntry(entries, 'artist', '27').length, 4);
  assert.equal(isBlocked(withEnabled(entries, 'artist', '27', false), 'track', '27'), true);
  assert.equal(isBlocked(withEnabled(entries, 'artist', '27', false), 'artist', '27'), false);
});

test('switching one entry, a kind, or everything', () => {
  assert.equal(countOf(withEnabled(list(), 'genre', '116', false), 'genre').on, 0);
  const genresOn = withAllEnabled(list(), 'genre', true);
  assert.deepEqual(countOf(genresOn, 'genre'), { on: 2, total: 2 });
  assert.deepEqual(countOf(genresOn, 'artist'), { on: 1, total: 1 });
  const allOff = withAllEnabled(list(), '', false);
  assert.equal(allOff.length, 4, 'nothing is lost by switching off');
  assert.equal(allOff.some((e) => e.enabled), false);
});

test('a track is blocked by its id, any credited artist, or a genre of its album; switched-off entries do not count', () => {
  const entries = list();
  const facts = (id: string, artistIds: string[], genreIds: string[]) => ({ id, artistIds, genreIds });
  assert.equal(blocks(entries, facts('9', [], [])), true);
  assert.equal(blocks(entries, facts('1', ['3', '27'], [])), true, 'a featured artist counts');
  assert.equal(blocks(entries, facts('1', ['3'], ['85', '116'])), true);
  assert.equal(blocks(entries, facts('1', ['3'], ['152'])), false, 'Rock is switched off');
  assert.equal(blocks(entries, facts('27', ['3'], [])), false, 'a track id is not an artist id');
  assert.equal(blocks([], facts('9', ['27'], ['116'])), false);
});

test('groups are listed by name, the ones in force first when asked', () => {
  const entries = withEntry(list(), 'genre', '7', 'Ambient', AT);
  assert.deepEqual(entriesOf(entries, 'genre').map((e) => e.name), ['Ambient', 'Rap/Hip Hop', 'Rock']);
  assert.deepEqual(entriesOf(entries, 'genre', true).map((e) => e.name), ['Ambient', 'Rap/Hip Hop', 'Rock']);
  const rockFirst = withEnabled(withEnabled(entries, 'genre', '7', false), 'genre', '152', true);
  assert.deepEqual(entriesOf(rockFirst, 'genre', true).map((e) => e.name), ['Rap/Hip Hop', 'Rock', 'Ambient']);
});

test('counts and summaries read as words', () => {
  assert.equal(countLine('genre', countOf(list(), 'genre')), '1 of 2 genres');
  assert.equal(countLine('artist', countOf(list(), 'artist')), '1 artist');
  assert.equal(countLine('track', { on: 0, total: 0 }), '0 songs');
  assert.equal(activeSummary(list()), '1 genre, 1 artist and 1 song');
  assert.equal(activeSummary(list().filter((e) => e.kind !== 'genre')), '1 artist and 1 song');
  assert.equal(activeSummary(withAllEnabled(list(), '', false)), '');
  assert.equal(activeSummary([]), '');
});

test('the notice says what happened, and does not promise a skip that did not happen', () => {
  assert.equal(
    addedNotice('artist', 'Daft Punk', { skipped: true, removed: 3 }, true),
    'No more Daft Punk in Flow and mixes. Skipped. 3 songs taken out of the queue.',
  );
  assert.equal(addedNotice('genre', 'Rock', { skipped: false, removed: 0 }, true), 'No more Rock in Flow and mixes.');
  assert.equal(addedNotice('track', 'One', { skipped: true, removed: 0 }, true), '"One" will not come up again.');
  // An album the listener picked keeps playing: the notice says so instead of implying a skip.
  assert.match(addedNotice('artist', 'Daft Punk', { skipped: false, removed: 0 }, false), /What you picked keeps playing/);
  assert.match(addedNotice('track', 'One', { skipped: false, removed: 0 }, false), /keeps playing here/);
});

test('artwork is kept with an entry: given art replaces, missing art is kept', () => {
  const art = { subtitle: ' Metallica ', image: 'https://cdn-images.dzcdn.net/a.jpg' };
  const added = withEntry([], 'track', '9', 'One', AT, art);
  assert.deepEqual(added[0], { kind: 'track', id: '9', name: 'One', enabled: true, addedAt: AT, subtitle: 'Metallica', image: art.image });
  const again = withEntry(withEnabled(added, 'track', '9', false), 'track', '9', '', 'later');
  assert.equal(again[0].image, art.image);
  assert.equal(again[0].subtitle, 'Metallica');
  assert.equal(again[0].enabled, true);
  assert.equal(withEntry(added, 'track', '9', '', AT, { image: 'c2' })[0].image, 'c2');
  assert.equal(findEntry(added, 'track', '9')?.name, 'One');
  assert.equal(findEntry(added, 'artist', '9'), undefined);
});

test('the newest entries come first', () => {
  const entries = [...list(), { kind: 'artist' as const, id: '5', name: 'Late', enabled: false, addedAt: '2026-12-03T10:00:00Z' }];
  assert.deepEqual(
    newestFirst(entries, ['artist', 'track']).map((e) => e.id),
    ['5', '27', '9'],
  );
});

test('genre choices: Deezer genres plus the listed ones it does not name, lit when in force', () => {
  const genres = [
    { id: '116', name: 'Rap/Hip Hop', image: 'r' },
    { id: '152', name: 'Rock', image: 'k' },
    { id: '132', name: 'Pop', image: 'p' },
  ];
  const entries = [...list(), { kind: 'genre' as const, id: '464', name: 'Trap', enabled: true, addedAt: AT, image: 't' }];
  const choices = genreChoices(genres, entries);
  assert.deepEqual(
    choices.map((g) => [g.id, g.on]),
    [
      ['464', true],
      ['116', true],
      ['152', false],
      ['132', false],
    ],
  );
  assert.equal(choices[0].image, 't');
  assert.deepEqual(genreChoices([], []), []);
});
