/** Tests for the pure party rules and the queue version rules. Run with `pnpm test`. */
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { acceptQueue, acceptQueueAnswer } from '../api/sse.ts';
import { banText, deviceText, endReasonOf, isFinalStatus, moveTarget, newerSnapshot } from './merge.ts';

test('an older snapshot never replaces a newer one of the same party', () => {
  const v5 = { partyId: 'p1', version: 5 };
  const v4 = { partyId: 'p1', version: 4 };
  const again = { partyId: 'p1', version: 5 };
  assert.equal(newerSnapshot(v5, v4), v5);
  assert.equal(newerSnapshot(v4, v5), v5);
  // The same version is taken: it is the engine's own view of the same state.
  assert.equal(newerSnapshot(v5, again), again);
  assert.equal(newerSnapshot(null, v4), v4);
  // A new party starts counting again.
  const other = { partyId: 'p2', version: 1 };
  assert.equal(newerSnapshot(v5, other), other);
});

test('401, 403, 404 and 410 end the following of a party; other failures are retried', () => {
  assert.deepEqual([401, 403, 404, 410].map(isFinalStatus), [true, true, true, true]);
  assert.deepEqual([0, 429, 500, 501, 503].map(isFinalStatus), [false, false, false, false, false]);
});

test('the end event names its reason; anything else is no reason', () => {
  for (const reason of ['ended', 'kicked', 'banned', 'left', 'revoked', 'replaced', 'expired']) {
    assert.equal(endReasonOf(JSON.stringify({ reason })), reason);
  }
  assert.equal(endReasonOf('{}'), '');
  assert.equal(endReasonOf('{"reason":"<b>x</b>"}'), '');
  assert.equal(endReasonOf('{"reason":7}'), '');
  assert.equal(endReasonOf('null'), '');
  assert.equal(endReasonOf('not json'), '');
});

test('a blocked device is shown by the name of the guest, the address second', () => {
  assert.deepEqual(banText({ address: '192.168.1.66', nick: 'Eve' }), { title: 'Eve', note: '192.168.1.66' });
  assert.deepEqual(banText({ address: '192.168.1.66', nick: '  ' }), { title: '192.168.1.66', note: '' });
});

test('a paired device is shown by its label, the address second', () => {
  assert.deepEqual(deviceText({ label: 'Chrome on Android', remoteIp: '192.168.1.34', current: false }), {
    title: 'Chrome on Android',
    note: '192.168.1.34',
  });
  assert.deepEqual(deviceText({ label: 'My phone', remoteIp: '192.168.1.34', current: true }), {
    title: 'My phone',
    note: 'this device · 192.168.1.34',
  });
  // An older engine sends no label.
  assert.deepEqual(deviceText({ remoteIp: '192.168.1.34', current: false }), { title: '192.168.1.34', note: '' });
  assert.deepEqual(deviceText({ label: '', remoteIp: '', current: false }), { title: 'A paired device', note: '' });
});

test('a move names the final position; the pinned entry stays first and cannot move', () => {
  const list = [{ pinned: true }, { pinned: false }, { pinned: false }, { pinned: false }];
  assert.equal(moveTarget(list, 0, 1), null);
  assert.equal(moveTarget(list, 1, -1), null);
  assert.equal(moveTarget(list, 1, 1), 2);
  assert.equal(moveTarget(list, 2, -1), 1);
  assert.equal(moveTarget(list, 3, 1), null);
  // Without a pinned entry the top is free.
  assert.equal(moveTarget([{ pinned: false }, { pinned: false }], 1, -1), 0);
  assert.equal(moveTarget(list, 9, 1), null);
});

test('a reported queue is taken unless it is older; the first after a reconnect always is', () => {
  assert.equal(acceptQueue(null, 3, false), true);
  assert.equal(acceptQueue(5, 5, false), true);
  assert.equal(acceptQueue(5, 6, false), true);
  assert.equal(acceptQueue(5, 4, false), false);
  // The engine restarted and counts from zero.
  assert.equal(acceptQueue(5, 0, true), true);
});

test('the queue a command answered with loses to a newer report', () => {
  assert.equal(acceptQueueAnswer(null, 1, false), true);
  assert.equal(acceptQueueAnswer(5, 6, true), true);
  assert.equal(acceptQueueAnswer(5, 4, false), false);
  // Same version: only the cursor can differ, and the report that came in meanwhile is the newer word.
  assert.equal(acceptQueueAnswer(5, 5, false), true);
  assert.equal(acceptQueueAnswer(5, 5, true), false);
});
