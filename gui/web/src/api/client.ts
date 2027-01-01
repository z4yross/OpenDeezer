/** Typed client for the local engine API (docs/web-api.md). */
import type { BlockArt, BlockChange, BlockGenre, BlockKind, BlockOptions } from '../data/blocklist';
import type { TrackVersions, VersionMode, VersionReplace, VersionsChange } from '../data/versions';
import { apiBase } from './config';
import { ApiError, createHttp } from './http';
import { getToken } from './token';
import type {
  ApiCharts,
  ApiAlbumFacts,
  ApiAmbient,
  ApiArtistPage,
  ApiDevices,
  ApiDiscord,
  ApiDownloadSummary,
  ApiEpisode,
  ApiEpisodeMark,
  ApiEpisodeProgress,
  ApiEq,
  ApiEqPatch,
  ApiHistoryEntry,
  ApiHistoryStats,
  ApiHome,
  ApiLyrics,
  ApiMix,
  ApiMixes,
  ApiPlayerState,
  ApiPodcastNextUp,
  ApiPrivate,
  ApiSpotifyStatus,
  CreatedToken,
  IntegrationToken,
  JoinAnswer,
  RemoteInfo,
  RemoteSession,
  SessionInfo,
  SseTicket,
  StreamQuality,
  StreamUrl,
  TokenScope,
  ApiPlaylist,
  ApiPodcast,
  ApiPodcastPage,
  ApiQueue,
  ApiQueueMore,
  ApiQueueStep,
  ApiSearch,
  ApiSettings,
  ApiSnapshot,
  ApiTrack,
  AuthStatus,
  MixMode,
  PlayRequest,
  QueueStepTo,
  Profile,
  RepeatMode,
  WebLoginStatus,
} from './types';

export { ApiError, errorText, isAbort } from './http';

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

  /* web session (a device that joined through the link; the desktop UI on loopback has none) */
  /** Asked for before every event-stream connection, by every client. */
  sseTicket: (signal?: AbortSignal) => request<SseTicket>('/sse-ticket', { method: 'POST', signal }),
  /** Join with the secret from the link on the computer. The key goes into the request body and nowhere else. */
  join: (key: string) => post<JoinAnswer>('/sync/join', { key }),
  session: (signal?: AbortSignal) => get<SessionInfo>('/session', signal),
  endSession: () => request<{ ok: boolean }>('/session', { method: 'DELETE' }),

  /* the remote (desktop UI only; a device gets 403) */
  remote: (signal?: AbortSignal) => get<RemoteInfo>('/remote', signal),
  /** `keep` makes access come back on after a restart; left out, the setting is not touched. */
  setLan: (enabled: boolean, addr?: string, keep?: boolean) =>
    post<RemoteInfo>('/remote/lan', { enabled, ...(addr ? { addr } : {}), ...(keep === undefined ? {} : { keep }) }),
  /** Switch the join link on or off. On draws a fresh link; off signs every device out. */
  setSync: (enabled: boolean, addr?: string) => post<RemoteInfo>('/remote/sync', { enabled, ...(addr ? { addr } : {}) }),
  /** A new link: the old one stops working and every connected device is signed out. */
  newLink: () => post<RemoteInfo>('/remote/sync/regenerate'),
  remoteSessions: async (signal?: AbortSignal) =>
    list((await get<{ sessions: RemoteSession[] | null }>('/remote/sessions', signal)).sessions),
  revokeSession: (sessionId: string) => request<{ ok: boolean }>(`/remote/sessions/${id(sessionId)}`, { method: 'DELETE' }),
  revokeAllSessions: () => request<{ revoked: number }>('/remote/sessions', { method: 'DELETE' }),

  /* integration tokens (desktop UI only) */
  remoteTokens: async (signal?: AbortSignal) =>
    list((await get<{ tokens: IntegrationToken[] | null }>('/remote/tokens', signal)).tokens),
  /** The answer carries the secret, once. Hand it to the screen and keep it nowhere. */
  createToken: (label: string, scopes: TokenScope[]) => post<CreatedToken>('/remote/tokens', { label, scopes }),
  revokeToken: (tokenId: string) => request<{ ok: boolean }>(`/remote/tokens/${id(tokenId)}`, { method: 'DELETE' }),

  /* audio for other devices */
  /** A signed URL for one track, valid 6 hours, for a player that cannot send headers. */
  streamUrl: (trackId: string, q?: StreamQuality) => post<StreamUrl>('/stream-url', q ? { trackId, q } : { trackId }),

  /* auth */
  /** The ARL goes into the request body and nowhere else. */
  login: (arl: string) => post<AuthStatus>('/auth/login', { arl }),
  logout: () => post<AuthStatus>('/auth/logout'),
  /** Deezer Family profiles (desktop UI only); empty for an account without any. */
  profiles: async (signal?: AbortSignal) => list((await get<{ profiles: Profile[] | null }>('/auth/profiles', signal)).profiles),
  /** An account change on the engine: playback stops and the queue is dropped. */
  switchProfile: (profileId: string) => post<AuthStatus>('/auth/profile', { id: profileId }),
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
  /** Shows and episodes that match. An engine from before episode search sends no `episodes`. */
  searchPodcasts: async (q: string, signal?: AbortSignal) => {
    const found = await get<{ podcasts: ApiPodcast[] | null; episodes?: ApiEpisode[] | null }>(`/search/podcasts?q=${id(q)}`, signal);
    return { podcasts: list(found.podcasts), episodes: list(found.episodes) };
  },
  albumTracks: async (albumId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/album/${id(albumId)}`, signal)).tracks),
  playlistTracks: async (playlistId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/playlist/${id(playlistId)}`, signal)).tracks),
  artist: (artistId: string, signal?: AbortSignal) => get<ApiArtistPage>(`/artist/${id(artistId)}`, signal),
  artistTop: async (artistId: string, signal?: AbortSignal) =>
    list((await get<{ tracks: ApiTrack[] | null }>(`/artist/${id(artistId)}/top`, signal)).tracks),
  podcast: (podcastId: string, signal?: AbortSignal) => get<ApiPodcastPage>(`/podcast/${id(podcastId)}`, signal),
  popularPodcasts: async (signal?: AbortSignal) =>
    list((await get<{ podcasts: ApiPodcast[] | null }>('/podcasts/popular', signal)).podcasts),
  latestEpisodes: async (signal?: AbortSignal) =>
    list((await get<{ episodes: ApiEpisode[] | null }>('/podcasts/latest', signal)).episodes),
  podcastProgress: async (signal?: AbortSignal) =>
    list((await get<{ progress: ApiEpisodeProgress[] | null }>('/podcasts/progress', signal)).progress),
  podcastNextUp: async (signal?: AbortSignal) =>
    list((await get<{ nextUp: ApiPodcastNextUp[] | null }>('/podcasts/next-up', signal)).nextUp),
  podcastMarks: async (signal?: AbortSignal) =>
    list((await get<{ marks: ApiEpisodeMark[] | null }>('/podcasts/marks', signal)).marks),
  setEpisodePlayed: (episodeId: string, played: boolean) =>
    request<{ ok: boolean }>(`/podcasts/episodes/${id(episodeId)}/played`, { method: played ? 'PUT' : 'DELETE' }),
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
  /** A listener's pick: queued behind the picks already waiting, played at once only when nothing is on. */
  queueRequest: (tracks: Pick<ApiTrack, 'id'>[]) => post<ApiQueue>('/queue/add', { tracks, request: true }),
  queueJump: (index: number) => post<ApiQueue>('/queue/jump', { index }),
  /** Move the row at `from` to `to`; the cursor follows the playing row. */
  queueMove: (from: number, to: number) => post<ApiQueue>('/queue/move', { from, to }),
  queue: (signal?: AbortSignal) => get<ApiQueue>('/queue', signal),
  /** The next batch of an endless queue (Flow, a mix), now. Answers once the engine has fetched it. */
  queueMore: () => post<ApiQueueMore>('/queue/more'),
  /** Move the cursor without playing anything (an episode's video goes on with the next row). */
  queueStep: (to: QueueStepTo) => post<ApiQueueStep>('/queue/step', { to }),

  /* the "Not for me" list (docs/web-api.md); every change answers with the list */
  blocklist: (signal?: AbortSignal) => get<BlockChange>('/blocklist', signal),
  /** `skip: false` leaves the engine's playing track alone (this browser plays the music itself). */
  blockAdd: (kind: BlockKind, entryId: string, name: string, skip: boolean, art: BlockArt = {}) =>
    post<BlockChange>('/blocklist', { kind, id: entryId, name, skip, subtitle: art.subtitle ?? '', image: art.image ?? '' }),
  /** Deezer's genres to pick from, with their pictures. */
  blockGenres: async (signal?: AbortSignal) => list((await get<{ genres: BlockGenre[] | null }>('/blocklist/genres', signal)).genres),
  blockRemove: (kind: BlockKind, entryId: string) => request<BlockChange>(`/blocklist/${kind}/${id(entryId)}`, { method: 'DELETE' }),
  blockSetEnabled: (kind: BlockKind, entryId: string, enabled: boolean) =>
    request<BlockChange>(`/blocklist/${kind}/${id(entryId)}`, { method: 'PATCH', body: { enabled } }),
  /** Every entry of a kind; with "", every entry. */
  blockSetAllEnabled: (kind: BlockKind | '', enabled: boolean) =>
    request<BlockChange>('/blocklist', { method: 'PATCH', body: kind ? { kind, enabled } : { enabled } }),
  /** What could be blocked for a track: itself, its artists, the genres of its album. */
  blockOptions: (trackId: string, signal?: AbortSignal) => get<BlockOptions>(`/blocklist/options/${id(trackId)}`, signal),
  /** Which of these tracks are blocked now. For a queue this browser keeps itself. */
  blockCheck: async (trackIds: string[]) => list((await post<{ blocked: string[] | null }>('/blocklist/check', { trackIds })).blocked),

  /* versions: which recording of a song Flow and the mixes send; every change answers with the list */
  versions: (signal?: AbortSignal) => get<VersionsChange>('/versions', signal),
  /** `preferId` absent: the track itself. */
  /**
   * `replace`: answer the recording the new preference plays instead of `trackId`; with "engine" the
   * engine's playing track, when it is `trackId`, is swapped for it too.
   */
  versionsAdd: (trackId: string, mode: VersionMode, preferId?: string, replace?: VersionReplace) =>
    post<VersionsChange>('/versions', { trackId, mode, ...(preferId ? { preferId } : {}), ...(replace ? { replace } : {}) }),
  versionsSetEnabled: (entryId: string, enabled: boolean) => request<VersionsChange>(`/versions/${id(entryId)}`, { method: 'PATCH', body: { enabled } }),
  versionsRemove: (entryId: string) => request<VersionsChange>(`/versions/${id(entryId)}`, { method: 'DELETE' }),
  /** What the engine makes of a track; with `candidates`, its other recordings found by search. */
  trackVersions: (trackId: string, candidates: boolean, signal?: AbortSignal) =>
    get<TrackVersions>(`/tracks/${id(trackId)}/versions${candidates ? '' : '?candidates=0'}`, signal),

  /** Release date, record label, genres and a Wikipedia line about the track's album; empty when unknown. */
  albumFacts: (trackId: string, signal?: AbortSignal) => get<ApiAlbumFacts>(`/tracks/${id(trackId)}/album-facts`, signal),

  /* audio and settings */
  devices: (signal?: AbortSignal) => get<ApiDevices>('/audio/devices', signal),
  settings: (signal?: AbortSignal) => get<ApiSettings>('/settings', signal),
  patchSettings: (patch: Partial<ApiSettings>) => request<ApiSettings>('/settings', { method: 'PATCH', body: patch }),
  eq: (signal?: AbortSignal) => get<ApiEq>('/eq', signal),
  patchEq: (patch: ApiEqPatch) => request<ApiEq>('/eq', { method: 'PATCH', body: patch }),
  /** Discord Rich Presence (desktop UI only; a device gets 403). */
  discord: (signal?: AbortSignal) => get<ApiDiscord>('/discord', signal),
  setDiscord: (enabled: boolean) => request<ApiDiscord>('/discord', { method: 'PATCH', body: { enabled } }),
  /** Ambient lights: the colours of the cover on the owner's lights, through Home Assistant (desktop UI only). */
  ambient: (signal?: AbortSignal) => get<ApiAmbient>('/ambient', signal),
  setAmbient: (enabled: boolean) => request<ApiAmbient>('/ambient', { method: 'PATCH', body: { enabled } }),

  /* varied Flow, private mode, Spotify import (desktop UI only; a device gets 403) */
  mixes: (signal?: AbortSignal) => get<ApiMixes>('/mixes', signal),
  mixCreate: (mix: Omit<ApiMix, 'id'>) => post<ApiMix>('/mixes', mix),
  mixUpdate: (mixId: string, mix: Omit<ApiMix, 'id'>) => request<ApiMix>(`/mixes/${id(mixId)}`, { method: 'PUT', body: mix }),
  /** The mode alone: what a joined device may also change, once the mix plays (and it may start any of them). */
  mixSetMode: (mixId: string, mode: MixMode) => request<{ id: string; mode: MixMode }>(`/mixes/${id(mixId)}/mode`, { method: 'PUT', body: { mode } }),
  mixDelete: (mixId: string) => request<{ ok: boolean }>(`/mixes/${id(mixId)}`, { method: 'DELETE' }),
  mixProfile: (profileId: string, patch: { label?: string; hidden?: boolean }) =>
    request<ApiMixes>(`/mixes/profiles/${id(profileId)}`, { method: 'PATCH', body: patch }),
  privateMode: (signal?: AbortSignal) => get<ApiPrivate>('/private', signal),
  setPrivateMode: (on: boolean) => request<ApiPrivate>('/private', { method: 'PUT', body: { on } }),
  spotifyStatus: (signal?: AbortSignal) => get<ApiSpotifyStatus>('/spotify/import', signal),
  spotifyStart: () => post<{ authorizeUrl: string }>('/spotify/import', {}),
  spotifyCancel: () => request<ApiSpotifyStatus>('/spotify/import', { method: 'DELETE' }),
};
