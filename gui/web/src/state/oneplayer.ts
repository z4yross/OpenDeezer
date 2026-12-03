/**
 * One player for the owner's devices (Connect), as with Spotify: the group has
 * one session, held by one device (the engine's `active`). Every other device
 * shows that session as its own player and acts on it; picking a device in
 * the list moves the session there. No DOM and no store here, so the rules
 * can be tested on their own.
 */
import type { ConnectDevice, ConnectState, ConnectStatus } from '../api/connect';

/** Whether a device's report counts as playing. */
export const isPlaying = (st: ConnectState | null | undefined): boolean => st?.status === 'playing' || st?.status === 'loading';

/**
 * The device this window follows: the one holding the group's session when it
 * is another device, else "" (this device's own player is shown).
 */
export function followTarget(status: ConnectStatus | null | undefined): string {
  if (!status?.running || !status.active) return '';
  const holder = status.devices.find((d) => d.id === status.active);
  return holder && !holder.self ? holder.id : '';
}

/**
 * Where a start made on this window goes while it follows `device`: to that
 * device while it plays (the group's music stays where it is and gets the new
 * queue), here when it does not (nothing plays: the music starts where the
 * owner is, and this device takes the session).
 */
export function startsHere(device: ConnectDevice | null): boolean {
  if (!device) return true;
  return device.online === false || !isPlaying(device.state);
}

/**
 * Whether play/pause on this window acts on the followed device. It does
 * whenever that device can be reached, paused or not: as with Spotify, the
 * session stays on the device it is on and resumes there (o51: moving a
 * paused session here brought it over paused, and nothing played). Only a
 * device out of reach leaves play to this one.
 */
export function togglesOnHolder(device: ConnectDevice | null): boolean {
  return !!device && device.online !== false;
}

/** Where the group's music is, for a small label: "Playing on Desk", "Paused on Desk". */
export function holderLine(device: ConnectDevice): string {
  if (device.online === false) return `Reconnecting to ${device.name}…`;
  return `${isPlaying(device.state) ? 'Playing' : 'Paused'} on ${device.name}`;
}

/** What picking a device in the list does. */
export type DevicePick =
  | { kind: 'none' }
  /** Move the session from `from` to `to`; either may be this device. */
  | { kind: 'move'; from: string; to: string };

/**
 * Picking `target` in the list moves the group's session there: from the
 * device that holds it, or, when none does, from this device if something is
 * loaded here. Picking the holder itself does nothing.
 */
export function pickDevice(status: ConnectStatus | null | undefined, target: string, hereLoaded: boolean): DevicePick {
  if (!status?.running) return { kind: 'none' };
  const self = status.devices.find((d) => d.self);
  const holder = status.active && status.devices.some((d) => d.id === status.active) ? status.active : '';
  const from = holder || (hereLoaded && self ? self.id : '');
  if (!from || from === target) return { kind: 'none' };
  if (!status.devices.some((d) => d.id === target)) return { kind: 'none' };
  return { kind: 'move', from, to: target };
}
