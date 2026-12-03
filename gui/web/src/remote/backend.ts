/**
 * Everything the Remote screen asks for, behind one interface: the engine
 * API, or a fake that lives in this page for the demo (`?mock=1`).
 */
import { api } from '../api/client';
import { isMock } from '../api/config';
import type { CreatedToken, IntegrationToken, RemoteInfo, RemoteSession, TokenScope } from '../api/types';
import { mockBackend } from './mock';

export interface RemoteBackend {
  /* the link and the devices that joined through it */
  remote(signal?: AbortSignal): Promise<RemoteInfo>;
  /** On: network access comes on with it and a fresh link is drawn. Off: every device is signed out. */
  setSync(enabled: boolean, addr?: string): Promise<RemoteInfo>;
  /** A new link. The old one stops working and every connected device is signed out. */
  newLink(): Promise<RemoteInfo>;
  devices(signal?: AbortSignal): Promise<RemoteSession[]>;
  revoke(sessionId: string): Promise<unknown>;
  revokeAll(): Promise<unknown>;

  /* network access for other apps */
  /** `keep`: access stays on while the link is off, and comes back after a restart. Left out, that setting is not touched. */
  setLan(enabled: boolean, addr?: string, keep?: boolean): Promise<RemoteInfo>;
  tokens(signal?: AbortSignal): Promise<IntegrationToken[]>;
  /** The answer carries the secret, this once. */
  createToken(label: string, scopes: TokenScope[]): Promise<CreatedToken>;
  revokeToken(tokenId: string): Promise<unknown>;
}

const live: RemoteBackend = {
  remote: (signal) => api.remote(signal),
  setSync: (enabled, addr) => api.setSync(enabled, addr),
  newLink: () => api.newLink(),
  devices: (signal) => api.remoteSessions(signal),
  revoke: (id) => api.revokeSession(id),
  revokeAll: () => api.revokeAllSessions(),

  setLan: (enabled, addr, keep) => api.setLan(enabled, addr, keep),
  tokens: (signal) => api.remoteTokens(signal),
  createToken: (label, scopes) => api.createToken(label, scopes),
  revokeToken: (id) => api.revokeToken(id),
};

export const remoteHost: RemoteBackend = isMock ? mockBackend : live;
