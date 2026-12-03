/** The versions preferences as plain data. Runs on Node's own test runner (`pnpm test`). */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { changeNotice, coversKnowable, entryLine, labelText, newestVersions, noCoversLine, relationTag, versionsBadge, versionsLead, withVersion } from './versions.ts';
import type { TrackVersions, VersionEntry, VersionTrack } from './versions.ts';

const track = (over: Partial<VersionTrack> = {}): VersionTrack => ({
  id: '2',
  title: 'Hallelujah',
  artistId: '20',
  artist: 'Jeff Buckley',
  album: 'Grace',
  image: '',
  durationMs: 413000,
  version: '',
  label: '',
  composers: ['Leonard Cohen'],
  composersKnown: true,
  relation: '',
  original: false,
  ...over,
});

const entry = (over: Partial<VersionEntry> = {}): VersionEntry => ({
  id: 'e1',
  songKey: 'hallelujah',
  title: 'Hallelujah',
  mode: 'prefer',
  preferId: '1',
  composers: ['leonard cohen'],
  enabled: true,
  addedAt: '2026-12-01T10:00:00Z',
  subtitle: 'Leonard Cohen',
  ...over,
});

const report = (over: Partial<TrackVersions> = {}): TrackVersions => ({
  track: track(),
  songKey: 'hallelujah',
  generic: false,
  likely: '',
  original: null,
  rule: null,
  candidates: null,
  ...over,
});

test('labelText strips the brackets', () => {
  assert.equal(labelText('(Live)'), 'Live');
  assert.equal(labelText('[Remastered 2011]'), 'Remastered 2011');
  assert.equal(labelText(' - Radio Edit'), 'Radio Edit');
  assert.equal(labelText(''), '');
});

test('the Versions control is prominent only for a detected version or a preference', () => {
  assert.equal(versionsBadge(undefined), '');
  assert.equal(versionsBadge(report()), '');
  assert.equal(versionsBadge(report({ likely: 'cover' })), 'Cover');
  assert.equal(versionsBadge(report({ likely: 'version', track: track({ version: '(Live)' }) })), 'Live');
  assert.equal(versionsBadge(report({ likely: 'version' })), 'Other version');
  assert.equal(versionsBadge(report({ rule: entry() })), 'Preferred version');
  assert.equal(versionsBadge(report({ rule: entry({ mode: 'noCovers' }) })), 'No covers');
  // A preference switched off says nothing on its own.
  assert.equal(versionsBadge(report({ rule: entry({ enabled: false }) })), '');
});

test('the lead line', () => {
  assert.equal(versionsLead(report({ likely: 'cover', original: track({ artist: 'Leonard Cohen' }) })), 'A cover. Leonard Cohen wrote and recorded it first.');
  assert.equal(versionsLead(report({ likely: 'version', track: track({ version: '(Live)' }) })), 'Live version by Jeff Buckley.');
  assert.match(versionsLead(report({ generic: true })), /not looked for/);
  assert.equal(versionsLead(report()), 'Jeff Buckley’s recording.');
});

test('covers are knowable only with songwriters', () => {
  assert.equal(coversKnowable(report()), true);
  assert.equal(coversKnowable(report({ track: track({ composers: [], composersKnown: true }) })), false);
  assert.equal(coversKnowable(report({ track: track({ composers: [], composersKnown: false }) })), false);
});

test('entry lines, tags and notices', () => {
  assert.equal(entryLine(entry()), 'Prefers Leonard Cohen');
  assert.equal(entryLine(entry({ mode: 'noCovers', subtitle: 'Leonard Cohen' })), 'No covers · keeps Leonard Cohen');
  assert.equal(relationTag(track({ original: true, relation: 'cover' })), 'Original');
  assert.equal(relationTag(track({ relation: 'version' })), 'Version');
  assert.equal(relationTag(track()), 'Same title');
  assert.equal(changeNotice('prefer', 'Hurt', { swapped: 1, removed: 0 }), 'Flow and mixes will play this version of Hurt. 1 upcoming track was changed.');
  assert.equal(changeNotice('noCovers', 'Hurt', { swapped: 0, removed: 0 }), 'No covers of Hurt in Flow and mixes.');
  assert.equal(changeNotice('any', 'Hurt', { swapped: 0, removed: 0 }), 'Any version of Hurt plays again.');
  assert.equal(
    changeNotice('noCovers', 'Hallelujah', { swapped: 0, removed: 1 }, 'Leonard Cohen'),
    'No covers of Hallelujah in Flow and mixes. Now playing Leonard Cohen’s recording. 1 upcoming track was changed.',
  );
  assert.equal(changeNotice('prefer', 'Hurt', { swapped: 0, removed: 0 }, 'Nine Inch Nails'), 'Flow and mixes will play this version of Hurt. Now playing Nine Inch Nails’s recording.');
});

test('no covers says what happens to a playing cover', () => {
  const original = track({ id: '1', artistId: '10', artist: 'Leonard Cohen', original: true });
  assert.equal(noCoversLine({ likely: 'cover', original }, 'Jeff Buckley'), 'Switches to Leonard Cohen’s recording now, and keeps covers out.');
  assert.equal(noCoversLine({ likely: 'cover', original: null }, 'Jeff Buckley'), 'Keeps Jeff Buckley and the songwriters’ own recordings.');
  assert.equal(noCoversLine({ likely: '', original: null }, 'Leonard Cohen'), 'Keeps Leonard Cohen and the songwriters’ own recordings.');
});

test('one entry per song, newest first', () => {
  const a = entry();
  const b = entry({ id: 'e2', songKey: 'hurt', title: 'Hurt', addedAt: '2026-12-02T10:00:00Z' });
  const list = withVersion([a], b);
  assert.deepEqual(newestVersions(list).map((e) => e.id), ['e2', 'e1']);
  const replaced = withVersion(list, entry({ id: 'new', mode: 'noCovers', addedAt: '2026-12-03T00:00:00Z' }));
  assert.equal(replaced.length, 2);
  assert.equal(replaced[0].id, 'e1');
  assert.equal(replaced[0].mode, 'noCovers');
  assert.equal(replaced[0].addedAt, a.addedAt);
});
