/**
 * Connect as the screens see it: the status of "Connect to my other devices",
 * the devices of the group, and which one this window controls.
 *
 * The status is read from the engine every few seconds while the window is
 * the computer's own (a joined phone has no business here), every second
 * while another device is controlled or a pairing is under way. In the demo
 * a sample group stands in, and the actions change it in memory.
 */
import { useSyncExternalStore } from 'react';
import { connectApi, connectError } from '../api/connect';
import type { ConnectCommand, ConnectDevice, ConnectStatus } from '../api/connect';
import { isMock } from '../api/config';
import { notify } from './notice';
import { isDevice } from './role';

export interface ConnectView {
  status: ConnectStatus | null;
  /** The device this window controls; "" is this device. */
  target: string;
  /** An action is under way (a hand-over takes a few seconds). */
  busy: string;
}

const OFF: ConnectStatus = {
  available: false, enabled: false, running: false, device: null, devices: [], join: { state: 'idle' }, requests: [],
};

let view: ConnectView = { status: null, target: '', busy: '' };
const listeners = new Set<() => void>();

function set(next: Partial<ConnectView>): void {
  view = { ...view, ...next };
  // A controlled device that left the group is not controlled any more.
  if (view.target && view.status && !view.status.devices.some((d) => d.id === view.target && !d.self)) {
    view = { ...view, target: '' };
  }
  listeners.forEach((l) => l());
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
  return {
    available: true, enabled: true, running: true,
    device: { id: '1111111111111111', name: 'Pixel', kind: 'phone' },
    devices: [
      { id: '1111111111111111', name: 'Pixel', kind: 'phone', version: 'demo', self: true, state: null },
      {
        id: '2222222222222222', name: 'Desk', kind: 'desktop', version: 'demo', self: false,
        state: {
          status: 'playing', positionMs: 83_000, durationMs: 214_000, volume: 0.8, repeat: 'off', shuffle: false,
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
  };
}

let mockStatus: ConnectStatus | null = null;

function mockAct(fn: (s: ConnectStatus) => void): ConnectStatus {
  mockStatus ??= sample();
  fn(mockStatus);
  mockStatus = structuredClone(mockStatus);
  return mockStatus;
}

/* ---------- reading ---------- */

let timer = 0;
let started = false;
let inFlight = false;

function due(): number {
  const s = view.status;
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
    act('', () => connectApi.command(device, name, args), (s) => {
      const st = s.devices.find((d) => d.id === device)?.state;
      if (!st) return;
      if (name === 'toggle') st.status = st.status === 'playing' ? 'paused' : 'playing';
      if (name === 'next' || name === 'prev') st.positionMs = 0;
    }),
  /** Move playback from one device to another; this one is either. */
  transfer: async (from: string, to: string) => {
    const ok = await act('transfer', () => connectApi.transfer(from, to), (s) => {
      const src = s.devices.find((d) => d.id === from);
      const dst = s.devices.find((d) => d.id === to);
      if (src?.state && dst && !dst.self) dst.state = { ...src.state };
      if (src?.state) src.state = { ...src.state, status: 'paused' };
      if (dst?.self && src?.state) src.state = { ...src.state, status: 'stopped' };
    });
    if (ok && view.status?.devices.some((d) => d.id === to && d.self)) set({ target: '' });
    return ok;
  },
  /** Control another device from this window, or "" for this device again. */
  control: (device: string) => {
    set({ target: device });
    soon();
  },
};
