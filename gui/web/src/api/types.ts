/** Wire shapes of the local engine API. They mirror docs/web-api.md field for field. */

export interface ApiArtistRef {
  id: string;
  name: string;
}

export interface ApiTrack {
  id: string;
  name: string;
  durationMs: number;
  artists: ApiArtistRef[] | null;
  artistLine: string;
  artistId?: string;
  albumName: string;
  artworkUrl: string;
  explicit: boolean;
}

export interface ApiAlbum {
  id: string;
  name: string;
  artists: ApiArtistRef[] | null;
  artworkUrl: string;
}

export interface ApiArtist {
  id: string;
  name: string;
  artworkUrl: string;
  /** Popularity figure. Never shown: the product only shows the listener's own numbers. */
  nbFans: number;
}

export interface ApiPlaylist {
  id: string;
  name: string;
  owner: string;
  trackCount: number;
  artworkUrl: string;
}

export interface ApiPodcast {
  id: string;
  name: string;
  description: string;
  artworkUrl: string;
  episodeCount: number;
}

export interface ApiEpisode {
  id: string;
  title: string;
  description: string;
  artworkUrl: string;
  durationMs: number;
  releaseDate: string;
  podcastName: string;
  /** Only where the source names the show (latest, progress). */
  podcastId?: string;
}

/** Where the account stopped in an episode it started. */
export interface ApiEpisodeProgress {
  episode: ApiEpisode;
  positionMs: number;
  played: boolean;
}

export interface ApiAccount {
  userId: string;
  name: string;
  offer: string;
  canHq: boolean;
  canHifi: boolean;
  premium: boolean;
  loggedIn: boolean;
}

import type { LoginErrorKind } from './http';

export type { LoginErrorKind };

export interface AuthStatus {
  loggedIn: boolean;
  loggingIn: boolean;
  account: ApiAccount | null;
  loginError: LoginErrorKind;
}

/**
 * /api/auth/web-login: the desktop app's window with Deezer's own sign-in page.
 * `available` is false in a browser, on a paired phone and under `--serve`.
 */
export interface WebLoginStatus {
  available: boolean;
  /** `open`: the window is showing. `signing_in`: it is done and the engine is signing in. */
  state: 'idle' | 'open' | 'signing_in';
  /** Why the last attempt ended without a session; '' after a cancel. */
  error: '' | 'timeout' | 'failed' | Exclude<LoginErrorKind, ''>;
}

export type PlaybackStatus = 'stopped' | 'loading' | 'playing' | 'paused' | 'error';
export type RepeatMode = 'off' | 'all' | 'one';

export interface ApiSleep {
  active: boolean;
  endOfTrack: boolean;
  remainingMs: number;
}

export interface ApiPlayerState {
  state: PlaybackStatus;
  positionMs: number;
  durationMs: number;
  volume: number;
  format: string;
  formatLabel: string;
  isPreview: boolean;
  repeat: RepeatMode;
  shuffle: boolean;
  track: ApiTrack | null;
  kind: 'track' | 'episode' | '';
  queueIndex: number;
  queueLength: number;
  queueVersion: number;
  sleep: ApiSleep;
  error: string;
}

/** Where the queue came from when that origin goes on by itself (Flow, a mix). */
export interface ApiQueueSource {
  kind: 'flow' | 'mix_track' | 'mix_artist' | '';
  id?: string;
  endless: boolean;
}

export interface ApiQueue {
  version: number;
  index: number;
  tracks: ApiTrack[] | null;
  /** Absent on an engine older than endless sources. */
  source?: ApiQueueSource;
}

/** POST /api/queue/more. `reason` says why nothing was added ("" when something was). */
export interface ApiQueueMore {
  added: number;
  reason: '' | 'not_endless' | 'unavailable' | 'full' | 'wait' | 'nothing_new' | 'failed' | 'changed';
  retryAfterMs: number;
  queue: ApiQueue;
}

/** GET /api/state: everything the event stream carries, in one document. */
export interface ApiSnapshot {
  auth: AuthStatus;
  queue: ApiQueue;
  state: ApiPlayerState;
}

/** POST /api/player/play. Exactly one source. */
export interface PlayRequest {
  trackId?: string;
  albumId?: string;
  playlistId?: string;
  mixTrackId?: string;
  mixArtistId?: string;
  flow?: boolean;
  tracks?: Pick<ApiTrack, 'id'>[];
  episodeId?: string;
  durationMs?: number;
  index?: number;
}

export interface ApiHome {
  topTracks: ApiTrack[] | null;
  topAlbums: ApiAlbum[] | null;
  playlists: ApiPlaylist[] | null;
}

export interface ApiCharts {
  tracks: ApiTrack[] | null;
  albums: ApiAlbum[] | null;
  artists: ApiArtist[] | null;
  playlists: ApiPlaylist[] | null;
}

export interface ApiSearch {
  tracks: ApiTrack[] | null;
  albums: ApiAlbum[] | null;
  artists: ApiArtist[] | null;
  playlists: ApiPlaylist[] | null;
}

export interface ApiArtistPage {
  artist: ApiArtist;
  top: ApiTrack[] | null;
  albums: ApiAlbum[] | null;
  related: ApiArtist[] | null;
}

export interface ApiLyrics {
  plain: string;
  synced: { timeMs: number; text: string }[] | null;
  isSynced: boolean;
}

export interface ApiHistoryEntry {
  trackId: string;
  title: string;
  artist: string;
  album?: string;
  kind?: 'track' | 'episode' | '';
  /** Unix seconds. */
  startedAt: number;
  durationPlayedSec: number;
}

export interface ApiHistoryStats {
  topTracks: { trackId: string; title: string; artist: string; plays: number; totalSec: number }[] | null;
  topArtists: { artist: string; plays: number; totalSec: number }[] | null;
  totalSeconds: number;
}

export interface ApiDownloadSummary {
  saved: number;
  failed: number;
  dir: string;
  error: string;
}

export interface ApiDevices {
  devices: { id: string; name: string; isDefault: boolean }[] | null;
  /** "" means the system default. */
  current: string;
}

export interface ApiSettings {
  quality: number;
  replayGain: boolean;
  gapless: boolean;
  crossfadeMs: number;
  adsDisabled: boolean;
  mediaCacheMb: number;
  downloadDir: string;
  audioDevice: string;
}

export interface ApiEq {
  enabled: boolean;
  mono: boolean;
  preampDb: number;
  gainsDb: number[] | null;
  preset: string;
  /** Band centre frequencies in Hz. */
  bands: number[] | null;
  presets: string[] | null;
}

export interface ApiEqPatch {
  enabled?: boolean;
  mono?: boolean;
  preampDb?: number;
  gainsDb?: number[];
  preset?: string;
  band?: { index: number; gainDb: number };
}

/* ---------- web sessions, remote control, party ---------- */

/** POST /api/sse-ticket: single use, 30 s. Every client needs one per stream connection, the desktop UI included. */
export interface SseTicket {
  ticket?: string;
  expiresAt?: string;
}

/** Returned once by /api/pair and /api/party/join; sent back in `X-OpenDeezer-Session`. */
export interface WebSessionToken {
  token: string;
  role: 'host' | 'guest';
  expiresAt: string;
  /** /api/pair only: the name the engine keeps for this device. */
  label?: string;
}

export interface SessionInfo {
  role: 'host' | 'guest';
  local: boolean;
  nick?: string;
  partyId?: string;
}

/** Why network access is not back after a restart although "keep it on" is set. */
export type LanRestore = 'pending' | 'address_missing' | 'address_unknown' | 'failed';

export interface LanInfo {
  enabled: boolean;
  /** What the listener is bound to, `ip:port`; "" when off. */
  addr: string;
  /** The advertised address, a bare IP; "" when off. Absent on an older engine. */
  host?: string;
  /** 0 when off. Absent on an older engine. */
  port?: number;
  url: string;
  /** Bare IPs. */
  candidates: string[] | null;
  /** A sentence from the engine; absent unless there is something to say. */
  error?: string;
  /** The bare IP remembered with `keep`; "" when keep is off. */
  keepAddr?: string;
  /** Present only while `keep` is set and access did not come back at startup. */
  restore?: LanRestore;
  /** Persisted "keep access on after a restart". Only the desktop UI can set it; turning LAN off clears it. */
  keep?: boolean;
}

export interface RemoteInfo {
  lan: LanInfo;
  pairing: { active: boolean; code: string; expiresAt: string; url: string; qr: string };
  /** Paired host sessions. */
  devices: number;
  /** Integration tokens. */
  tokens?: number;
}

/** What an integration token may do: `control` sees and drives the player, `stream` fetches audio. */
export type TokenScope = 'control' | 'stream';

/** A long-lived credential of another program (Home Assistant). The secret is not part of it. */
export interface IntegrationToken {
  id: string;
  /** Text chosen when it was created; cleaned by the engine, 40 characters at most. */
  label: string;
  scopes: TokenScope[] | null;
  createdAt: string;
  /** RFC 3339 once it has been used. */
  lastSeen: string | null;
}

/** The answer to POST /api/remote/tokens: the only time the secret (`odt_...`) is ever sent. */
export interface CreatedToken extends IntegrationToken {
  token: string;
}

/** POST /api/stream-url: a signed address a device that cannot send headers can fetch one track from, for 6 hours. */
export interface StreamUrl {
  url: string;
  path: string;
  expiresAt: string;
  trackId: string;
  /** What will be served: the format asked for, capped by the account. */
  format?: 'MP3_128' | 'MP3_320' | 'FLAC' | (string & {});
  mime?: 'audio/mpeg' | 'audio/flac' | (string & {});
  /** "resolved" when the engine has already resolved this track at that format, "requested" when it is what was asked for. */
  formatSource?: 'requested' | 'resolved';
}

export type StreamQuality = '0' | '1' | '2' | 'mp3_128' | 'mp3_320' | 'flac';

export interface RemoteSession {
  id: string;
  role: 'host' | 'guest';
  /** Name of a paired device: the one it sent when pairing, or one read off its browser. Text chosen by the device. */
  label?: string;
  nick: string;
  partyId: string;
  createdAt: string;
  expiresAt: string;
  lastSeen: string;
  remoteIp: string;
  current: boolean;
}

export interface PartyTrack {
  id: string;
  title: string;
  artist: string;
  album: string;
  coverUrl: string;
  durationSec: number;
}

export interface PartyRules {
  takeTurns: boolean;
  votes: boolean;
  voteSkip: boolean;
  voteSkipThreshold: number;
  voteSkipMinVotes: number;
  flowFill: boolean;
  maxPendingPerGuest: number;
  noDuplicateInPool: boolean;
  noRepeatWithin: number;
  keepProposalsOnLeave: boolean;
}

export interface PartySkip {
  enabled: boolean;
  votes: number;
  needed: number;
  present: number;
  passed: boolean;
}

export interface PartyEntry {
  id: string;
  position: number;
  track: PartyTrack;
  proposerId: string;
  proposerNick: string;
  score: number;
  upvotes: number;
  downvotes: number;
  createdAt: string;
  pinned: boolean;
  yours: boolean;
  yourVote: number;
}

export interface PartySnapshot {
  partyId: string;
  name: string;
  createdAt: string;
  version: number;
  ended: boolean;
  rules: PartyRules;
  nowPlaying: {
    entryId: string;
    playId: string;
    track: PartyTrack;
    proposerId: string;
    proposerNick: string;
    fromFlow: boolean;
    startedAt: string;
  } | null;
  entries: PartyEntry[] | null;
  guests: { id: string; nick: string; present: boolean; pending: number; you: boolean }[] | null;
  skip: PartySkip;
  needsFlow: boolean;
  you: { id: string; nick: string; isHost: boolean; pending: number; maxPending: number; canPropose: boolean; skipVoted: boolean };
  /** Entries dropped because their track could not be played; newest last. */
  failed?: { entryId: string; track: PartyTrack; proposerId: string; proposerNick: string; at: string }[] | null;
}

export interface PartyInfo {
  active: boolean;
  party: PartySnapshot | null;
  join: { code: string; url: string; qr: string } | null;
  lan: LanInfo;
  /** Hosts only. */
  banned: PartyBan[] | null;
}

export interface PartyBan {
  /** Opaque per-party id; what `DELETE /api/party/bans/{id}` takes. */
  id: string;
  address: string;
  /** The guest the ban was issued against. */
  nick: string;
}

/** `event: end` of the party stream: why it is over for this caller. */
export type PartyEndReason = 'ended' | 'kicked' | 'banned' | 'left' | 'revoked' | 'replaced' | 'expired';
