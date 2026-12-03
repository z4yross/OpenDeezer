import assert from 'node:assert/strict';
import { test } from 'node:test';
import { aboutLine, webBuild } from './build.ts';

test('the About line names the app build when there is one', () => {
  assert.equal(aboutLine('3.1.4', 'Android 3.1.4-web.8 · 1a2b3c4'), 'Engine version 3.1.4, app build Android 3.1.4-web.8 · 1a2b3c4.');
  assert.equal(aboutLine('3.1.4', ''), 'Engine version 3.1.4.');
});

test('outside a Vite build the app build is unknown', () => {
  assert.equal(webBuild, '');
});
