import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ConnectDevice, ConnectKind, ConnectStatus } from '../api/connect.ts';
import { afterStop, hereWord, inviteTarget, isPhoneHere, stillOnText } from './inviteTarget.ts';

const dev = (id: string, kind: ConnectKind, self: boolean, online = true): ConnectDevice => ({
  id, name: id, kind, version: 't', self, online, state: null,
});

const group = (active: string | undefined, devices: ConnectDevice[], running = true, selfKind: ConnectKind = 'phone'): ConnectStatus => ({
  available: true, enabled: true, running, devices, join: { state: 'idle' }, requests: [], active,
  device: { id: 'self', name: 'self', kind: selfKind },
});

const PHONE = dev('phone', 'phone', true);
const PC = dev('pc', 'desktop', false);
const LAPTOP = dev('laptop', 'desktop', false);
const TABLET = dev('tablet', 'phone', false);

test('friends are invited to the device that holds the session', () => {
  assert.equal(inviteTarget(group('laptop', [PHONE, PC, LAPTOP]))?.id, 'laptop');
  assert.equal(inviteTarget(group('tablet', [PHONE, PC, TABLET]))?.id, 'tablet');
});

test('with no holder elsewhere, the computer is picked', () => {
  assert.equal(inviteTarget(group(undefined, [PHONE, TABLET, PC]))?.id, 'pc');
  // The phone itself plays: the computer, where additions go on to the phone.
  assert.equal(inviteTarget(group('phone', [PHONE, TABLET, PC]))?.id, 'pc');
  assert.equal(inviteTarget(group(undefined, [PHONE, TABLET]))?.id, 'tablet');
});

test('a holder out of reach is skipped, and nothing is offered without another device', () => {
  assert.equal(inviteTarget(group('laptop', [PHONE, PC, dev('laptop', 'desktop', false, false)]))?.id, 'pc');
  assert.equal(inviteTarget(group(undefined, [PHONE])), null);
  assert.equal(inviteTarget(group('pc', [PHONE, PC], false)), null);
  assert.equal(inviteTarget(null), null);
});

test('the words follow the device the app runs on', () => {
  assert.equal(isPhoneHere(group(undefined, [PHONE])), true);
  assert.equal(hereWord(group(undefined, [PHONE])), 'this phone');
  assert.equal(hereWord(group(undefined, [PHONE], true, 'desktop')), 'this computer');
  assert.equal(hereWord(null), 'this computer');
});

test('a Stop that fails keeps the invite for a retry; one that leaves joining on says why', () => {
  const failed = afterStop('Desk', { error: 'The other device did not answer.' });
  assert.equal(failed.keep, true);
  assert.match(failed.message, /Desk.*did not answer.*Try Stop again/);
  assert.deepEqual(afterStop('Desk', { enabled: true }), { keep: false, message: stillOnText('Desk') });
  assert.match(stillOnText('Desk'), /Remote on Desk/);
  assert.deepEqual(afterStop('Desk', { enabled: false }), { keep: false, message: '' });
});
