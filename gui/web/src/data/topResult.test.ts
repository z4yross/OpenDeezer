import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ARTIST_FANS_TO_KEEP, matchScore, normalize, podcastsFirst, topResult } from './topResult.ts';

// Shaped like the live data: `fans` comes from the engine's `nbFans` (see toArtist and toShow).
type A = { name: string; fans?: number };
type P = { title: string; fans?: number };
const artist = (name: string, fans?: number): A => ({ name, fans });
const show = (title: string, fans?: number): P => ({ title, fans });

const pick = (artists: A[], podcasts: P[], query: string) => {
  const top = topResult({ artists, podcasts }, query);
  if (!top) return null;
  return top.kind === 'artist' ? `artist ${top.artist.name}` : `podcast ${top.podcast.title}`;
};

test('normalize: case, Latin accents and punctuation do not matter', () => {
  assert.equal(normalize('  Leyendas, LEGENDARIAS! '), 'leyendas legendarias');
  assert.equal(normalize('Canción Ñandú'), 'cancion nandu');
});

test('normalize: apostrophes are dropped, not turned into spaces', () => {
  assert.equal(normalize("Don't Stop"), 'dont stop');
  assert.equal(normalize('Don’t Stop'), 'dont stop');
  assert.equal(matchScore("Don't Stop Me Now", 'dont stop'), 2);
});

test('normalize: marks outside Latin stay (kana voicing, Indic vowel signs)', () => {
  assert.equal(normalize('がっこう'), 'がっこう');
  assert.notEqual(normalize('が'), normalize('か'));
  assert.equal(normalize('हिंदी'), 'हिंदी');
});

test('matchScore: same, starts with, holds, nothing', () => {
  assert.equal(matchScore('Leyendas Legendarias', 'leyendas legendarias'), 3);
  assert.equal(matchScore('Leyendas Legendárias', 'LEYENDAS  legendarias'), 3);
  assert.equal(matchScore('AC/DC', 'acdc'), 3);
  assert.equal(matchScore('Leyendas Legendarias', 'leyendas'), 2);
  assert.equal(matchScore('Somos Leyendas Legendarias', 'leyendas'), 1);
  assert.equal(matchScore('Leyendasx', 'leyendas'), 0);
  assert.equal(matchScore('Anything', ''), 0);
});

test('topResult: o139, the show with more fans beats its same-named music artist', () => {
  // Live figures: the artist has 2,323 fans, the show 26,630.
  const artists = [artist('Leyendas Legendarias', 2323)];
  const podcasts = [show('Otro podcast', 900_000), show('Leyendas Legendarias', 26630)];
  assert.equal(pick(artists, podcasts, 'leyendas legendarias'), 'podcast Leyendas Legendarias');
  assert.equal(pick(artists, podcasts, 'Leyendas Legendárias!'), 'podcast Leyendas Legendarias');
});

test('topResult: on an exact tie the artist with more fans keeps the card', () => {
  assert.equal(pick([artist('Queen', 12_000_000)], [show('Queen', 400)], 'queen'), 'artist Queen');
  assert.equal(pick([artist('Queen', 500)], [show('Queen', 500)], 'queen'), 'podcast Queen');
});

test('topResult: on an exact tie with no show fan count, artist fans decide', () => {
  assert.equal(pick([artist('Queen', ARTIST_FANS_TO_KEEP)], [show('Queen')], 'queen'), 'artist Queen');
  assert.equal(pick([artist('Leyendas Legendarias', 2323)], [show('Leyendas Legendarias')], 'leyendas legendarias'), 'podcast Leyendas Legendarias');
  assert.equal(pick([artist('Leyendas Legendarias')], [show('Leyendas Legendarias')], 'leyendas legendarias'), 'podcast Leyendas Legendarias');
});

test('topResult: an exact artist further down the list takes part in the tie', () => {
  const artists = [artist('Queen Tribute Band', 50), artist('Freddie', 10), artist('Queen', 12_000_000)];
  assert.equal(pick(artists, [show('Queen', 400)], 'queen'), 'artist Queen');
  // Without a show in the running the exact one still gets the card.
  assert.equal(pick(artists, [], 'queen'), 'artist Queen');
  // Past the first five it is not looked for.
  const far = [artist('A'), artist('B'), artist('C'), artist('D'), artist('E'), artist('Queen', 12_000_000)];
  assert.equal(pick(far, [show('Queen', 400)], 'queen'), 'podcast Queen');
});

test('topResult: an exact artist beats a show that only starts with the query', () => {
  assert.equal(pick([artist('Queen', 10)], [show('Queen Stories', 1_000_000)], 'queen'), 'artist Queen');
});

test('topResult: a show that starts with the query beats an artist that does not match', () => {
  assert.equal(pick([artist('Somebody Else')], [show('Leyendas Legendarias')], 'leyendas'), 'podcast Leyendas Legendarias');
});

test('topResult: starts-with ties go to the artist', () => {
  assert.equal(pick([artist('Leyendas Legendarias')], [show('Leyendas Legendarias', 99_999)], 'leyendas'), 'artist Leyendas Legendarias');
});

test('topResult: a show that only holds the query never takes the card', () => {
  assert.equal(pick([artist('Somebody')], [show('Noche de Leyendas')], 'leyendas'), 'artist Somebody');
  assert.equal(pick([], [show('Noche de Leyendas')], 'leyendas'), null);
});

test('topResult: with no artist, an exact show is the card', () => {
  assert.equal(pick([], [show('Leyendas Legendarias')], 'leyendas legendarias'), 'podcast Leyendas Legendarias');
});

test('topResult: tracks are not considered, a track named as typed changes nothing', () => {
  const found = { artists: [artist('Leyendas Legendarias', 2323)], podcasts: [show('Leyendas Legendarias', 26630)], tracks: [{ title: 'leyendas legendarias' }] };
  assert.equal(topResult(found, 'leyendas legendarias')?.kind, 'podcast');
  assert.equal(pick([artist('Coldplay')], [], 'yellow'), 'artist Coldplay');
});

test('podcastsFirst: only a strong podcast match moves the section up', () => {
  assert.equal(podcastsFirst([show('Leyendas Legendarias')], 'leyendas legendarias'), true);
  assert.equal(podcastsFirst([show('Leyendas Legendarias')], 'leyendas'), true);
  assert.equal(podcastsFirst([show('Noche de Leyendas')], 'leyendas'), false);
  assert.equal(podcastsFirst([], 'leyendas'), false);
});

test('topResult: a later artist only takes over from the first when named exactly as typed', () => {
  assert.equal(pick([artist('The Beatles', 5_000_000), artist('Beatles Tribute Band', 300)], [], 'beatles'), 'artist The Beatles');
  assert.equal(pick([artist('The Weeknd', 9_000_000), artist('Weeknd Karaoke', 50)], [], 'weeknd'), 'artist The Weeknd');
  assert.equal(pick([artist('Nirvana Tribute', 10), artist('Nirvana', 4_000_000)], [], 'nirvana'), 'artist Nirvana');
});

test('topResult: a show that only starts with the query needs more fans than an artist that holds it', () => {
  assert.equal(pick([artist('Fab Beatles Band', 5_000_000)], [show('Beatles Talk', 20)], 'beatles'), 'artist Fab Beatles Band');
  assert.equal(pick([artist('Fab Beatles Band', 500)], [show('Beatles Talk', 20_000)], 'beatles'), 'podcast Beatles Talk');
  assert.equal(pick([artist('Unrelated', 5_000_000)], [show('Beatles Talk', 20)], 'beatles'), 'podcast Beatles Talk');
});

test('matchScore: a leading article counts on neither side', () => {
  assert.equal(matchScore('The Wild Project', 'wild project'), 3);
  assert.equal(matchScore('Wild Project', 'the wild project'), 3);
  assert.equal(matchScore('La Cotorrisa', 'cotorrisa'), 3);
  assert.equal(matchScore('The Joe Rogan Experience', 'joe rogan'), 2);
  assert.equal(matchScore('Las Leyendas Legendarias', 'leyendas'), 2);
  // An article in the middle is a word like any other, and a name that is only an article stays.
  assert.equal(matchScore('Radio La Cotorrisa', 'cotorrisa'), 1);
  assert.equal(matchScore('The The', 'the the'), 3);
  assert.equal(matchScore('La', 'la'), 3);
  assert.equal(matchScore('Lala Land', 'la'), 0);
});

test('topResult: t137, a show typed without its article still takes the card and moves podcasts up', () => {
  // "cotorrisa": the music page (1,304 fans) used to keep the card and bury the show (24,777 fans).
  assert.equal(pick([artist('La Cotorrisa', 1304)], [show('La Cotorrisa', 24_777)], 'cotorrisa'), 'podcast La Cotorrisa');
  assert.equal(pick([artist('WilD Project', 688)], [show('The Wild Project', 8969)], 'wild project'), 'podcast The Wild Project');
  assert.equal(podcastsFirst([show('The Wild Project')], 'wild project'), true);
  assert.equal(podcastsFirst([show('The Joe Rogan Experience')], 'joe rogan'), true);
  // An artist named with an article is still exact, so a small show does not take a big act's card.
  assert.equal(pick([artist('The Beatles', 5_000_000)], [show('Beatles Talk', 20_000)], 'beatles'), 'artist The Beatles');
});

test('topResult: of two shows with the same name, the one with more fans is the card', () => {
  assert.equal(pick([artist('La Cotorrisa', 1304)], [show('La Cotorrisa', 5095), show('La Cotorrisa', 24_777)], 'la cotorrisa'), 'podcast La Cotorrisa');
  const shows = [show('La Cotorrisa', 5095), show('La Cotorrisa', 24_777)];
  const top = topResult({ artists: [], podcasts: shows }, 'la cotorrisa');
  assert.equal(top?.kind === 'podcast' && top.podcast, shows[1]);
  // A better match still wins over more fans.
  const mixed = [show('La Cotorrisa Extra', 90_000), show('La Cotorrisa', 10)];
  const exact = topResult({ artists: [], podcasts: mixed }, 'la cotorrisa');
  assert.equal(exact?.kind === 'podcast' && exact.podcast, mixed[1]);
});

test('matchScore: a query that is only an article is matched as typed', () => {
  assert.equal(matchScore('La Oreja de Van Gogh', 'la'), 2);
  assert.equal(matchScore('Los Bunkers', 'los'), 2);
  assert.equal(matchScore('The The', 'the'), 2);
  assert.equal(matchScore('The', 'the'), 3);
  assert.equal(matchScore('The The', 'the the'), 3);
});

test('topResult: an article as the query does not hand the card to a small show', () => {
  // The artist still starts with "la", so the tie on "starts with" stays with the artist.
  assert.equal(pick([artist('La Oreja de Van Gogh', 3_000_000)], [show('La La Land Podcast', 12)], 'la'), 'artist La Oreja de Van Gogh');
  // "The The" is not named exactly "the": it does not replace the first artist.
  assert.equal(pick([artist('The Beatles', 5_000_000), artist('The The', 90_000)], [], 'the'), 'artist The Beatles');
});
