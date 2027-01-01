import assert from 'node:assert/strict';
import { test } from 'node:test';
import { cleanLabel, deviceText, lanAddress, lanTarget, localBase, pickScopes, restoreText, scopeWords } from './tokens.ts';

test('scopeWords: plain words in a fixed order', () => {
  assert.deepEqual(scopeWords(['stream', 'control']), ['See and control', 'Play audio elsewhere']);
  assert.deepEqual(scopeWords(['control']), ['See and control']);
  assert.deepEqual(scopeWords(['stream']), ['Play audio elsewhere']);
  assert.deepEqual(scopeWords(['library', 'stream']), ['Play audio elsewhere', 'Search and browse']);
});

test('scopeWords: nothing, and a scope this app does not know', () => {
  assert.deepEqual(scopeWords(null), []);
  assert.deepEqual(scopeWords(undefined), []);
  assert.deepEqual(scopeWords(['control', 'later']), ['See and control', 'later']);
});

test('localBase: the loopback address with the port the page came from', () => {
  assert.equal(localBase('http://127.0.0.1:7655'), 'http://127.0.0.1:7655');
  assert.equal(localBase('http://127.0.0.1:51234'), 'http://127.0.0.1:51234');
  assert.equal(localBase('http://localhost:7655'), 'http://127.0.0.1:7655');
  assert.equal(localBase('http://192.168.1.20:7655'), null);
  assert.equal(localBase('http://127.0.0.1'), null);
  assert.equal(localBase('wails://wails'), null);
  assert.equal(localBase(''), null);
  assert.equal(localBase(null), null);
});

test('pickScopes: the two checkboxes', () => {
  assert.deepEqual(pickScopes(true, true), ['control', 'stream']);
  assert.deepEqual(pickScopes(true, false), ['control']);
  assert.deepEqual(pickScopes(false, true), ['stream']);
  assert.deepEqual(pickScopes(false, false), []);
  assert.deepEqual(pickScopes(false, true, true), ['stream', 'library']);
  assert.deepEqual(pickScopes(true, true, true), ['control', 'stream', 'library']);
  assert.deepEqual(pickScopes(false, false, true), ['library']);
});

test('lanAddress: address and port of the LAN URL', () => {
  assert.deepEqual(lanAddress('http://192.168.1.20:7655'), { host: '192.168.1.20', port: '7655' });
  assert.deepEqual(lanAddress('http://10.0.0.4:17695/'), { host: '10.0.0.4', port: '17695' });
  assert.deepEqual(lanAddress('http://192.168.1.20'), { host: '192.168.1.20', port: '80' });
});

test('lanAddress: never a loopback address, never garbage', () => {
  assert.equal(lanAddress('http://127.0.0.1:7655'), null);
  assert.equal(lanAddress('http://127.1.2.3:7655'), null);
  assert.equal(lanAddress('http://localhost:7655'), null);
  assert.equal(lanAddress('http://[::1]:7655'), null);
  assert.equal(lanAddress(''), null);
  assert.equal(lanAddress(null), null);
  assert.equal(lanAddress('192.168.1.20:7655'), null);
  assert.equal(lanAddress('javascript:alert(1)'), null);
});

test('lanTarget: host and port from the engine, the URL for an older one', () => {
  assert.deepEqual(lanTarget({ enabled: true, host: '192.168.1.20', port: 7655, url: 'http://10.0.0.9:1' }), { host: '192.168.1.20', port: '7655' });
  assert.deepEqual(lanTarget({ enabled: true, url: 'http://192.168.1.20:7655' }), { host: '192.168.1.20', port: '7655' });
  assert.deepEqual(lanTarget({ enabled: true, host: '', port: 0, url: 'http://192.168.1.20:7655' }), { host: '192.168.1.20', port: '7655' });
});

test('lanTarget: nothing while off, never loopback', () => {
  assert.equal(lanTarget({ enabled: false, host: '192.168.1.20', port: 7655, url: 'http://192.168.1.20:7655' }), null);
  assert.equal(lanTarget({ enabled: true, host: '127.0.0.1', port: 7655, url: 'http://127.0.0.1:7655' }), null);
  assert.equal(lanTarget({ enabled: true, host: '', port: 0, url: '' }), null);
});

test('restoreText: each state, with and without the remembered address', () => {
  assert.equal(restoreText(undefined, '192.168.1.20'), null);
  assert.equal(restoreText('', ''), null);
  assert.equal(restoreText('something_new', ''), null);
  const missing = restoreText('address_missing', '192.168.1.20');
  assert.ok(missing?.settled && missing.body.includes('192.168.1.20') && missing.body.includes('different network'));
  assert.ok(restoreText('address_missing', '')?.body.includes('different network'));
  const pending = restoreText('pending', '192.168.1.20');
  assert.ok(pending && !pending.settled && pending.body.includes('192.168.1.20'));
  assert.ok(restoreText('address_unknown', '')?.body.includes('not remembered'));
  assert.ok(restoreText('failed', '10.0.0.4')?.body.includes('10.0.0.4'));
});

test('cleanLabel: trimmed, collapsed, cut to 40', () => {
  assert.equal(cleanLabel('  Home   Assistant \n'), 'Home Assistant');
  assert.equal(cleanLabel('x'.repeat(60)).length, 40);
  assert.equal(cleanLabel('   '), '');
});

test('deviceText: the label first, the address second', () => {
  assert.deepEqual(deviceText({ label: 'Chrome on Android', remoteIp: '192.168.1.34' }), { title: 'Chrome on Android', note: '192.168.1.34' });
  assert.deepEqual(deviceText({ label: '  ', remoteIp: '192.168.1.34' }), { title: '192.168.1.34', note: '' });
  assert.deepEqual(deviceText({ remoteIp: '' }), { title: 'A device', note: '' });
});
