/**
 * Connect: the owner's other OpenDeezer devices on the same network (the PC,
 * the phone app). The engine finds them, shows what each one plays, sends
 * them commands and moves playback between them (docs/web-api.md, "Connect").
 * The desktop UI only: a phone that joined through the link gets 403.
 */
import { http } from './client';
import type { ApiQueue, ApiTrack } from './types';

export type ConnectKind = 'desktop' | 'phone' | 'web';

/** What a device of the group is playing, as it last said. */
export interface ConnectState {
  status: 'stopped' | 'loading' | 'playing' | 'paused' | 'error';
  positionMs: number;
  durationMs: number;
  volume: number;
  repeat: 'off' | 'all' | 'one';
  shuffle: boolean;
  kind?: 'track' | 'episode' | '';
  track?: ApiTrack | null;
  queueIndex: number;
  queueLength: number;
  /** Changes with the device's queue. */
  queueVersion?: number;
  sourceKind?: string;
  formatLabel?: string;
  /** When the device last started playback (its claim to be the group's one player); absent before it played. */
  activeAt?: number;
}

export interface ConnectDevice {
  id: string;
  name: string;
  kind: ConnectKind;
  version: string;
  self: boolean;
  /**
   * False while the device has been quiet for a few seconds and its link is being rebuilt: it stays listed.
   * Absent on an older engine (online).
   */
  online?: boolean;
  /** Null for this device, and for one that has not said anything yet. */
  state: ConnectState | null;
}

export type JoinState = 'idle' | 'searching' | 'code' | 'joined' | 'failed';

export interface ConnectJoin {
  state: JoinState;
  reason?: 'denied' | 'timeout' | 'error';
  /** The 6 digits to type on the device named peerName. */
  code?: string;
  peerId?: string;
  peerName?: string;
  peerKind?: ConnectKind;
  /** An automatic pairing: the two devices check each other through the Deezer account, no code. */
  auto?: boolean;
}

export interface ConnectRequest {
  id: string;
  name: string;
  kind: ConnectKind;
}

export interface ConnectStatus {
  available: boolean;
  enabled: boolean;
  running: boolean;
  error?: 'signed_out' | 'network';
  /** Automatic pairing is paused for a while (too many attempts); the code still works. */
  autoPaused?: boolean;
  device: { id: string; name: string; kind: ConnectKind } | null;
  devices: ConnectDevice[];
  join: ConnectJoin;
  requests: ConnectRequest[];
  /** The relay address for devices on other networks ('' when none: same network only). Absent on an older engine. */
  relay?: string;
  relayState?: 'off' | 'connecting' | 'connected' | 'error';
  relayError?: string;
  /** Other devices of the group on the relay now. */
  relayPeers?: number;
  /** This group's room public key on a relay (not secret), for the relay's list of admitted rooms. */
  relayRoomKey?: string;
  /**
   * The device that holds the group's one session: the one that plays, else the one that played last. The other
   * devices show that session and act on it. Absent when no device has played since they met (or an older engine).
   */
  active?: string;
}

/** A device's join link, for friends to scan (POST /api/connect/devices/{id}/invite). */
export interface ConnectInvite {
  /** Joining is on on that device now. */
  enabled: boolean;
  /** The join link and its QR code (a PNG data URL); empty while off. */
  url: string;
  qr: string;
  /** The invite switched joining on there (stopping it switches it off). */
  opened: boolean;
}

/** Commands a device takes; the arguments are the bodies of the API routes of the same meaning. */
export type ConnectCommand =
  | 'play' | 'pause' | 'resume' | 'toggle' | 'stop' | 'next' | 'prev' | 'seek' | 'volume' | 'shuffle' | 'repeat'
  | 'queue_set' | 'queue_add' | 'queue_remove' | 'queue_move' | 'queue_jump' | 'queue_clear' | 'queue_more';

const { request } = http;
const id = encodeURIComponent;

export const connectApi = {
  status: (signal?: AbortSignal) => request<ConnectStatus>('/connect', { signal }),
  update: (patch: { enabled?: boolean; name?: string; relay?: string }) => request<ConnectStatus>('/connect', { method: 'PATCH', body: patch }),
  reset: () => request<ConnectStatus>('/connect/reset', { method: 'POST' }),
  join: () => request<ConnectStatus>('/connect/join', { method: 'POST' }),
  cancelJoin: () => request<ConnectStatus>('/connect/join', { method: 'DELETE' }),
  approve: (device: string, code: string) => request<ConnectStatus>(`/connect/requests/${id(device)}`, { method: 'POST', body: { code } }),
  reject: (device: string) => request<ConnectStatus>(`/connect/requests/${id(device)}`, { method: 'DELETE' }),
  command: (device: string, name: ConnectCommand, args?: Record<string, unknown>) =>
    request<{ ok: boolean }>(`/connect/devices/${id(device)}/command`, { method: 'POST', body: { name, args } }),
  queue: (device: string) => request<ApiQueue>(`/connect/devices/${id(device)}/queue`),
  transfer: (from: string, to: string) => request<ConnectStatus>('/connect/transfer', { method: 'POST', body: { from, to } }),
  inviteStatus: (device: string) => request<ConnectInvite>(`/connect/devices/${id(device)}/invite`),
  invite: (device: string) => request<ConnectInvite>(`/connect/devices/${id(device)}/invite`, { method: 'POST' }),
  closeInvite: (device: string) => request<ConnectInvite>(`/connect/devices/${id(device)}/invite`, { method: 'DELETE' }),
};

/** Plain words for what went wrong with a Connect call. */
export function connectError(error: unknown): string {
  const message = error instanceof Error ? error.message : '';
  if (message.includes('connect_off')) return 'Switch on "Connect to my other devices" first.';
  if (message.includes('wrong_code')) return 'That code does not match. Start the pairing again on the other device.';
  if (message.includes('unknown_device')) return 'That device is not around any more.';
  if (message.includes('device_timeout')) return 'The other device did not answer.';
  if (message.includes('device_unreachable')) return 'That device cannot be reached right now.';
  if (message.includes('device_nothing_playing')) return 'Nothing is loaded on that device.';
  if (message.includes('device_busy')) return 'That device is busy with another hand-over.';
  if (message.includes('device_not_ready')) return 'That device is not signed in yet.';
  if (message.includes('device_offline')) return 'The device playing the music cannot be reached right now.';
  if (message.includes('device_unsupported')) return 'That device needs a newer OpenDeezer for this.';
  if (message.includes('device_')) return 'The other device could not do that.';
  return message || 'That did not work.';
}
