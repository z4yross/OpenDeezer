/**
 * The invite on screen (o90): the join link of another of the owner's devices,
 * asked for over Connect, with its QR code. One at a time. It outlives the
 * screen that opened it: the code stays up until the owner stops it, and
 * stopping switches joining off on that device if the invite switched it on.
 *
 * The device keeps the invite, not this page: after the app restarts, the
 * other devices are asked how their joining is (restoreInvite), and one that
 * has it on shows here again, with its Stop.
 */
import { useSyncExternalStore } from 'react';
import { connectApi, connectError } from '../api/connect';
import type { ConnectInvite } from '../api/connect';
import { isMock } from '../api/config';
import { afterStop } from './inviteTarget';
import { notify } from './notice';

export interface InviteView {
  /** The device invited to, and its name for the hint. */
  device: string;
  name: string;
  url: string;
  qr: string;
  /** An invite switched joining on there: Stop switches it off. False: the owner switched it on at the device. */
  opened: boolean;
  /** The code is shown full screen. */
  shown: boolean;
  /** Asking for the link, or stopping. */
  busy: boolean;
  /** The last Stop did not get through: joining is still on, Stop again to retry. */
  stopFailed: boolean;
}

const NONE: InviteView = { device: '', name: '', url: '', qr: '', opened: false, shown: false, busy: false, stopFailed: false };
let view: InviteView = NONE;
const listeners = new Set<() => void>();

function set(next: Partial<InviteView>): void {
  view = { ...view, ...next };
  listeners.forEach((l) => l());
}

export const getInvite = (): InviteView => view;

export function useInvite<T>(selector: (v: InviteView) => T): T {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => selector(view),
  );
}


/** Ask the device for its join link and show the code. */
export async function openInvite(device: string, name: string): Promise<void> {
  if (view.busy) return;
  if (view.device === device && view.url) return set({ shown: true });
  if (view.device && view.device !== device) {
    await stopInvite();
    if (view.device) return; // the other one did not stop: one invite at a time
  }
  set({ busy: true, device, name });
  try {
    const answer = isMock
      ? { enabled: true, url: 'http://192.168.1.20:7655/join#k=demo', qr: '', opened: true }
      : await connectApi.invite(device);
    if (!answer.enabled || !answer.url) {
      set({ ...NONE });
      notify(`${name} could not open its network access. Is it on Wi-Fi?`);
      return;
    }
    set({ url: answer.url, qr: answer.qr, opened: answer.opened, shown: true, busy: false, stopFailed: false });
  } catch (error) {
    set({ ...NONE });
    notify(inviteError(error, name));
  }
}

/** Hide the code; the link stays on until stopped. */
export function hideInvite(): void {
  set({ shown: false });
}

/**
 * Stop inviting: joining goes off on the device if the invite turned it on. A Stop that does not get through
 * keeps the invite on screen, marked, for another try: the friends can still join until it does.
 */
export async function stopInvite(): Promise<void> {
  const { device, name } = view;
  if (!device || view.busy) return;
  set({ busy: true });
  let result: ConnectInvite | { error: string };
  try {
    result = isMock ? { enabled: false, url: '', qr: '', opened: false } : await connectApi.closeInvite(device);
  } catch (error) {
    result = { error: connectError(error) };
  }
  const { keep, message } = afterStop(name, result);
  set(keep ? { busy: false, stopFailed: true } : { ...NONE });
  if (message) notify(message);
}

/**
 * Forget the code here without touching the device: for a link the owner switched on at the device himself,
 * which only he turns off there.
 */
export function dismissInvite(): void {
  if (!view.busy) set({ ...NONE });
}

/** Plain words for an invite that could not be opened. */
export function inviteError(error: unknown, name: string): string {
  const message = error instanceof Error ? error.message : '';
  if (message.includes('device_no_lan_address')) return `${name} has no Wi-Fi address right now. Connect it to the Wi-Fi first.`;
  if (message.includes('device_lan_listen_failed')) return `${name} could not open its network access: another program may be using the port.`;
  return connectError(error);
}

/** Devices already asked about their joining since the app started. */
const asked = new Set<string>();

/**
 * After a restart of the app: ask the other devices around whether joining is on there, once each, and show the
 * first that has it on (an invite still open, or the owner's own link) with its Stop. An older device that knows no
 * invites says nothing.
 */
export async function restoreInvite(devices: { id: string; name: string }[]): Promise<void> {
  if (isMock) return;
  for (const d of devices) {
    if (view.device || view.busy) return;
    if (asked.has(d.id)) continue;
    asked.add(d.id);
    try {
      const st = await connectApi.inviteStatus(d.id);
      if (st.enabled && st.url && !view.device) {
        set({ device: d.id, name: d.name, url: st.url, qr: st.qr, opened: st.opened, shown: false, stopFailed: false });
      }
    } catch {
      // Older, out of reach or busy: nothing to show.
    }
  }
}
