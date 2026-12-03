import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { IntegrationToken } from '../api/types.ts';
import { ambientLine, integrationConnected, showAmbientChip } from './ambient.ts';

const token = (over: Partial<IntegrationToken>): IntegrationToken => ({
  id: 't',
  label: 'Home Assistant',
  scopes: ['control', 'stream'],
  createdAt: '2026-12-02T10:00:00Z',
  lastSeen: null,
  ...over,
});

const on = { enabled: true, trackId: '1', inks: ['#ff5a36', '#3d39e0', '#ffb347'] };
const off = { enabled: false, trackId: '', inks: [] };

test('integrationConnected wants a running token that can follow the player', () => {
  assert.equal(integrationConnected([]), false);
  assert.equal(integrationConnected([token({ connected: false })]), false);
  assert.equal(integrationConnected([token({})]), false, 'an older engine does not say: not connected');
  assert.equal(integrationConnected([token({ connected: true, scopes: ['stream'] })]), false);
  assert.equal(integrationConnected([token({ connected: true, scopes: null })]), false);
  assert.equal(integrationConnected([token({ connected: false }), token({ connected: true })]), true);
});

test('ambientLine hints at Home Assistant before anything else', () => {
  assert.match(ambientLine({ status: on, connected: false }), /Needs Home Assistant/);
  assert.match(ambientLine({ status: off, connected: false }), /Remote › Other apps/);
  assert.match(ambientLine({ status: on, connected: true }), /colours of the cover/);
  assert.match(ambientLine({ status: off, connected: true }), /^Off\./);
  assert.match(ambientLine({ status: null, connected: true }), /no ambient lights/);
});

test('the chip shows only when Home Assistant is there to drive the lights', () => {
  assert.equal(showAmbientChip({ status: off, connected: true }), true);
  assert.equal(showAmbientChip({ status: on, connected: false }), false);
  assert.equal(showAmbientChip({ status: null, connected: true }), false);
});
