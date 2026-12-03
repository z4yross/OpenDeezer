/**
 * A fake party for the demo (`?mock=1`): one party kept in this page, seen
 * either as the host or as the guest "Juli". Nothing here talks to an engine,
 * and nothing is played. Two invented friends vote now and then so the lists
 * move, and the refusals a real host gives (limit reached, duplicate, a lone
 * skip vote, the skip cooldown) are reproduced so their messages can be seen.
 */
import type { PartyHandlers } from '../api/events';
import { ApiError } from '../api/http';
import type {
  IntegrationToken,
  LanRestore,
  PartyBan,
  PartyEndReason,
  PartyEntry,
  PartyInfo,
  PartyRules,
  PartySkip,
  PartySnapshot,
  PartyTrack,
  RemoteInfo,
  RemoteSession,
} from '../api/types';
import { tracks } from '../data/mock';
import type { PartyBackend } from './backend';
import { MAX_TOKENS, cleanLabel } from './tokens';

type Viewer = 'host' | 'guest';

const ME = 'g1';
const LAN_PORT = 7655;
const SKIP_COOLDOWN_S = 30;

const catalogue: PartyTrack[] = tracks.map((t) => ({
  id: t.id,
  title: t.title,
  artist: t.artistName,
  album: t.albumTitle,
  coverUrl: t.cover,
  durationSec: t.duration,
}));
const trackOf = (id: string) => catalogue.find((t) => t.id === id) ?? catalogue[0];

interface Guest {
  id: string;
  nick: string;
  present: boolean;
}

interface Entry {
  id: string;
  track: PartyTrack;
  proposerId: string;
  votes: Record<string, number>;
  createdAt: number;
}

const defaultRules = (): PartyRules => ({
  takeTurns: true,
  votes: true,
  voteSkip: true,
  voteSkipThreshold: 0.5,
  voteSkipMinVotes: 2,
  flowFill: true,
  maxPendingPerGuest: 3,
  noDuplicateInPool: true,
  noRepeatWithin: 10,
  keepProposalsOnLeave: false,
});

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

const state = {
  active: true,
  name: 'Saturday night (demo)',
  code: 'DEMO42',
  createdAt: Date.now(),
  version: 1,
  rules: defaultRules(),
  guests: [] as Guest[],
  entries: [] as Entry[],
  now: null as null | { entry: Entry; fromFlow: boolean; startedAt: number },
  skips: new Set<string>(),
  skipBlockedUntil: 0,
  failed: [] as { entry: Entry; at: number }[],
  banned: [] as PartyBan[],
  /** How many entries from the top keep their place whatever the votes say (the pinned one, and what the host moved). */
  fixed: 1,
  joined: true,
  /** The demo guest was blocked: joining again is refused until the host lifts it. */
  meBanned: false,
  nick: 'Juli',
  lan: { enabled: demoRestore === '', addr: demoRestore === '' ? '192.168.1.20' : '10.8.0.3', keep: true },
  /** Why access is not back after the "restart" the demo was opened with; cleared by the first change. */
  restore: demoRestore,
  /** Connections for other apps. Like the engine, the demo keeps no secret. */
  tokens: [] as IntegrationToken[],
  pairing: { active: false, code: '', expiresAt: 0 },
  devices: [] as RemoteSession[],
  seq: 0,
};

const iso = (ms: number) => new Date(ms).toISOString();
const nickOf = (id: string) => (id === 'host' ? 'Host' : (state.guests.find((g) => g.id === id)?.nick ?? 'Someone'));

function entry(trackIndex: number, proposerId: string, votes: Record<string, number> = {}): Entry {
  state.seq += 1;
  return { id: `e${state.seq}`, track: catalogue[trackIndex % catalogue.length], proposerId, votes, createdAt: Date.now() + state.seq };
}

function seed(): void {
  state.guests = [
    { id: ME, nick: state.nick, present: true },
    { id: 'g2', nick: 'Santi', present: true },
    { id: 'g3', nick: 'Cami', present: false },
  ];
  state.entries = [entry(3, ME), entry(7, 'g2', { g3: 1, [ME]: 1 }), entry(11, 'g3', { g2: 1 }), entry(14, ME)];
  state.now = { entry: entry(0, 'g2'), fromFlow: false, startedAt: Date.now() };
  state.failed = [{ entry: entry(19, 'g3'), at: Date.now() - 90_000 }];
  state.skips.clear();
  state.devices = [
    {
      id: 'd1',
      role: 'host',
      nick: '',
      partyId: '',
      createdAt: iso(Date.now() - 3 * 86_400_000),
      expiresAt: iso(Date.now() + 27 * 86_400_000),
      lastSeen: iso(Date.now() - 240_000),
      remoteIp: '192.168.1.34',
      current: false,
      label: 'Chrome on Android',
    },
  ];
  state.tokens = [
    {
      id: 't1',
      label: 'Home Assistant',
      scopes: ['control', 'stream'],
      createdAt: iso(Date.now() - 12 * 86_400_000),
      lastSeen: iso(Date.now() - 45_000),
    },
    { id: 't2', label: 'Kitchen display', scopes: ['control'], createdAt: iso(Date.now() - 2 * 86_400_000), lastSeen: null },
  ];
}
seed();
// Nothing is paired while access is off.
if (demoRestore) state.devices = [];

const score = (e: Entry) => Object.values(e.votes).reduce((sum, v) => sum + v, 0);

/** The first entry is the pinned one; the rest follow the votes, oldest first among equals. */
function ordered(): Entry[] {
  const keep = Math.max(1, state.fixed);
  const top = state.entries.slice(0, keep);
  const rest = state.entries.slice(keep);
  if (!state.rules.votes) return [...top, ...rest];
  return [...top, ...rest.sort((a, b) => score(b) - score(a) || a.createdAt - b.createdAt)];
}

/** Take an entry out of the list, keeping the host's fixed order above it intact. */
function drop(target: Entry): void {
  const list = ordered();
  const at = list.indexOf(target);
  if (at < 0) return;
  if (at < state.fixed) state.fixed = Math.max(1, state.fixed - 1);
  state.entries = list.filter((e) => e !== target);
}

function skipTally(viewerId: string): { skip: PartySkip; voted: boolean } {
  const present = state.guests.filter((g) => g.present).length;
  const needed = Math.min(Math.max(state.rules.voteSkipMinVotes, Math.ceil(present * state.rules.voteSkipThreshold)), Math.max(present, 1));
  return {
    skip: { enabled: state.rules.voteSkip, votes: state.skips.size, needed, present, passed: false },
    voted: state.skips.has(viewerId),
  };
}

function snapshot(viewer: Viewer): PartySnapshot {
  const id = viewer === 'host' ? 'host' : ME;
  const pendingOf = (guestId: string) => state.entries.filter((e) => e.proposerId === guestId).length;
  const { skip, voted } = skipTally(id);
  const max = state.rules.maxPendingPerGuest;
  const entries: PartyEntry[] = ordered().map((e, i) => ({
    id: e.id,
    position: i,
    track: e.track,
    proposerId: e.proposerId,
    proposerNick: nickOf(e.proposerId),
    score: score(e),
    upvotes: Object.values(e.votes).filter((v) => v > 0).length,
    downvotes: Object.values(e.votes).filter((v) => v < 0).length,
    createdAt: iso(e.createdAt),
    pinned: i === 0,
    yours: e.proposerId === id,
    yourVote: e.votes[id] ?? 0,
  }));
  return {
    partyId: 'demo',
    name: state.name,
    createdAt: iso(state.createdAt),
    version: state.version,
    ended: !state.active,
    rules: { ...state.rules },
    nowPlaying: state.now && {
      entryId: state.now.entry.id,
      playId: state.now.entry.id,
      track: state.now.entry.track,
      proposerId: state.now.fromFlow ? '' : state.now.entry.proposerId,
      proposerNick: state.now.fromFlow ? '' : nickOf(state.now.entry.proposerId),
      fromFlow: state.now.fromFlow,
      startedAt: iso(state.now.startedAt),
    },
    entries,
    guests: state.guests.map((g) => ({ id: g.id, nick: g.nick, present: g.present, pending: pendingOf(g.id), you: g.id === id })),
    skip,
    needsFlow: false,
    you: {
      id,
      nick: viewer === 'host' ? 'Host' : state.nick,
      isHost: viewer === 'host',
      pending: pendingOf(id),
      maxPending: max,
      canPropose: viewer === 'host' || max === 0 || pendingOf(id) < max,
      skipVoted: voted,
    },
    failed: state.failed.map((f) => ({
      entryId: f.entry.id,
      track: f.entry.track,
      proposerId: f.entry.proposerId,
      proposerNick: nickOf(f.entry.proposerId),
      at: iso(f.at),
    })),
  };
}

/* ---------- subscribers ---------- */

const subscribers = new Set<{ viewer: Viewer; handlers: PartyHandlers }>();

function publish(): void {
  state.version += 1;
  for (const sub of subscribers) {
    if (!state.active || (sub.viewer === 'guest' && !state.joined)) continue;
    sub.handlers.onParty(snapshot(sub.viewer));
  }
}

function endFor(test: (viewer: Viewer) => boolean, reason: PartyEndReason): void {
  for (const sub of [...subscribers]) {
    if (!test(sub.viewer)) continue;
    subscribers.delete(sub);
    sub.handlers.onEnd(reason);
  }
}

/** The next entry starts "playing": the demo has no audio, so this is only the list moving on. */
function advance(): void {
  const next = ordered()[0];
  if (next) {
    drop(next);
    state.now = { entry: next, fromFlow: false, startedAt: Date.now() };
  } else {
    state.now = { entry: entry(Math.floor(Math.random() * catalogue.length), 'host'), fromFlow: true, startedAt: Date.now() };
  }
  state.skips.clear();
}

function skipPassed(): void {
  advance();
  state.skipBlockedUntil = Date.now() + SKIP_COOLDOWN_S * 1000;
  publish();
}

// The invented friends: a vote every few seconds, and the list moves on once in a while.
let beat = 0;
window.setInterval(() => {
  if (!state.active || subscribers.size === 0) return;
  beat += 1;
  if (beat % 9 === 0) advance();
  else {
    const pool = ordered().slice(1);
    const target = pool[Math.floor(Math.random() * pool.length)];
    const voter = beat % 2 ? 'g2' : 'g3';
    if (!target || target.proposerId === voter || !state.guests.some((g) => g.id === voter)) return;
    target.votes[voter] = target.votes[voter] ? 0 : 1;
  }
  publish();
}, 5000);

/* ---------- the backend ---------- */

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

const refuse = (status: number, code: string, reason = '', retryAfter = 0) => new ApiError(status, code, '', { reason, retryAfter });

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

/** Made up on the spot and never stored, like the real one. Not a working credential. */
function demoSecret(): string {
  const letters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
  let secret = 'odt_demo';
  while (secret.length < 47) secret += letters[Math.floor(Math.random() * letters.length)];
  return secret;
}

function partyInfo(): PartyInfo {
  const lan = lanInfo();
  return {
    active: state.active,
    party: state.active ? snapshot('host') : null,
    join: state.active ? { code: state.code, url: lan.enabled ? `${lan.url}/join#code=${state.code}` : '', qr: '' } : null,
    lan,
    banned: [...state.banned],
  };
}

function remoteInfo(): RemoteInfo {
  const lan = lanInfo();
  const on = state.pairing.active && state.pairing.expiresAt > Date.now() && lan.enabled;
  return {
    lan,
    pairing: {
      active: on,
      code: on ? state.pairing.code : '',
      expiresAt: on ? iso(state.pairing.expiresAt) : '',
      url: on ? `${lan.url}/remote#code=${state.pairing.code}` : '',
      qr: '',
    },
    devices: state.devices.length,
    tokens: state.tokens.length,
  };
}

function need(viewer: Viewer): void {
  if (!state.active) throw refuse(410, 'ended');
  if (viewer === 'guest' && !state.joined) throw refuse(401, 'invalid_session');
}

function find(entryId: string): Entry {
  const found = state.entries.find((e) => e.id === entryId);
  if (!found) throw refuse(404, 'not_found');
  return found;
}

function removeGuest(guestId: string, banned: boolean): PartySnapshot {
  need('host');
  if (!state.guests.some((g) => g.id === guestId)) throw refuse(404, 'not_found');
  const nick = nickOf(guestId);
  state.guests = state.guests.filter((g) => g.id !== guestId);
  const [pinned] = ordered();
  for (const e of ordered()) if (e.proposerId === guestId && e !== pinned) drop(e);
  state.skips.delete(guestId);
  if (banned) {
    state.seq += 1;
    state.banned.push({ id: `b${state.seq}`, address: `192.168.1.${60 + state.banned.length}`, nick });
  }
  if (guestId === ME) {
    state.joined = false;
    if (banned) state.meBanned = true;
    endFor((viewer) => viewer === 'guest', banned ? 'banned' : 'kicked');
  }
  publish();
  return snapshot('host');
}

export function mockBackend(viewer: Viewer): PartyBackend {
  const id = viewer === 'host' ? 'host' : ME;
  const changed = (): PartySnapshot => {
    publish();
    return snapshot(viewer);
  };
  return {
    info: () => later(partyInfo),
    create: (name, rules) =>
      later(() => {
        if (state.active) throw refuse(409, 'party_exists');
        state.active = true;
        state.name = `${name.trim() || 'Party'} (demo)`;
        state.rules = { ...defaultRules(), ...rules };
        state.createdAt = Date.now();
        state.banned = [];
        state.meBanned = false;
        state.fixed = 1;
        state.joined = true;
        seed();
        return partyInfo();
      }),
    end: () =>
      later(() => {
        state.active = false;
        state.entries = [];
        state.now = null;
        endFor(() => true, 'ended');
        return partyInfo();
      }),
    patchRules: (patch) =>
      later(() => {
        need('host');
        state.rules = { ...state.rules, ...patch };
        publish();
        return { ...state.rules };
      }),
    kick: (guestId) => later(() => removeGuest(guestId, false)),
    ban: (guestId) => later(() => removeGuest(guestId, true)),
    unban: (banId) =>
      later(() => {
        need('host');
        const ban = state.banned.find((b) => b.id === banId);
        if (!ban) throw refuse(404, 'no_such_ban');
        state.banned = state.banned.filter((b) => b !== ban);
        if (ban.nick === state.nick) state.meBanned = false;
        return partyInfo();
      }),
    removeEntry: (entryId) =>
      later(() => {
        need('host');
        drop(find(entryId));
        return changed();
      }),
    moveEntry: (entryId, index) =>
      later(() => {
        need('host');
        const target = find(entryId);
        const list = ordered();
        // As the engine does it: the pinned entry stays at 0, nothing goes above it, and the
        // moved entry with everything above it keeps its place whatever the votes say.
        if (list[0] === target) throw refuse(403, 'not_allowed');
        const rest = list.filter((e) => e !== target);
        const at = Math.max(1, Math.min(index, rest.length));
        rest.splice(at, 0, target);
        state.entries = rest;
        state.fixed = at + 1;
        return changed();
      }),
    promote: (entryId) =>
      later(() => {
        need('host');
        const target = find(entryId);
        state.entries = [target, ...ordered().filter((e) => e !== target)];
        state.fixed = Math.max(1, state.fixed);
        return changed();
      }),

    remote: () => later(remoteInfo),
    setLan: (enabled, addr, keep) =>
      later(() => {
        // Turning access off clears "keep it on": what was turned off stays off.
        state.lan = { enabled, addr: addr ?? state.lan.addr, keep: enabled ? (keep ?? state.lan.keep) : false };
        state.restore = '';
        if (!enabled) {
          state.pairing.active = false;
          state.devices = [];
        }
        return remoteInfo();
      }),
    startPairing: () =>
      later(() => {
        state.pairing = { active: true, code: String(100000 + Math.floor(Math.random() * 900000)), expiresAt: Date.now() + 300_000 };
        return remoteInfo();
      }),
    cancelPairing: () =>
      later(() => {
        state.pairing.active = false;
        return remoteInfo();
      }),
    devices: () => later(() => [...state.devices]),
    revoke: (sessionId) =>
      later(() => {
        state.devices = state.devices.filter((d) => d.id !== sessionId);
        return { ok: true };
      }),
    revokeAll: () =>
      later(() => {
        const revoked = state.devices.length;
        state.devices = [];
        return { revoked };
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
        return { ...token, token: demoSecret() };
      }),
    revokeToken: (tokenId) =>
      later(() => {
        if (!state.tokens.some((t) => t.id === tokenId)) throw refuse(404, 'no_such_token');
        state.tokens = state.tokens.filter((t) => t.id !== tokenId);
        return { ok: true };
      }),

    resume: () => later(() => (state.active && state.joined ? snapshot('guest') : null)),
    join: (code, nick) =>
      later(() => {
        if (!state.active || code.trim().toUpperCase() !== state.code) throw refuse(401, 'invalid_code');
        if (state.meBanned) throw refuse(403, 'banned');
        const name = nick.trim();
        if (!name || name.length > 24) throw refuse(400, 'invalid_nick');
        state.nick = name;
        state.joined = true;
        state.guests = [{ id: ME, nick: name, present: true }, ...state.guests.filter((g) => g.id !== ME)];
        publish();
        return snapshot('guest');
      }),
    leave: () =>
      later(() => {
        if (!state.joined) return;
        state.joined = false;
        state.guests = state.guests.filter((g) => g.id !== ME);
        for (const e of ordered()) if (e.proposerId === ME) drop(e);
        publish();
      }),
    search: (q) =>
      later(() => {
        need(viewer);
        const text = q.trim().toLowerCase();
        return catalogue.filter((t) => t.title.toLowerCase().includes(text) || t.artist.toLowerCase().includes(text)).slice(0, 12);
      }),
    propose: (trackId) =>
      later(() => {
        need(viewer);
        const max = state.rules.maxPendingPerGuest;
        if (viewer === 'guest' && max > 0 && state.entries.filter((e) => e.proposerId === id).length >= max) {
          throw refuse(409, 'limit_reached');
        }
        if (state.rules.noDuplicateInPool && (state.now?.entry.track.id === trackId || state.entries.some((e) => e.track.id === trackId))) {
          throw refuse(409, 'duplicate');
        }
        state.seq += 1;
        state.entries.push({ id: `e${state.seq}`, track: trackOf(trackId), proposerId: id, votes: {}, createdAt: Date.now() });
        return changed();
      }),
    withdraw: (entryId) =>
      later(() => {
        need(viewer);
        const target = find(entryId);
        if (target.proposerId !== id || ordered()[0] === target) throw refuse(403, 'not_allowed');
        drop(target);
        return changed();
      }),
    vote: (entryId, value) =>
      later(() => {
        need(viewer);
        find(entryId).votes[id] = value;
        return changed();
      }),
    skip: () =>
      later(() => {
        need(viewer);
        const wait = Math.ceil((state.skipBlockedUntil - Date.now()) / 1000);
        if (wait > 0) throw refuse(429, 'skip_cooldown', '', wait);
        if (!state.rules.voteSkip) throw refuse(403, 'not_allowed', 'vote_skip_disabled');
        if (state.guests.filter((g) => g.present).length < 2 && state.rules.voteSkipMinVotes > 1) {
          throw refuse(403, 'not_allowed', 'not_enough_guests');
        }
        state.skips.add(id);
        const { skip } = skipTally(id);
        if (skip.votes >= skip.needed) {
          skipPassed();
          return { ...skip, passed: true };
        }
        publish();
        // A friend agrees a few seconds later, so the demo shows a vote that passes.
        window.setTimeout(() => {
          if (state.skips.has(id) && state.guests.some((g) => g.id === 'g2' && g.present)) skipPassed();
        }, 4000);
        return skip;
      }),

    follow(handlers) {
      const sub = { viewer, handlers };
      const timer = window.setTimeout(() => {
        if (!state.active || (viewer === 'guest' && !state.joined)) return handlers.onEnd(state.active ? '' : 'ended');
        subscribers.add(sub);
        handlers.onParty(snapshot(viewer));
      }, 60);
      return () => {
        window.clearTimeout(timer);
        subscribers.delete(sub);
      };
    },
  };
}
