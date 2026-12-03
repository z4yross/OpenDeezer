/**
 * Inviting friends to play (o90): the owner's phone shows a QR code that opens
 * the join link of another of his devices, usually the computer that plays.
 * Friends who scan it join that device as any phone that joined it does. No
 * DOM and no store here, so the rules can be tested on their own.
 */
import type { ConnectDevice, ConnectStatus } from '../api/connect';

/**
 * The device to invite friends to: the one that holds the group's session
 * when it is another device that can be reached, else a computer of the group
 * (an addition made there goes on to the device that plays), else any other
 * device around. Null when there is none, or Connect does not run.
 */
export function inviteTarget(status: ConnectStatus | null | undefined): ConnectDevice | null {
  if (!status?.running) return null;
  const others = status.devices.filter((d) => !d.self && d.online !== false);
  const holder = others.find((d) => d.id === status.active);
  return holder ?? others.find((d) => d.kind === 'desktop') ?? others[0] ?? null;
}

/** Whether this engine is the phone app (Connect names its own kind). */
export const isPhoneHere = (status: ConnectStatus | null | undefined): boolean => status?.device?.kind === 'phone';

/** "this phone" or "this computer", for the screens that speak of the device they run on. */
export const hereWord = (status: ConnectStatus | null | undefined): string => (isPhoneHere(status) ? 'this phone' : 'this computer');
