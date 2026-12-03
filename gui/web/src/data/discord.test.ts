import assert from 'node:assert/strict';
import { test } from 'node:test';
import { discordLine, discordSwitchable } from './discord.ts';

test('discordLine hints at the missing app id before anything else', () => {
  const line = discordLine({ state: 'ready', status: { enabled: true, configured: false } });
  assert.match(line, /No Discord app id/);
  assert.match(line, /discord-app-id\.txt/);
  // The hint wins over the switch: off and unconfigured still says why nothing shows.
  assert.equal(discordLine({ state: 'ready', status: { enabled: false, configured: false } }), line);
});

test('discordLine follows the switch once an app id is known', () => {
  assert.match(discordLine({ state: 'ready', status: { enabled: true, configured: true } }), /profile shows what you play/);
  assert.match(discordLine({ state: 'ready', status: { enabled: false, configured: true } }), /^Off\./);
});

test('discordLine shows loading and errors as they are, and the switch waits for an answer', () => {
  assert.equal(discordLine({ state: 'loading' }), 'Checking Discord');
  assert.equal(discordLine({ state: 'error', error: 'The engine is not answering.' }), 'The engine is not answering.');
  assert.equal(discordSwitchable({ state: 'loading' }), false);
  assert.equal(discordSwitchable({ state: 'error', error: 'x' }), false);
  assert.equal(discordSwitchable({ state: 'ready', status: { enabled: true, configured: true } }), true);
});
