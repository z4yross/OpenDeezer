import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ConnectDevice, ConnectState, ConnectStatus } from '../api/connect.ts';
import { followTarget, pickDevice, startsHere } from './oneplayer.ts';

const state = (status: ConnectState['status']): ConnectState => ({
  status, positionMs: 0, durationMs: 1000, volume: 1, repeat: 'off', shuffle: false, queueIndex: 0, queueLength: 3, activeAt: 1,
});

const dev = (id: string, self: boolean, st: ConnectState | null = null, online = true): ConnectDevice => ({
  id, name: id, kind: 'desktop', version: 't', self, online, state: st,
});

const group = (active: string | undefined, devices: ConnectDevice[], running = true): ConnectStatus => ({
  available: true, enabled: true, running, device: null, devices, join: { state: 'idle' }, requests: [], active,
});

const PC = 'aaaaaaaaaaaaaaaa';
const PHONE = 'bbbbbbbbbbbbbbbb';

test('a window follows the device that holds the session, never itself', () => {
  assert.equal(followTarget(group(PHONE, [dev(PC, true), dev(PHONE, false, state('playing'))])), PHONE);
  assert.equal(followTarget(group(PC, [dev(PC, true), dev(PHONE, false, state('paused'))])), '');
  // Paused elsewhere: the last session stays on screen, resumable.
  assert.equal(followTarget(group(PHONE, [dev(PC, true), dev(PHONE, false, state('paused'))])), PHONE);
});

test('nothing is followed with no holder, a holder gone from the list, or Connect not running', () => {
  assert.equal(followTarget(group(undefined, [dev(PC, true), dev(PHONE, false, state('playing'))])), '');
  assert.equal(followTarget(group('cccccccccccccccc', [dev(PC, true)])), '');
  assert.equal(followTarget(group(PHONE, [dev(PC, true), dev(PHONE, false, state('playing'))], false)), '');
  assert.equal(followTarget(null), '');
});

test('a start goes to the followed device while it plays, and here otherwise', () => {
  assert.equal(startsHere(dev(PHONE, false, state('playing'))), false);
  assert.equal(startsHere(dev(PHONE, false, state('loading'))), false);
  assert.equal(startsHere(dev(PHONE, false, state('paused'))), true);
  assert.equal(startsHere(dev(PHONE, false, null)), true);
  // Out of reach: this device cannot wait for it.
  assert.equal(startsHere(dev(PHONE, false, state('playing'), false)), true);
  assert.equal(startsHere(null), true);
});

test('picking a device moves the session from its holder', () => {
  const s = group(PHONE, [dev(PC, true), dev(PHONE, false, state('playing'))]);
  assert.deepEqual(pickDevice(s, PC, false), { kind: 'move', from: PHONE, to: PC });
  assert.deepEqual(pickDevice(s, PHONE, true), { kind: 'none' });
  const here = group(PC, [dev(PC, true), dev(PHONE, false, state('paused'))]);
  assert.deepEqual(pickDevice(here, PHONE, true), { kind: 'move', from: PC, to: PHONE });
});

test('with no holder, a pick moves what is loaded here, or does nothing', () => {
  const s = group(undefined, [dev(PC, true), dev(PHONE, false, null)]);
  assert.deepEqual(pickDevice(s, PHONE, true), { kind: 'move', from: PC, to: PHONE });
  assert.deepEqual(pickDevice(s, PHONE, false), { kind: 'none' });
  assert.deepEqual(pickDevice(s, PC, true), { kind: 'none' });
  assert.deepEqual(pickDevice(group(PHONE, [dev(PC, true)], false), PC, true), { kind: 'none' });
});
