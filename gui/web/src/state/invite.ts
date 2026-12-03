/**
 * The invite on screen (o90): the join link of another of the owner's devices,
 * asked for over Connect, with its QR code. One at a time. It outlives the
 * screen that opened it: the code stays up until the owner stops it, and
 * stopping switches joining off on that device if the invite switched it on.
 */
import { useSyncExternalStore } from 'react';
import { connectApi, connectError } from '../api/connect';
import { isMock } from '../api/config';
import { notify } from './notice';

export interface InviteView {
  /** The device invited to, and its name for the hint. */
  device: string;
  name: string;
  url: string;
  qr: string;
  /** The code is shown full screen. */
  shown: boolean;
  /** Asking for the link, or stopping. */
  busy: boolean;
}

const NONE: InviteView = { device: '', name: '', url: '', qr: '', shown: false, busy: false };
let view: InviteView = NONE;
const listeners = new Set<() => void>();

function set(next: Partial<InviteView>): void {
  view = { ...view, ...next };
  listeners.forEach((l) => l());
}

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
  if (view.device && view.device !== device) await stopInvite();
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
    set({ url: answer.url, qr: answer.qr, shown: true, busy: false });
  } catch (error) {
    set({ ...NONE });
    notify(connectError(error));
  }
}

/** Hide the code; the link stays on until stopped. */
export function hideInvite(): void {
  set({ shown: false });
}

/** Stop inviting: the code goes, and joining goes off on the device if the invite turned it on. */
export async function stopInvite(): Promise<void> {
  const { device } = view;
  if (!device) return;
  set({ busy: true });
  try {
    if (!isMock) await connectApi.closeInvite(device);
  } catch (error) {
    notify(connectError(error));
  } finally {
    set({ ...NONE });
  }
}
