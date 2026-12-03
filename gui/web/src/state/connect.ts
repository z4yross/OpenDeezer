/**
 * Connect as the screens see it: the status of "Connect to my other devices",
 * the devices of the group, and which one this window follows.
 *
 * One player for the group (state/oneplayer.ts): while another device holds
 * the group's session, this window follows it, showing its player and acting
 * on it; there is no picking a device to control. Picking a device moves the
 * session there. A start made here while nothing plays takes the session
 * (claimHere): the window shows this device's player at once, without
 * waiting for the engine to report it as the holder.
 *
 * The engine pushes the status on its event stream (the "connect" event) the
 * moment a device appears, leaves or reports its player, to the computer's
 * own window only (a joined phone has no business here). A slow read stands
 * by in case the stream does not carry it (an older engine, polling): every
 * few seconds, every second while another device is controlled or a
 * pairing is under way. In the demo a sample group stands in, and the
 * actions change it in memory.
 */
import { useSyncExternalStore } from 'react';
import { connectApi, connectError } from '../api/connect';
import type { ConnectCommand, ConnectDevice, ConnectState, ConnectStatus } from '../api/connect';
import { isMock } from '../api/config';
import { notify } from './notice';
import { followTarget } from './oneplayer';
import { isDevice } from './role';

export interface ConnectView {
  status: ConnectStatus | null;
  /** The device this window follows (the holder of the group's session); "" is this device. */
  target: string;
  /** An action is under way (a hand-over takes a few seconds). */
  busy: string;
}

const OFF: ConnectStatus = {
  available: false, enabled: false, running: false, device: null, devices: [], join: { state: 'idle' }, requests: [],
};

let view: ConnectView = { status: null, target: '', busy: '' };
const listeners = new Set<() => void>();

/**
 * A controlled device that left the group is not controlled any more, but
 * only once it has been gone for this long: a device whose link is being
 * rebuilt drops out for a moment, and the screen should not jump back.
 */
const TARGET_GRACE_MS = 15_000;
let targetMissingSince = 0;
/** The controlled device as last seen, for while it is missing. */
let lastTarget: ConnectDevice | null = null;

/**
 * A start made here takes the session: until the engine reports this device
 * as the holder (or this long has passed, the start having failed), the
 * window shows this device's player.
 */
const CLAIM_MS = 8000;
let claimUntil = 0;

/** The device to follow, from the status. */
function wanted(status: ConnectStatus | null): string {
  if (!status) return '';
  if (claimUntil) {
    const self = status.devices.find((d) => d.self);
    if (Date.now() >= claimUntil || (self && status.active === self.id)) claimUntil = 0;
    else return '';
  }
  return followTarget(status);
}

function set(next: Partial<ConnectView>): void {
  view = { ...view, ...next };
  const follow = wanted(view.status);
  // A holder missing from the list for a moment keeps the window on it (TARGET_GRACE_MS below).
  const missing = !!view.target && !!view.status?.running && !follow && !claimUntil && !view.status.active;
  if (!missing) view = { ...view, target: follow };
  if (view.target && view.status) {
    const found = view.status.devices.find((d) => d.id === view.target && !d.self);
    if (found) {
      targetMissingSince = 0;
      lastTarget = found;
    } else if (!view.status.running) {
      view = { ...view, target: '' };
    } else if (!targetMissingSince) {
      targetMissingSince = Date.now();
    } else if (Date.now() - targetMissingSince > TARGET_GRACE_MS) {
      view = { ...view, target: '' };
    }
  }
  if (!view.target) {
    targetMissingSince = 0;
    lastTarget = null;
  }
  listeners.forEach((l) => l());
}

/**
 * The device this window controls, or null for this device. While it is
 * missing for a moment it is the last one seen, marked offline.
 */
export function controlledDevice(v: ConnectView = view): ConnectDevice | null {
  if (!v.target) return null;
  const found = v.status?.devices.find((d) => d.id === v.target && !d.self);
  if (found) return found;
  return lastTarget && lastTarget.id === v.target ? { ...lastTarget, online: false } : null;
}

/** The controlled device, for a component; null while this device is in charge. */
export function useControlled(): ConnectDevice | null {
  return useConnect(controlledDevice);
}

export const getConnect = (): ConnectView => view;

export function subscribeConnect(listener: () => void): () => void {
  listeners.add(listener);
  start();
  return () => listeners.delete(listener);
}

export function useConnect<T>(selector: (v: ConnectView) => T): T {
  return useSyncExternalStore(subscribeConnect, () => selector(view));
}

/** The other devices of the group that are around now. */
export function otherDevices(status: ConnectStatus | null): ConnectDevice[] {
  return status?.running ? status.devices.filter((d) => !d.self) : [];
}

/* ---------- the demo group ---------- */

function sample(): ConnectStatus {
  // `?holder=paused`, `?holder=offline` or `?holder=here`: the demo's other device paused, out of reach, or not
  // holding the session (the music is on this one), to look at each case.
  const holder = new URLSearchParams(window.location.search).get('holder') ?? '';
  const s = sampleGroup();
  const desk = s.devices[1];
  if (holder === 'paused' && desk.state) desk.state.status = 'paused';
  if (holder === 'offline') desk.online = false;
  if (holder === 'here') {
    s.active = undefined;
    if (desk.state) desk.state.status = 'paused';
  }
  return s;
}

function sampleGroup(): ConnectStatus {
  return {
    available: true, enabled: true, running: true, relay: '', relayState: 'off', relayPeers: 0,
    device: { id: '1111111111111111', name: 'Pixel', kind: 'phone' },
    devices: [
      { id: '1111111111111111', name: 'Pixel', kind: 'phone', version: 'demo', self: true, state: null },
      {
        id: '2222222222222222', name: 'Desk', kind: 'desktop', version: 'demo', self: false,
        state: {
          status: 'playing', positionMs: 83_000, durationMs: 214_000, volume: 0.8, repeat: 'off', shuffle: false, activeAt: 1,
          kind: 'track', queueIndex: 4, queueLength: 30, sourceKind: 'flow', formatLabel: 'FLAC · lossless',
          track: {
            id: 'demo-desk', name: 'Night Drive', durationMs: 214_000, artists: null, artistLine: 'Sample Artist',
            albumName: 'Sample Album', artworkUrl: '', explicit: false,
          },
        },
      },
    ],
    join: { state: 'idle' },
    requests: [],
    active: '2222222222222222',
  };
}

let mockStatus: ConnectStatus | null = null;

function mockAct(fn: (s: ConnectStatus) => void): ConnectStatus {
  mockStatus ??= sample();
  fn(mockStatus);
  mockStatus = structuredClone(mockStatus);
  return mockStatus;
}

/** What a command does to a device of the demo group. */
function mockCommand(s: ConnectStatus, device: string, name: ConnectCommand, args?: Record<string, unknown>): void {
  const st = s.devices.find((d) => d.id === device)?.state;
  if (!st) return;
  const num = (key: string) => (typeof args?.[key] === 'number' ? (args[key] as number) : 0);
  switch (name) {
    case 'toggle':
      st.status = st.status === 'playing' ? 'paused' : 'playing';
      break;
    case 'pause':
      st.status = 'paused';
      break;
    case 'resume':
    case 'play':
      st.status = 'playing';
      break;
    case 'next':
    case 'prev':
      st.positionMs = 0;
      st.queueIndex = Math.max(0, st.queueIndex + (name === 'next' ? 1 : -1));
      break;
    case 'seek':
      st.positionMs = num('positionMs');
      break;
    case 'volume':
      st.volume = num('volume');
      break;
    case 'shuffle':
      st.shuffle = args?.on === true;
      break;
    case 'repeat':
      st.repeat = (args?.mode as ConnectState['repeat']) ?? 'off';
      break;
  }
}

/** A command for a device of the group that answers true or throws (no notice): the remote player's. */
export async function sendCommand(device: string, name: ConnectCommand, args?: Record<string, unknown>): Promise<void> {
  if (isMock) {
    await new Promise((done) => window.setTimeout(done, 60)); // a LAN round trip
    set({ status: mockAct((s) => mockCommand(s, device, name, args)) });
    return;
  }
  await connectApi.command(device, name, args);
}

/* ---------- reading ---------- */

let timer = 0;
let started = false;
let inFlight = false;
/** When the event stream last brought the status. */
let pushedAt = 0;
const PUSH_FRESH_MS = 30_000;

function due(): number {
  const s = view.status;
  // The stream carries every change: the read only stands by.
  if (Date.now() - pushedAt < PUSH_FRESH_MS) return 15_000;
  if (!s?.enabled) return 8000;
  if (view.target || s.join.state === 'searching' || s.join.state === 'code' || s.requests.length > 0) return 1000;
  return 4000;
}

export async function refreshConnect(): Promise<void> {
  if (isMock) {
    mockStatus ??= sample();
    set({ status: mockStatus });
    return;
  }
  if (isDevice() || inFlight) return;
  inFlight = true;
  try {
    set({ status: await connectApi.status() });
  } catch {
    // An engine without Connect (501), or one that is gone: nothing to show.
    if (!view.status) set({ status: OFF });
  } finally {
    inFlight = false;
  }
}

/** The status the engine pushed on its event stream. */
export function applyConnectStatus(status: ConnectStatus): void {
  if (isMock || isDevice()) return;
  pushedAt = Date.now();
  set({ status });
}

function start(): void {
  if (started || typeof window === 'undefined') return;
  started = true;
  const loop = async () => {
    await refreshConnect();
    timer = window.setTimeout(loop, due());
  };
  void loop();
}

/** Read again soon: after an action, the other devices take a moment to answer. */
function soon(): void {
  // The stream brings the answer as soon as there is one.
  if (Date.now() - pushedAt < PUSH_FRESH_MS) return;
  window.clearTimeout(timer);
  timer = window.setTimeout(async function again() {
    await refreshConnect();
    timer = window.setTimeout(again, due());
  }, 300);
}

/* ---------- actions ---------- */

async function act(label: string, call: () => Promise<ConnectStatus | unknown>, mock?: (s: ConnectStatus) => void): Promise<boolean> {
  if (isMock) {
    if (mock) set({ status: mockAct(mock) });
    return true;
  }
  set({ busy: label });
  try {
    const answer = await call();
    if (answer && typeof answer === 'object' && 'devices' in answer) set({ status: answer as ConnectStatus });
    return true;
  } catch (error) {
    notify(connectError(error));
    return false;
  } finally {
    set({ busy: '' });
    soon();
  }
}

export const connect = {
  setEnabled: (on: boolean) => act('switch', () => connectApi.update({ enabled: on }), (s) => { s.enabled = on; s.running = on; }),
  rename: (name: string) => act('rename', () => connectApi.update({ name }), (s) => {
    if (s.device) s.device.name = name;
    s.devices.forEach((d) => { if (d.self) d.name = name; });
  }),
  setRelay: (relay: string) => act('relay', () => connectApi.update({ relay }), (s) => {
    s.relay = relay;
    s.relayState = relay ? 'connected' : 'off';
  }),
  reset: () => act('reset', () => connectApi.reset(), (s) => { s.devices = s.devices.filter((d) => d.self); }),
  pair: () => act('pair', () => connectApi.join(), (s) => {
    s.join = { state: 'code', code: '482913', peerId: '2222222222222222', peerName: 'Desk', peerKind: 'desktop' };
  }),
  cancelPair: () => act('pair', () => connectApi.cancelJoin(), (s) => { s.join = { state: 'idle' }; }),
  approve: (device: string, code: string) => act('approve', () => connectApi.approve(device, code), (s) => {
    s.requests = s.requests.filter((r) => r.id !== device);
  }),
  reject: (device: string) => act('approve', () => connectApi.reject(device), (s) => {
    s.requests = s.requests.filter((r) => r.id !== device);
  }),
  /** Send a player command to a device of the group. */
  command: (device: string, name: ConnectCommand, args?: Record<string, unknown>) =>
    act('', () => connectApi.command(device, name, args), (s) => mockCommand(s, device, name, args)),
  /** Move the group's session from one device to another; this one is either. The old device stops. */
  transfer: async (from: string, to: string) => {
    const toSelf = !!view.status?.devices.some((d) => d.id === to && d.self);
    const ok = await act('transfer', () => connectApi.transfer(from, to), (s) => {
      const src = s.devices.find((d) => d.id === from);
      const dst = s.devices.find((d) => d.id === to);
      if (src?.state && dst && !dst.self) dst.state = { ...src.state, status: 'playing' };
      if (src?.state) src.state = { ...src.state, status: 'paused' };
      s.active = to;
    });
    if (ok && toSelf) claimHere();
    return ok;
  },
};

/** A start made here: show this device's player now, and keep it until the engine says this device holds the session. */
export function claimHere(): void {
  claimUntil = Date.now() + CLAIM_MS;
  if (isMock) {
    set({
      status: mockAct((s) => {
        // The demo's other devices stop, as the engine's would.
        s.devices.forEach((d) => {
          if (!d.self && d.state?.status === 'playing') d.state.status = 'paused';
        });
        s.active = s.devices.find((d) => d.self)?.id;
      }),
    });
    return;
  }
  set({});
  soon();
}
