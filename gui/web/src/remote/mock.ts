/**
 * A fake Remote for the demo (`?mock=1`): the link, the devices that joined
 * and the connections of other apps, kept in this page. Nothing here talks to
 * an engine. A second phone "joins" a few seconds after the link is switched
 * on, so the list can be seen changing.
 */
import { ApiError } from '../api/http';
import type { IntegrationToken, LanRestore, RemoteInfo, RemoteSession } from '../api/types';
import type { RemoteBackend } from './backend';
import { MAX_TOKENS, cleanLabel } from './tokens';

const LAN_PORT = 7655;
const LETTERS = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';

/**
 * `?mock=1&restore=address_missing` (or `pending`, `address_unknown`, `failed`)
 * opens the demo as it looks when network access did not come back after a restart.
 */
const restoreStates: readonly LanRestore[] = ['pending', 'address_missing', 'address_unknown', 'failed'];
const askedRestore = new URLSearchParams(window.location.search).get('restore') ?? '';
const demoRestore: LanRestore | '' = restoreStates.includes(askedRestore as LanRestore) ? (askedRestore as LanRestore) : '';
const restoreSentence: Record<LanRestore, string> = {
  pending: '',
  address_missing: 'LAN access was not turned back on: this machine is not at 192.168.1.20 now',
  address_unknown: 'LAN access was not turned back on: no address was remembered; turn it on again',
  failed: 'LAN access was not turned back on: could not listen on 192.168.1.20',
};

const iso = (ms: number) => new Date(ms).toISOString();

/** Letters in the shape of the real thing. Made up on the spot; opens nothing. */
function demoLetters(prefix: string, length: number): string {
  let text = prefix;
  while (text.length < length) text += LETTERS[Math.floor(Math.random() * LETTERS.length)];
  return text;
}

function device(id: string, label: string, ip: string, joinedAgoMs: number, seenAgoMs: number): RemoteSession {
  const now = Date.now();
  return {
    id,
    role: 'device',
    label,
    createdAt: iso(now - joinedAgoMs),
    expiresAt: iso(now - joinedAgoMs + 30 * 86_400_000),
    lastSeen: iso(now - seenAgoMs),
    remoteIp: ip,
    current: false,
  };
}

const state = {
  lan: { enabled: demoRestore === '', addr: demoRestore === '' ? '192.168.1.20' : '10.8.0.3', keep: true },
  /** Why access is not back after the "restart" the demo was opened with; cleared by the first change. */
  restore: demoRestore,
  sync: { enabled: demoRestore === '', key: demoLetters('demo', 43) },
  // Nothing is connected while access is off.
  devices: demoRestore === '' ? [device('d1', 'Chrome on Android', '192.168.1.34', 3 * 86_400_000, 240_000)] : [],
  /** Connections for other apps. Like the engine, the demo keeps no secret. */
  tokens: [
    { id: 't1', label: 'Home Assistant', scopes: ['control', 'stream'], createdAt: iso(Date.now() - 12 * 86_400_000), lastSeen: iso(Date.now() - 45_000) },
    { id: 't2', label: 'Kitchen display', scopes: ['control'], createdAt: iso(Date.now() - 2 * 86_400_000), lastSeen: null },
  ] as IntegrationToken[],
  seq: 0,
};

/** The friend whose phone joins after the link comes on. */
let visitor = 0;
function expectVisitor(): void {
  window.clearTimeout(visitor);
  if (!state.sync.enabled) return;
  visitor = window.setTimeout(() => {
    if (!state.sync.enabled || state.devices.some((d) => d.id === 'd2')) return;
    state.devices = [...state.devices, device('d2', 'Safari on iPhone', '192.168.1.41', 0, 0)];
  }, 6000);
}
expectVisitor();

const later = <T>(value: () => T): Promise<T> =>
  new Promise((resolve, reject) =>
    window.setTimeout(() => {
      try {
        resolve(value());
      } catch (error) {
        reject(error);
      }
    }, 180),
  );

const refuse = (status: number, code: string) => new ApiError(status, code);

function lanInfo(): RemoteInfo['lan'] {
  const restore = !state.lan.enabled && state.lan.keep ? state.restore : '';
  const keep = state.lan.keep && (state.lan.enabled || restore !== '');
  return {
    enabled: state.lan.enabled,
    addr: state.lan.enabled ? `${state.lan.addr}:${LAN_PORT}` : '',
    host: state.lan.enabled ? state.lan.addr : '',
    port: state.lan.enabled ? LAN_PORT : 0,
    url: state.lan.enabled ? `http://${state.lan.addr}:${LAN_PORT}` : '',
    // After the pretend restart this computer is on another network: the remembered address is gone.
    candidates: state.restore === 'address_missing' || state.restore === 'pending' ? ['10.8.0.3'] : ['192.168.1.20', '10.8.0.3'],
    keep,
    keepAddr: !keep || restore === 'address_unknown' ? '' : restore ? '192.168.1.20' : state.lan.addr,
    ...(restore ? { restore, ...(restoreSentence[restore] ? { error: restoreSentence[restore] } : {}) } : {}),
  };
}

function remoteInfo(): RemoteInfo {
  const lan = lanInfo();
  const on = state.sync.enabled && lan.enabled;
  return {
    lan,
    sync: { enabled: on, url: on ? `${lan.url}/join#k=${state.sync.key}` : '', qr: '' },
    devices: state.devices.length,
    tokens: state.tokens.length,
  };
}

/** Every device is signed out and the link is gone. */
function syncOff(): void {
  state.sync.enabled = false;
  state.devices = [];
  window.clearTimeout(visitor);
}

export const mockBackend: RemoteBackend = {
  remote: () => later(remoteInfo),
  setSync: (enabled, addr) =>
    later(() => {
      state.restore = '';
      if (enabled) {
        state.lan = { ...state.lan, enabled: true, addr: addr ?? state.lan.addr };
        state.sync = { enabled: true, key: demoLetters('demo', 43) };
        state.devices = [];
        expectVisitor();
      } else {
        syncOff();
        // Network access goes with it, unless it is kept on for other apps.
        if (!state.lan.keep) state.lan.enabled = false;
      }
      return remoteInfo();
    }),
  newLink: () =>
    later(() => {
      if (!state.sync.enabled) throw refuse(409, 'sync_off');
      state.sync.key = demoLetters('demo', 43);
      state.devices = [];
      expectVisitor();
      return remoteInfo();
    }),
  devices: () => later(() => [...state.devices]),
  revoke: (sessionId) =>
    later(() => {
      if (!state.devices.some((d) => d.id === sessionId)) throw refuse(404, 'no_such_session');
      state.devices = state.devices.filter((d) => d.id !== sessionId);
      return { ok: true };
    }),
  revokeAll: () =>
    later(() => {
      const revoked = state.devices.length;
      state.devices = [];
      return { revoked };
    }),

  setLan: (enabled, addr, keep) =>
    later(() => {
      // Turning access off clears "keep it on" and takes the link with it.
      state.lan = { enabled, addr: addr ?? state.lan.addr, keep: enabled ? (keep ?? state.lan.keep) : false };
      state.restore = '';
      if (!enabled) syncOff();
      return remoteInfo();
    }),
  tokens: () => later(() => state.tokens.map((t) => ({ ...t }))),
  createToken: (label, scopes) =>
    later(() => {
      if (state.tokens.length >= MAX_TOKENS) throw refuse(409, 'too_many_tokens');
      state.seq += 1;
      const token: IntegrationToken = {
        id: `t${state.seq + 100}`,
        label: cleanLabel(label),
        scopes: scopes.length > 0 ? [...scopes] : ['control'],
        createdAt: iso(Date.now()),
        lastSeen: null,
      };
      state.tokens = [...state.tokens, token];
      return { ...token, token: demoLetters('odt_demo', 47) };
    }),
  revokeToken: (tokenId) =>
    later(() => {
      if (!state.tokens.some((t) => t.id === tokenId)) throw refuse(404, 'no_such_token');
      state.tokens = state.tokens.filter((t) => t.id !== tokenId);
      return { ok: true };
    }),
};
