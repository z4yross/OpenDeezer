import assert from 'node:assert/strict';
import { test } from 'node:test';
import { matchScore, normalize, podcastsFirst, topResult } from './topResult.ts';

const artist = (name: string, keptTracks?: number) => ({ name, keptTracks });
const show = (title: string) => ({ title });

const pick = (artists: { name: string; keptTracks?: number }[], podcasts: { title: string }[], query: string) => {
  const top = topResult({ artists, podcasts }, query);
  if (!top) return null;
  return top.kind === 'artist' ? `artist ${top.artist.name}` : `podcast ${top.podcast.title}`;
};

test('normalize: case, accents and punctuation do not matter', () => {
  assert.equal(normalize('  Leyendas, LEGENDARIAS! '), 'leyendas legendarias');
  assert.equal(normalize('Canción Ñandú'), 'cancion nandu');
});

test('matchScore: same, starts with, holds, nothing', () => {
  assert.equal(matchScore('Leyendas Legendarias', 'leyendas legendarias'), 3);
  assert.equal(matchScore('Leyendas Legendárias', 'LEYENDAS  legendarias'), 3);
  assert.equal(matchScore('AC/DC', 'acdc'), 3);
  assert.equal(matchScore('Leyendas Legendarias', 'leyendas'), 2);
  assert.equal(matchScore('Las Leyendas Legendarias', 'leyendas'), 1);
  assert.equal(matchScore('Leyendasx', 'leyendas'), 0);
  assert.equal(matchScore('Anything', ''), 0);
});

test('topResult: a show named as typed beats its same-named music artist (o139)', () => {
  const artists = [artist('Leyendas Legendarias')];
  const podcasts = [show('Otro podcast'), show('Leyendas Legendarias')];
  assert.equal(pick(artists, podcasts, 'leyendas legendarias'), 'podcast Leyendas Legendarias');
  assert.equal(pick(artists, podcasts, 'Leyendas Legendárias!'), 'podcast Leyendas Legendarias');
});

test('topResult: the artist keeps the card when the listener keeps their tracks', () => {
  assert.equal(pick([artist('Leyendas Legendarias', 3)], [show('Leyendas Legendarias')], 'leyendas legendarias'), 'artist Leyendas Legendarias');
});

test('topResult: an exact artist beats a show that only starts with the query', () => {
  assert.equal(pick([artist('Queen')], [show('Queen Stories')], 'queen'), 'artist Queen');
});

test('topResult: a show that starts with the query beats an artist that does not match', () => {
  assert.equal(pick([artist('Somebody Else')], [show('Leyendas Legendarias')], 'leyendas'), 'podcast Leyendas Legendarias');
});

test('topResult: starts-with ties go to the artist', () => {
  assert.equal(pick([artist('Leyendas Legendarias')], [show('Leyendas Legendarias')], 'leyendas'), 'artist Leyendas Legendarias');
});

test('topResult: a show that only holds the query never takes the card', () => {
  assert.equal(pick([artist('Somebody')], [show('The Leyendas Hour')], 'leyendas'), 'artist Somebody');
  assert.equal(pick([], [show('The Leyendas Hour')], 'leyendas'), null);
});

test('topResult: with no artist, an exact show is the card', () => {
  assert.equal(pick([], [show('Leyendas Legendarias')], 'leyendas legendarias'), 'podcast Leyendas Legendarias');
});

test('topResult: tracks are not considered, a track named as typed changes nothing', () => {
  const found = { artists: [artist('Leyendas Legendarias')], podcasts: [show('Leyendas Legendarias')], tracks: [{ title: 'leyendas legendarias' }] };
  const top = topResult(found, 'leyendas legendarias');
  assert.equal(top?.kind, 'podcast');
  assert.equal(pick([artist('Coldplay')], [], 'yellow'), 'artist Coldplay');
});

test('podcastsFirst: only a strong podcast match moves the section up', () => {
  assert.equal(podcastsFirst([show('Leyendas Legendarias')], 'leyendas legendarias'), true);
  assert.equal(podcastsFirst([show('Leyendas Legendarias')], 'leyendas'), true);
  assert.equal(podcastsFirst([show('The Leyendas Hour')], 'leyendas'), false);
  assert.equal(podcastsFirst([], 'leyendas'), false);
});
