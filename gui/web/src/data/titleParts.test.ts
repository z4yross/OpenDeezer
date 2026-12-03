/** Tests for cutting a title into its large part, featured artists and version notes. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { notesLine, titleParts, versionLine, withNotes } from './titleParts.ts';

const parts = (main: string, feat = '', version: string[] = []) => ({ main, feat, version });

test('a plain title is left whole', () => {
  assert.deepEqual(titleParts('Night Drive'), parts('Night Drive'));
  assert.deepEqual(titleParts('  Low   Water '), parts('Low Water'));
  assert.deepEqual(titleParts(''), parts(''));
});

test('a featuring credit in brackets moves to feat', () => {
  assert.deepEqual(
    titleParts('Rainbow in the Dark (feat. Jason Christopher, Christian Martucci, Roy Mayorga, Satchel)'),
    parts('Rainbow in the Dark', 'Jason Christopher, Christian Martucci, Roy Mayorga, Satchel'),
  );
  assert.deepEqual(titleParts('Song [feat. A & B]'), parts('Song', 'A & B'));
  assert.deepEqual(titleParts('Song (ft. A)'), parts('Song', 'A'));
  assert.deepEqual(titleParts('Song (Featuring A)'), parts('Song', 'A'));
  assert.deepEqual(titleParts('Song (FEAT. A)'), parts('Song', 'A'));
  assert.deepEqual(titleParts('Song (feat.A)'), parts('Song', 'A'));
});

test('feat without its dot is a word of the name', () => {
  assert.deepEqual(titleParts('Song (Feat of Clay)'), parts('Song (Feat of Clay)'));
  assert.deepEqual(titleParts('Song (ft Lauderdale)'), parts('Song (ft Lauderdale)'));
  assert.deepEqual(titleParts('Song (Featuring)'), parts('Song (Featuring)'));
});

test('everyday words in a note keep it part of the name', () => {
  assert.deepEqual(titleParts('Song (Live Forever)'), parts('Song (Live Forever)'));
  assert.deepEqual(titleParts('Hold On (Edit Your Life)'), parts('Hold On (Edit Your Life)'));
  assert.deepEqual(titleParts('Come Back (Come Clean)'), parts('Come Back (Come Clean)'));
  assert.deepEqual(titleParts('Song (Single Ladies)'), parts('Song (Single Ladies)'));
  assert.deepEqual(titleParts('Song (From Me to You)'), parts('Song (From Me to You)'));
  assert.deepEqual(titleParts('Song (Mixé)'), parts('Song (Mixé)'));
  assert.deepEqual(titleParts('Song (Mixed Feelings)'), parts('Song (Mixed Feelings)'));
  assert.deepEqual(titleParts('Song (Take Me Home)'), parts('Song (Take Me Home)'));
  assert.deepEqual(titleParts('Song - Live Forever'), parts('Song - Live Forever'));
  assert.deepEqual(titleParts('Song (Démo d’amour)'), parts('Song (Démo d’amour)'));
});

test('everyday words that read as a version are cut', () => {
  assert.deepEqual(titleParts('Song (Live at Wembley 1986)'), parts('Song', '', ['Live at Wembley 1986']));
  assert.deepEqual(titleParts('Song (Live 1986)'), parts('Song', '', ['Live 1986']));
  assert.deepEqual(titleParts('Song (Clean Version)'), parts('Song', '', ['Clean Version']));
  assert.deepEqual(titleParts('Song (Clean)'), parts('Song', '', ['Clean']));
  assert.deepEqual(titleParts('Song (Edit)'), parts('Song', '', ['Edit']));
  assert.deepEqual(titleParts('Song (Single Edit)'), parts('Song', '', ['Single Edit']));
  assert.deepEqual(titleParts('Song (Extended Mix)'), parts('Song', '', ['Extended Mix']));
  assert.deepEqual(titleParts('Song (BBC Session)'), parts('Song', '', ['BBC Session']));
  assert.deepEqual(titleParts('Song (Take 2)'), parts('Song', '', ['Take 2']));
  assert.deepEqual(
    titleParts('Song (From the Motion Picture "Night Bus")'),
    parts('Song', '', ['From the Motion Picture "Night Bus"']),
  );
  assert.deepEqual(titleParts('Song - Live'), parts('Song', '', ['Live']));
  assert.deepEqual(titleParts('Song (Démo)'), parts('Song (Démo)'));
  assert.deepEqual(titleParts('Song (Remixé)'), parts('Song (Remixé)'));
});

test('a featuring credit without brackets moves to feat', () => {
  assert.deepEqual(titleParts('Song ft. A, B'), parts('Song', 'A, B'));
  assert.deepEqual(titleParts('Song feat. A'), parts('Song', 'A'));
  assert.deepEqual(titleParts('Song featuring A'), parts('Song', 'A'));
  assert.deepEqual(titleParts('Song - feat. A'), parts('Song', 'A'));
});

test('version notes at the end move to version, in order', () => {
  assert.deepEqual(titleParts('Night People - Remastered 2011'), parts('Night People', '', ['Remastered 2011']));
  assert.deepEqual(titleParts('Holy Diver (Live)'), parts('Holy Diver', '', ['Live']));
  assert.deepEqual(titleParts('Song (Radio Edit)'), parts('Song', '', ['Radio Edit']));
  assert.deepEqual(titleParts('Song (2011 Remaster) [Live at Wembley]'), parts('Song', '', ['2011 Remaster', 'Live at Wembley']));
  assert.deepEqual(titleParts('Song (Live) - Remastered 2011'), parts('Song', '', ['Live', 'Remastered 2011']));
  assert.deepEqual(titleParts('Song – Single Version'), parts('Song', '', ['Single Version']));
  assert.deepEqual(titleParts('Song (From "The Film")'), parts('Song', '', ['From "The Film"']));
});

test('several groups: credits and versions together', () => {
  assert.deepEqual(titleParts('Song (feat. A) [Remix]'), parts('Song', 'A', ['Remix']));
  assert.deepEqual(titleParts('Song (Remix) (feat. A)'), parts('Song', 'A', ['Remix']));
  assert.deepEqual(titleParts('Song ft. A (Live)'), parts('Song', 'A', ['Live']));
  assert.deepEqual(titleParts('Song (feat. A) (feat. B)'), parts('Song', 'A, B'));
});

test('nested brackets stay with their group', () => {
  assert.deepEqual(titleParts('Song (feat. A (of The B))'), parts('Song', 'A (of The B)'));
  assert.deepEqual(titleParts('Song (Live (Remastered))'), parts('Song', '', ['Live (Remastered)']));
  assert.deepEqual(titleParts('Song (Part 2 (Reprise))'), parts('Song', '', ['Part 2 (Reprise)']));
});

test('brackets that are part of the name are kept', () => {
  assert.deepEqual(titleParts("(I Can't Get No) Satisfaction"), parts("(I Can't Get No) Satisfaction"));
  assert.deepEqual(titleParts("Satisfaction (I Can't Get No)"), parts("Satisfaction (I Can't Get No)"));
  assert.deepEqual(titleParts('Song (Part 2)'), parts('Song (Part 2)'));
  assert.deepEqual(titleParts('Hey - You'), parts('Hey - You'));
  assert.deepEqual(titleParts('Little Feat Blues'), parts('Little Feat Blues'));
  assert.deepEqual(titleParts('Defeat. Again'), parts('Defeat. Again'));
  assert.deepEqual(titleParts('Live and Let Die'), parts('Live and Let Die'));
  assert.deepEqual(titleParts('Late-Night Live'), parts('Late-Night Live'));
});

test('a title that is only brackets is left whole', () => {
  assert.deepEqual(titleParts('(Untitled)'), parts('(Untitled)'));
  assert.deepEqual(titleParts('[feat. A]'), parts('[feat. A]'));
  assert.deepEqual(titleParts('(Live)'), parts('(Live)'));
  assert.deepEqual(titleParts('(Intro) (Live)'), parts('(Intro)', '', ['Live']));
  assert.deepEqual(titleParts('- Live'), parts('- Live'));
});

test('unbalanced brackets are not cut', () => {
  assert.deepEqual(titleParts('Song (feat. A'), parts('Song (feat. A'));
  assert.deepEqual(titleParts('Song feat. A)'), parts('Song', 'A)'));
  assert.deepEqual(titleParts('Song (with - Live'), parts('Song (with - Live'));
  assert.deepEqual(titleParts('Song (x ft. A'), parts('Song (x ft. A'));
});

test('non-Latin titles and full-width brackets', () => {
  assert.deepEqual(titleParts('夜に駆ける (feat. ikura)'), parts('夜に駆ける', 'ikura'));
  assert.deepEqual(titleParts('アイドル（feat. 星野）'), parts('アイドル', '星野'));
  assert.deepEqual(titleParts('Песня (Live)'), parts('Песня', '', ['Live']));
  assert.deepEqual(titleParts('사랑【Remix】'), parts('사랑', '', ['Remix']));
  assert.deepEqual(titleParts('Canción (En Vivo)'), parts('Canción', '', ['En Vivo']));
  assert.deepEqual(titleParts('(사랑)'), parts('(사랑)'));
});

test('the lines built from the parts', () => {
  const p = titleParts('Rainbow in the Dark (feat. Jason Christopher, Roy Mayorga) (Live)');
  assert.equal(withNotes('Ronnie James Dio', p), 'Ronnie James Dio · Live · feat. Jason Christopher, Roy Mayorga');
  assert.equal(withNotes('', p), 'Live · feat. Jason Christopher, Roy Mayorga');
  assert.equal(withNotes('Dio', titleParts('Holy Diver')), 'Dio');
  assert.equal(withNotes('Dio', titleParts('Holy Diver (feat. A)')), 'Dio · feat. A');
  assert.equal(notesLine(p), 'Live · feat. Jason Christopher, Roy Mayorga');
  assert.equal(notesLine(titleParts('Song')), '');
  assert.equal(versionLine(titleParts('Song (Live) - Remastered 2011')), 'Live · Remastered 2011');
  assert.equal(versionLine(titleParts('Song')), '');
});
