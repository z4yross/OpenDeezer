/**
 * Everything the party and phone screens ask for, behind one interface: the
 * engine API, or a fake that lives in this page for the demo (`?mock=1`).
 */
import { api } from '../api/client';
import { isMock } from '../api/config';
import { followParty } from '../api/events';
import type { PartyHandlers } from '../api/events';
import { clearToken, getToken, saveToken } from '../api/token';
import type { CreatedToken, IntegrationToken, PartyInfo, PartyRules, PartySkip, PartySnapshot, PartyTrack, RemoteInfo, RemoteSession, TokenScope } from '../api/types';
import { mockBackend } from './mock';

export interface PartyBackend {
  /* host: the party */
  info(signal?: AbortSignal): Promise<PartyInfo>;
  create(name: string, rules: Partial<PartyRules>): Promise<PartyInfo>;
  end(): Promise<PartyInfo>;
  patchRules(patch: Partial<PartyRules>): Promise<PartyRules>;
  kick(guestId: string): Promise<PartySnapshot>;
  ban(guestId: string): Promise<PartySnapshot>;
  /** Lift a ban; `banId` is `banned[].id`. */
  unban(banId: string): Promise<PartyInfo>;
  removeEntry(entryId: string): Promise<PartySnapshot>;
  moveEntry(entryId: string, index: number): Promise<PartySnapshot>;
  promote(entryId: string): Promise<PartySnapshot>;

  /* host: network access and paired devices */
  remote(signal?: AbortSignal): Promise<RemoteInfo>;
  /** `keep`: access comes back on after a restart. Left out, that setting is not touched. */
  setLan(enabled: boolean, addr?: string, keep?: boolean): Promise<RemoteInfo>;
  startPairing(): Promise<RemoteInfo>;
  cancelPairing(): Promise<RemoteInfo>;
  devices(signal?: AbortSignal): Promise<RemoteSession[]>;
  revoke(sessionId: string): Promise<unknown>;
  revokeAll(): Promise<unknown>;

  /* host: connections for other apps (the computer itself only) */
  tokens(signal?: AbortSignal): Promise<IntegrationToken[]>;
  /** The answer carries the secret, this once. */
  createToken(label: string, scopes: TokenScope[]): Promise<CreatedToken>;
  revokeToken(tokenId: string): Promise<unknown>;

  /* guest */
  /** The party of the session this tab already holds, or null when it holds none. */
  resume(signal?: AbortSignal): Promise<PartySnapshot | null>;
  join(code: string, nick: string): Promise<PartySnapshot>;
  /** Leave the party and forget the session. Never rejects. */
  leave(): Promise<void>;
  search(q: string, signal?: AbortSignal): Promise<PartyTrack[]>;
  propose(trackId: string): Promise<PartySnapshot>;
  withdraw(entryId: string): Promise<PartySnapshot>;
  vote(entryId: string, value: -1 | 0 | 1): Promise<PartySnapshot>;
  skip(): Promise<PartySkip>;

  /** Live snapshots as this caller sees them. Returns the stop function. */
  follow(handlers: PartyHandlers): () => void;
}

const live: PartyBackend = {
  info: (signal) => api.party(signal),
  create: (name, rules) => api.createParty(name ? { name, rules } : { rules }),
  end: () => api.endParty(),
  patchRules: (patch) => api.patchPartyRules(patch),
  kick: (id) => api.kickGuest(id),
  ban: (id) => api.banGuest(id),
  unban: (id) => api.unbanGuest(id),
  removeEntry: (id) => api.removePartyEntry(id),
  moveEntry: (id, index) => api.movePartyEntry(id, index),
  promote: (id) => api.promotePartyEntry(id),

  remote: (signal) => api.remote(signal),
  setLan: (enabled, addr, keep) => api.setLan(enabled, addr, keep),
  startPairing: () => api.startPairing(),
  cancelPairing: () => api.cancelPairing(),
  devices: (signal) => api.remoteSessions(signal),
  revoke: (id) => api.revokeSession(id),
  revokeAll: () => api.revokeAllSessions(),

  tokens: (signal) => api.remoteTokens(signal),
  createToken: (label, scopes) => api.createToken(label, scopes),
  revokeToken: (id) => api.revokeToken(id),

  resume: (signal) => (getToken() ? api.partySnapshot(signal) : Promise.resolve(null)),
  async join(code, nick) {
    const answer = await api.joinParty(code, nick);
    // sessionStorage: the guest keeps the place across a reload, not after closing the tab.
    saveToken('guest', answer.token);
    return answer.party;
  },
  async leave() {
    // The token is let go of first: a join that happens while the request is
    // on its way stores a new one, which must not be wiped afterwards.
    const token = getToken();
    clearToken();
    if (!token) return;
    try {
      await api.endSessionOf(token);
    } catch {
      // Already over on the host's side, or the host is unreachable.
    }
  },
  search: (q, signal) => api.partySearch(q, signal),
  propose: async (id) => (await api.propose(id)).party,
  withdraw: (id) => api.withdrawProposal(id),
  vote: (id, value) => api.votePartyEntry(id, value),
  skip: () => api.voteSkip(),

  follow: (handlers) => followParty(handlers),
};

/** The backend for a host screen. */
export const hostParty: PartyBackend = isMock ? mockBackend('host') : live;
/** The backend for the guest page. */
export const guestParty: PartyBackend = isMock ? mockBackend('guest') : live;
