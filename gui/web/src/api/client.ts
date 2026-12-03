/** Typed client for the local engine API (docs/web-api.md). */
import { apiBase } from './config';
import { ApiError, SESSION_HEADER, createHttp } from './http';
import { getToken } from './token';
import type {
  ApiCharts,
  ApiArtistPage,
  ApiDevices,
  ApiDownloadSummary,
  ApiEpisode,
  ApiEpisodeProgress,
  ApiEq,
  ApiEqPatch,
  ApiHistoryEntry,
  ApiHistoryStats,
  ApiHome,
  ApiLyrics,
  ApiPlayerState,
  CreatedToken,
  IntegrationToken,
  PartyInfo,
  PartyRules,
  PartySkip,
  PartySnapshot,
  PartyTrack,
  RemoteInfo,
  RemoteSession,
  SessionInfo,
  SseTicket,
  StreamQuality,
  StreamUrl,
  TokenScope,
  WebSessionToken,
  ApiPlaylist,
  ApiPodcast,
  ApiQueue,
  ApiQueueMore,
  ApiSearch,
  ApiSettings,
  ApiSnapshot,
  ApiTrack,
  AuthStatus,
  PlayRequest,
  RepeatMode,
  WebLoginStatus,
} from './types';

export { ApiError, isAbort } from './http';

/** Called with every failed call; the session uses it to notice a lost session or a lost engine. */
let onError: (error: ApiError) => void = () => {};
export function setErrorListener(listener: (error: ApiError) => void): void {
  onError = listener;
}

export const http = createHttp(
  apiBase,
  (url, init) => fetch(url, init),
  (error) => onError(error),
  getToken,
);
const { request } = http;

const get = <T>(path: string, signal?: AbortSignal) => request<T>(path, { signal });
const post = <T>(path: string, body?: unknown) => request<T>(path, { method: 'POST', body });
const id = encodeURIComponent;
const list = <T>(items: T[] | null | undefined): T[] => items ?? [];

export const api = {
  /* state */
  snapshot: (signal?: AbortSignal) => get<ApiSnapshot>('/state', signal),
  version: (signal?: AbortSignal) => get<{ version: string }>('/version', signal),

  /* web session (remote devices and party guests; the desktop UI on loopback has none) */
  /** Asked for before every event-stream connection, by every client. */
  sseTicket: (signal?: AbortSignal) => request<SseTicket>('/sse-ticket', { method: 'POST', signal }),
  pair: (code: string, name?: string) => post<WebSessionToken>('/pair', name ? { code, name } : { code }),
  session: (signal?: AbortSignal) => get<SessionInfo>('/session', signal),
  endSession: () => request<{ ok: boolean }>('/session', { method: 'DELETE' }),
  /** End the session of a token this page has already let go of. */
  endSessionOf: (token: string) => request<{ ok: boolean }>('/session', { method: 'DELETE', headers: { [SESSION_HEADER]: token } }),

  /* remote control (host) */
  remote: (signal?: AbortSignal) => get<RemoteInfo>('/remote', signal),
  /** `keep` (desktop UI only) makes access come back on after a restart; left out, the setting is not touched. */
  setLan: (enabled: boolean, addr?: string, keep?: boolean) =>
    post<RemoteInfo>('/remote/lan', { enabled, ...(addr ? { addr } : {}), ...(keep === undefined ? {} : { keep }) }),
  startPairing: () => post<RemoteInfo>('/remote/pairing'),
  cancelPairing: () => request<RemoteInfo>('/remote/pairing', { method: 'DELETE' }),
  remoteSessions: async (signal?: AbortSignal) =>
    list((await get<{ sessions: RemoteSession[] | null }>('/remote/sessions', signal)).sessions),
  revokeSession: (sessionId: string) => request<{ ok: boolean }>(`/remote/sessions/${id(sessionId)}`, { method: 'DELETE' }),
  revokeAllSessions: () => request<{ revoked: number }>('/remote/sessions', { method: 'DELETE' }),

  /* integration tokens (desktop UI only; a paired device gets 403 local_only) */
  remoteTokens: async (signal?: AbortSignal) =>
    list((await get<{ tokens: IntegrationToken[] | null }>('/remote/tokens', signal)).tokens),
  /** The answer carries the secret, once. Hand it to the screen and keep it nowhere. */
  createToken: (label: string, scopes: TokenScope[]) => post<CreatedToken>('/remote/tokens', { label, scopes }),
  revokeToken: (tokenId: string) => request<{ ok: boolean }>(`/remote/tokens/${id(tokenId)}`, { method: 'DELETE' }),

  /* audio for other devices */
  /** A signed URL for one track, valid 6 hours, for a player that cannot send headers. */
  streamUrl: (trackId: string, q?: StreamQuality) => post<StreamUrl>('/stream-url', q ? { trackId, q } : { trackId }),

  /* party: host */
  party: (signal?: AbortSignal) => get<PartyInfo>('/party', signal),
  createParty: (body: { name?: string; rules?: Partial<PartyRules> } = {}) => post<PartyInfo>('/party', body),
  endParty: () => request<PartyInfo>('/party', { method: 'DELETE' }),
  partyRules: (signal?: AbortSignal) => get<PartyRules>('/party/rules', signal),
  patchPartyRules: (patch: Partial<PartyRules>) => request<PartyRules>('/party/rules', { method: 'PATCH', body: patch }),
  kickGuest: (guestId: string) => post<PartySnapshot>(`/party/guests/${id(guestId)}/kick`),
  banGuest: (guestId: string) => post<PartySnapshot>(`/party/guests/${id(guestId)}/ban`),
  unbanGuest: (banId: string) => request<PartyInfo>(`/party/bans/${id(banId)}`, { method: 'DELETE' }),
  removePartyEntry: (entryId: string) => request<PartySnapshot>(`/party/entries/${id(entryId)}`, { method: 'DELETE' }),
  movePartyEntry: (entryId: string, index: number) => post<PartySnapshot>(`/party/entries/${id(entryId)}/move`, { index }),
  promotePartyEntry: (entryId: string) => post<PartySnapshot>(`/party/entries/${id(entryId)}/promote`),

  /* party: guests (the host may call these too) */
  joinParty: (code: string, nick: string) => post<WebSessionToken & { nick: string; partyId: string; party: PartySnapshot }>('/party/join', { code, nick }),
  partySnapshot: (signal?: AbortSignal) => get<PartySnapshot>('/party/snapshot', signal),
  partySearch: async (q: string, signal?: AbortSignal) =>
    list((await get<{ tracks: PartyTrack[] | null }>(`/party/search?q=${id(q)}`, signal)).tracks),
  propose: (trackId: string) => post<{ entryId: string; party: PartySnapshot }>('/party/proposals', { trackId }),
  withdrawProposal: (entryId: string) => request<PartySnapshot>(`/party/proposals/${id(entryId)}`, { method: 'DELETE' }),
  votePartyEntry: (entryId: string, value: -1 | 0 | 1) => post<PartySnapshot>(`/party/entries/${id(entryId)}/vote`, { value }),
  voteSkip: () => post<PartySkip>('/party/skip'),

  /* auth */
  /** The ARL goes into the request body and nowhere else. */
  login: (arl: string) => post<AuthStatus>('/auth/login', { arl }),
  logout: () => post<AuthStatus>('/auth/logout'),
  /** The desktop app's Deezer sign-in window; a successful sign-in arrives as an `auth` event. */
  webLogin: (signal?: AbortSignal) => get<WebLoginStatus>('/auth/web-login', signal),
  startWebLogin: () => post<WebLoginStatus>('/auth/web-login'),
  cancelWebLogin: () => request<WebLoginStatus>('/auth/web-login', { method: 'DELETE' }),

  /* browse */
  home: (signal?: AbortSignal) => get<ApiHome>('/home', signal),
  charts: (signal?: AbortSignal) => get<ApiCharts>('/charts', signal),
  /* Track lists that play nothing: what the browser player queues (state/playerLocal.ts). */
  flow: async (signal?: AbortSignal) => list((await get<{ tracks: ApiTrack[] | null }>('/flow', signal)).tracks),
  mixTrack: async (trackId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/mix/track/${id(trackId)}`, signal)).tracks),
  mixArtist: async (artistId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/mix/artist/${id(artistId)}`, signal)).tracks),
  search: (q: string, signal?: AbortSignal) => get<ApiSearch>(`/search?q=${id(q)}`, signal),
  searchPodcasts: async (q: string, signal?: AbortSignal) =>
    list((await get<{ podcasts: ApiPodcast[] | null }>(`/search/podcasts?q=${id(q)}`, signal)).podcasts),
  albumTracks: async (albumId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/album/${id(albumId)}`, signal)).tracks),
  playlistTracks: async (playlistId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/playlist/${id(playlistId)}`, signal)).tracks),
  artist: (artistId: string, signal?: AbortSignal) => get<ApiArtistPage>(`/artist/${id(artistId)}`, signal),
  artistTop: async (artistId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/artist/${id(artistId)}/top`, signal)).tracks),
  podcast: async (podcastId: string, signal?: AbortSignal) =>
    (await get<{ podcast: ApiPodcast }>(`/podcast/${id(podcastId)}`, signal)).podcast,
  popularPodcasts: async (signal?: AbortSignal) =>
    list((await get<{ podcasts: ApiPodcast[] | null }>('/podcasts/popular', signal)).podcasts),
  latestEpisodes: async (signal?: AbortSignal) =>
    list((await get<{ episodes: ApiEpisode[] | null }>('/podcasts/latest', signal)).episodes),
  podcastProgress: async (signal?: AbortSignal) =>
    list((await get<{ progress: ApiEpisodeProgress[] | null }>('/podcasts/progress', signal)).progress),
  podcastEpisodes: async (podcastId: string, signal?: AbortSignal) =>
    list((await get<{ episodes: ApiEpisode[] | null }>(`/podcast/${id(podcastId)}/episodes`, signal)).episodes),
  lyrics: (trackId: string, signal?: AbortSignal) => get<ApiLyrics>(`/lyrics/${id(trackId)}`, signal),

  /* library */
  likedTracks: async (signal?: AbortSignal) => list((await get<{ tracks: ApiTrack[] | null }>('/library/tracks', signal)).tracks),
  likedIds: async (signal?: AbortSignal) => list((await get<{ ids: string[] | null }>('/library/track-ids', signal)).ids),
  playlists: async (signal?: AbortSignal) =>
    list((await get<{ playlists: ApiPlaylist[] | null }>('/library/playlists', signal)).playlists),
  setLiked: (trackId: string, liked: boolean) =>
    request<{ ok: boolean }>(`/library/tracks/${id(trackId)}`, { method: liked ? 'PUT' : 'DELETE' }),
  followedPodcasts: async (signal?: AbortSignal) =>
    list((await get<{ podcasts: ApiPodcast[] | null }>('/library/podcasts', signal)).podcasts),
  setPodcastFollowed: (podcastId: string, followed: boolean) =>
    request<{ ok: boolean }>(`/library/podcasts/${id(podcastId)}`, { method: followed ? 'PUT' : 'DELETE' }),

  /* history */
  history: async (limit: number, signal?: AbortSignal) =>
    list((await get<{ entries: ApiHistoryEntry[] | null }>(`/history?limit=${limit}`, signal)).entries),
  historyStats: (days: number, signal?: AbortSignal) => get<ApiHistoryStats>(`/history/stats?days=${days}`, signal),

  /* downloads (each call returns when the download has finished) */
  downloadTrack: (trackId: string) => post<{ path: string }>(`/downloads/track/${id(trackId)}`),
  downloadAlbum: (albumId: string) => post<ApiDownloadSummary>(`/downloads/album/${id(albumId)}`),
  downloadPlaylist: (playlistId: string) => post<ApiDownloadSummary>(`/downloads/playlist/${id(playlistId)}`),

  /* player (every command answers with the fresh state) */
  play: (body: PlayRequest) => post<ApiPlayerState>('/player/play', body),
  command: (name: 'pause' | 'resume' | 'toggle' | 'stop' | 'next' | 'prev') => post<ApiPlayerState>(`/player/${name}`),
  seek: (positionMs: number) => post<ApiPlayerState>('/player/seek', { positionMs }),
  volume: (volume: number) => post<ApiPlayerState>('/player/volume', { volume }),
  shuffle: (on: boolean) => post<ApiPlayerState>('/player/shuffle', { on }),
  repeat: (mode: RepeatMode) => post<ApiPlayerState>('/player/repeat', { mode }),
  sleep: (minutes: number) => post<ApiPlayerState>('/player/sleep', { minutes }),
  cancelSleep: () => request<ApiPlayerState>('/player/sleep', { method: 'DELETE' }),

  /* queue (every mutation answers with the fresh queue) */
  queueSet: (tracks: Pick<ApiTrack, 'id'>[], index: number) =>
    request<ApiQueue>('/queue', { method: 'PUT', body: { tracks, index } }),
  queueAdd: (tracks: Pick<ApiTrack, 'id'>[], next: boolean) => post<ApiQueue>('/queue/add', { tracks, next }),
  queueJump: (index: number) => post<ApiQueue>('/queue/jump', { index }),
  /** The next batch of an endless queue (Flow, a mix), now. Answers once the engine has fetched it. */
  queueMore: () => post<ApiQueueMore>('/queue/more'),

  /* audio and settings */
  devices: (signal?: AbortSignal) => get<ApiDevices>('/audio/devices', signal),
  settings: (signal?: AbortSignal) => get<ApiSettings>('/settings', signal),
  patchSettings: (patch: Partial<ApiSettings>) => request<ApiSettings>('/settings', { method: 'PATCH', body: patch }),
  eq: (signal?: AbortSignal) => get<ApiEq>('/eq', signal),
  patchEq: (patch: ApiEqPatch) => request<ApiEq>('/eq', { method: 'PATCH', body: patch }),
};
