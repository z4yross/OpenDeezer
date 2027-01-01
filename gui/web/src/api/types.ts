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
  /** The varied-Flow lane a queued row came from ("Techno"); absent otherwise. */
  lane?: string;
  /** "episode" for a podcast episode (a show's queue); absent for a song. */
  kind?: 'episode';
}

export interface ApiAlbum {
  id: string;
  name: string;
  artists: ApiArtistRef[] | null;
  artworkUrl: string;
}

/** GET /api/tracks/{id}/album-facts: every field but `genres` is left out when unknown. */
export interface ApiAlbumFacts {
  albumId?: string;
  title?: string;
  artist?: string;
  /** Deezer's record_type: "album", "ep", "single", "compile". */
  recordType?: string;
  /** YYYY-MM-DD. */
  releaseDate?: string;
  label?: string;
  tracks?: number;
  durationSec?: number;
  fans?: number;
  genres: string[];
  /** One remarkable sentence of the album's Wikipedia article, and that article. */
  funFact?: string;
  funFactUrl?: string;
  /** `funFact` and up to two more sentences of the same opening; newer engines only. */
  funFacts?: string[];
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
  /** Set (and only then sent) for a show Deezer has disabled: it has no episodes. */
  unavailable?: boolean;
  /** Followers on Deezer; sent when Deezer gives it (search does). A popularity figure: ranks search results, never shown. */
  nbFans?: number;
}

/** GET /api/podcast/{id}. */
export interface ApiPodcastPage {
  podcast: ApiPodcast;
  /** False for a show Deezer has disabled. */
  available: boolean;
  /** For a disabled show: an available show of the same title, its likely new feed. */
  replacement?: ApiPodcast;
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

/** GET /api/podcasts/next-up: the episode to go on with in one followed show. */
export interface ApiPodcastNextUp {
  podcastId: string;
  episode: ApiEpisode;
  /** resume: half heard; next: after the last one heard; latest: nothing heard yet; waiting: all heard. */
  state: 'resume' | 'next' | 'latest' | 'waiting';
  positionMs: number;
}

/** Where this machine stands in an episode (GET /api/podcasts/marks), never written to Deezer. */
export interface ApiEpisodeMark {
  episodeId: string;
  positionMs: number;
  durationMs: number;
  played: boolean;
  /** Marked played or unplayed by hand: wins over Deezer's bookmark. */
  override: boolean;
}

export interface ApiAccount {
  userId: string;
  name: string;
  offer: string;
  canHq: boolean;
  canHifi: boolean;
  premium: boolean;
  loggedIn: boolean;
  /** The account has Deezer Family profiles to switch between; `userId` and `name` are the active one's. */
  family?: boolean;
}

/** One Deezer Family profile the engine can act as (`GET /api/auth/profiles`, desktop UI only). */
export interface Profile {
  id: string;
  name: string;
  /** Avatar URL; '' when the member has none. */
  picture: string;
  kid: boolean;
  /** The plan's owner. */
  admin: boolean;
  /** The profile the engine is acting as. */
  current: boolean;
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
 * `available` is false in a browser, on a joined device and under `--serve`.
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
  /** Changes when the "Not for me" list changes; 0 while signed out. Absent on an older engine. */
  blocklistVersion?: number;
  /** Private mode. Absent on an older engine. */
  private?: ApiPrivate;
  /** Changes when the saved mixes change; absent while signed out. */
  mixesVersion?: number;
  sleep: ApiSleep;
  error: string;
}

/** Where the queue came from when that origin goes on by itself (Flow, a mix). */
export interface ApiQueueSource {
  kind: 'flow' | 'mix_track' | 'mix_artist' | 'flow_lanes' | '';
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

/** Where POST /api/queue/step moves the cursor: next-unheard goes past podcast episodes already heard. */
export type QueueStepTo = 'next' | 'prev' | 'next-unheard';

/** POST /api/queue/step: the cursor moved (or not) and nothing plays. */
export interface ApiQueueStep {
  moved: boolean;
  index: number;
  track: ApiTrack | null;
}

/** GET /api/state: everything the event stream carries, in one document. */
export interface ApiSnapshot {
  auth: AuthStatus;
  queue: ApiQueue;
  state: ApiPlayerState;
  /** Engines with the ambient lights switch only. */
  ambient?: ApiAmbient;
}

/** POST /api/player/play. Exactly one source. */
export interface PlayRequest {
  trackId?: string;
  albumId?: string;
  playlistId?: string;
  mixTrackId?: string;
  mixArtistId?: string;
  /** A saved varied Flow (GET /api/mixes). */
  mixId?: string;
  flow?: boolean;
  tracks?: Pick<ApiTrack, 'id'>[];
  episodeId?: string;
  durationMs?: number;
  index?: number;
  /** With episodeId: load the show as the queue, on the episode, and play nothing (it plays as its video). */
  queueOnly?: boolean;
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
  /** Who answered: Deezer, or LRCLIB when Deezer had none or only unsynced lyrics. Older engines leave it out. */
  source?: 'deezer' | 'lrclib';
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
  /** Left out for a device that joined through the link. */
  downloadDir?: string;
  /** Left out for a device that joined through the link. */
  audioDevice?: string;
  /** Lyrics from LRCLIB when Deezer has none or only unsynced ones. Older engines leave it out. */
  lyricsFallback?: boolean;
  /** Beat-matched transitions between consecutive tracks. Older engines leave it out. */
  automix?: boolean;
  /** False where the engine does not offer Automix (Android). Older engines leave it out. */
  automixAvailable?: boolean;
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

/** GET/PATCH /api/discord: the Discord Rich Presence switch (desktop UI only). */
export interface ApiDiscord {
  enabled: boolean;
  /** A Discord application id is known; without one nothing is shown on Discord. */
  configured: boolean;
}

/**
 * GET/PATCH /api/ambient, the "ambient" event and the `ambient` key of GET /api/state: the ambient lights switch.
 * While it is on the engine publishes the inks of the playing cover, and the Home Assistant integration puts them on
 * the owner's lights.
 */
export interface ApiAmbient {
  enabled: boolean;
  /** The track the inks belong to; "" while idle. */
  trackId: string;
  /** Three "#rrggbb" colours; empty while off and until the first cover has been read. */
  inks: string[];
}

/* ---------- varied Flow, private mode, Spotify import (desktop UI only) ---------- */

export interface ApiMixSeed {
  id: string;
  name: string;
}

export type MixLaneKind = 'flow' | 'profile' | 'seeds';

/** Comfy: mostly what the listener knows. Discover: new music, minus what is kept already. */
export type MixMode = 'comfy' | 'discover';

export interface ApiMixLane {
  id?: string;
  kind: MixLaneKind;
  label: string;
  profileId?: string;
  artists?: ApiMixSeed[];
  tracks?: ApiMixSeed[];
  /** 1..10; absent is 1. */
  weight?: number;
}

export interface ApiMix {
  id: string;
  name: string;
  lanes: ApiMixLane[];
  /** false: plays are not reported to Deezer nor written to the history. */
  learn: boolean;
  /** How familiar the mix plays (docs/flow-modes.md). Absent is 'discover' (older engines, older requests). */
  mode?: MixMode;
  createdAt?: string;
  updatedAt?: string;
}

export interface ApiMixProfile {
  id: string;
  name: string;
  picture: string;
  label: string;
  hidden: boolean;
}

export interface ApiMixImport {
  source: string;
  at: string;
  lanes: ApiMixLane[] | null;
  artists: number;
  tracks: number;
  unmatched: number;
}

/** GET /api/mixes. */
export interface ApiMixes {
  version: number;
  mixes: ApiMix[] | null;
  profiles: ApiMixProfile[] | null;
  suggestion: ApiMix | null;
  import: ApiMixImport | null;
  /** How the lanes of the mix the queue plays are doing; null when it plays none. Absent from older engines. */
  playing?: ApiMixPlaying | null;
}

export type MixLaneState = 'idle' | 'loading' | 'ok' | 'empty' | 'filtered' | 'repeats' | 'failed';

/** One lane of the playing mix: its last fetch and what waits in it. */
export interface ApiMixLaneStatus {
  id: string;
  label: string;
  state: MixLaneState;
  /** Tracks the last fetch returned. */
  fetched: number;
  /** Of those, left by "not for me" and the versions preference. */
  kept: number;
  /** Of those, new to the mix. */
  added: number;
  /** Tracks waiting in the lane for the next refills. */
  waiting: number;
  /** 0 (strict) to 3: how far the mode's rules gave way because the lane had too little. */
  relax?: number;
  error?: string;
  /** RFC 3339: when the last fetch ended. */
  at?: string;
}

export interface ApiMixPlaying {
  mixId: string;
  /** The mode the lanes play in. Absent from older engines. */
  mode?: MixMode;
  lanes: ApiMixLaneStatus[];
}

/** GET/PUT /api/private and PlayerState.private. */
export interface ApiPrivate {
  on: boolean;
  /** Unix ms when it ends; 0 while off. */
  endsAt: number;
  /** The queue plays a mix saved with "learn" off. */
  noLearn: boolean;
}

export type SpotifyState = 'idle' | 'waiting' | 'running' | 'done' | 'error';

/** GET /api/spotify/import. */
export interface ApiSpotifyStatus {
  configured: boolean;
  state: SpotifyState;
  done: number;
  total: number;
  error?: string;
  redirectUri: string;
}

/* ---------- web sessions and the remote ---------- */

/** POST /api/sse-ticket: single use, 30 s. Every client needs one per stream connection, the desktop UI included. */
export interface SseTicket {
  ticket?: string;
  expiresAt?: string;
}

/** Returned once by /api/sync/join; `token` is sent back in `X-OpenDeezer-Session`. */
export interface JoinAnswer {
  token: string;
  role: 'device';
  expiresAt: string;
  /** The name the engine keeps for this device. */
  label: string;
}

/** GET /api/session. `host` is the desktop UI itself; everything that joined through the link is a `device`. */
export interface SessionInfo {
  role: 'host' | 'device';
  local: boolean;
  /** Devices only: the name the engine keeps for this one. */
  label?: string;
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

/** The link a device joins through. `url` and `qr` are "" while it is off. */
export interface SyncInfo {
  enabled: boolean;
  /** `http://<lan-ip>:<port>/join#k=<secret>`. Whoever has it can join: shown and copied, never logged or stored. */
  url: string;
  /** PNG data URL of the same link. */
  qr: string;
}

export interface RemoteInfo {
  lan: LanInfo;
  sync: SyncInfo;
  /** Connected devices. */
  devices: number;
  /** Integration tokens. */
  tokens?: number;
}

/** What an integration token may do: `control` sees and drives the player, `stream` fetches audio. */
export type TokenScope = 'control' | 'stream' | 'library';

/** A long-lived credential of another program (Home Assistant). The secret is not part of it. */
export interface IntegrationToken {
  id: string;
  /** Text chosen when it was created; cleaned by the engine, 40 characters at most. */
  label: string;
  scopes: TokenScope[] | null;
  createdAt: string;
  /** RFC 3339 once it has been used. */
  lastSeen: string | null;
  /** The program holds an event stream open right now (it is running). In the list only; older engines leave it out. */
  connected?: boolean;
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
  role: 'device';
  /** A name read off the device's browser, or one it sent when joining. Text chosen by the device. */
  label?: string;
  createdAt: string;
  expiresAt: string;
  lastSeen: string;
  remoteIp: string;
  current: boolean;
}
