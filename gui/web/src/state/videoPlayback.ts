/**
 * Podcast episodes as YouTube videos, wired to the app: the switch of
 * state/videoSwitch.ts with the engine, the store and the notices behind it.
 *
 * While an episode plays as its video the engine is paused and its reports
 * are held back (like the browser output, state/playerLocal.ts), so the
 * store shows the video: the transport, the seek bar and the ±10 s buttons
 * all reach YouTube's player through `videoPlayer`. The video keeps its own
 * position (saved on the computer, per Deezer user) and resumes a few seconds
 * before it; Deezer's audio progress is never written from it. A video
 * watched to the end marks the episode as listened.
 */
import { useSyncExternalStore } from 'react';
import { api } from '../api/client';
import { isMock } from '../api/config';
import { videoApi } from '../api/podcastVideo';
import { getTrack, putTrack } from '../data/catalog';
import { toTrack } from '../data/map';
import { mockQueueEpisode, mockQueueStep } from './playerMock';
import { notify } from './notice';
import { getOutputMode } from './output';
import type { PlaybackActions } from './playerLocal';
import { onHeldState, setEngineMuted } from './playerLive';
import { isDevice } from './role';
import { store } from './store';
import type { EpisodeVideo, VideoRef, VideoView } from './videoSwitch';
import { createVideoSwitch } from './videoSwitch';

/** The player the video hands back to: the engine's, set by state/player.ts. */
let audioBackend: () => PlaybackActions = () => {
  throw new Error('videoPlayback: no audio backend');
};
/** Another device of the owner's is in control (state/playerRemote.ts), set by state/player.ts. */
let remoteInControl: () => boolean = () => false;

export function setVideoBackends(audio: () => PlaybackActions, remote: () => boolean): void {
  audioBackend = audio;
  remoteInControl = remote;
}

const episodeRef = (ref: VideoRef) => ({ kind: 'episode' as const, id: ref.id, label: ref.label, durationMs: ref.durationMs });

export const video = createVideoSwitch({
  allowed: () => !isDevice() && !remoteInControl() && (isMock || getOutputMode() !== 'local'),
  lookup: (id) => videoApi.episode(id),
  setUseAudio: (id, on) => videoApi.setUseAudio(id, on),
  setLink: (id, link) => videoApi.setLink(id, link),
  quietEngine: () => {
    if (isMock) return false;
    const playing = store.get().playing;
    if (playing) api.command('pause').catch(() => undefined);
    // The engine's queue stays in view: it is the show the video goes on with.
    setEngineMuted(true, true);
    return playing;
  },
  queueEpisode: (ref) => {
    if (isMock) return mockQueueEpisode(ref.id);
    api.play({ episodeId: ref.id, durationMs: ref.durationMs ?? 0, queueOnly: true }).catch(() => undefined);
  },
  step: async (to) => {
    if (isMock) return mockQueueStep(to);
    const answer = await api.queueStep(to);
    if (!answer.moved || !answer.track) return null;
    const track = toTrack(answer.track);
    return { id: track.id, episode: track.kind === 'episode', label: track.artistName || 'Podcast', durationMs: track.duration * 1000 };
  },
  playRow: (row) => audioBackend().playTrack(row.id),
  pauseEngine: () => {
    if (!isMock) api.command('pause').catch(() => undefined);
  },
  now: () => Date.now(),
  restoreEngine: () => {
    // The demo player has no reports to bring back: it shows its queue's track again.
    if (isMock) {
      const { queue, index } = store.get();
      store.set({ currentId: queue[index] ?? '', playing: false, status: 'paused' });
    }
    else setEngineMuted(false);
  },
  playAudio: (ref) => audioBackend().play(episodeRef(ref)),
  patch: (p) => store.set(p),
  state: () => store.get(),
  showEpisode: (ref, match: EpisodeVideo) => {
    const known = getTrack(ref.id);
    const has = known.id === ref.id && known.title !== 'Unknown track';
    putTrack({
      id: ref.id,
      title: match.episode?.title || (has ? known.title : match.title),
      artistId: '',
      artistName: match.episode?.show || ref.label,
      albumTitle: '',
      duration: (match.episode?.durationMs ?? ref.durationMs ?? 0) / 1000,
      cover: match.episode?.artworkUrl || (has ? known.cover : ''),
      kind: 'episode',
    });
  },
  notify,
  markPlayed: (id) => void videoApi.markPlayed(id),
  savePosition: (id, videoId, sec) => void videoApi.savePosition(id, videoId, sec),
  clearPosition: (id) => void videoApi.clearPosition(id),
});

export const videoActive = (): boolean => video.active();

// The engine's reports while they are held back: its audio must not play under the video.
onHeldState((state) => {
  if (video.active()) video.onEngineReport(state.state);
});

// Closing the window: the last few seconds since the periodic save (best effort).
if (typeof window !== 'undefined') window.addEventListener('pagehide', () => video.flush());

/** The episode playing as its video, or null. */
export const useVideo = (): VideoView | null => useSyncExternalStore(video.subscribe, video.current);

/**
 * The player while a video plays. What starts something else leaves the
 * video first; the queue's own controls go to the engine as they are.
 */
export const videoPlayer: PlaybackActions = {
  tickMs: 500,
  toggle: () => video.toggle(),
  // Next and previous go through the show's queue: an episode with a video plays as it, any other row as audio.
  next: () => void video.next(),
  prev: () => void video.prev(),
  seek: (seconds) => video.seek(seconds),
  tick: () => video.tick(),
  playQueue: (ids, startIndex, source) => {
    video.leave();
    audioBackend().playQueue(ids, startIndex, source);
  },
  playTrack: (id) => {
    video.leave();
    audioBackend().playTrack(id);
  },
  play: (ref) => {
    video.leave();
    audioBackend().play(ref);
  },
  clearUpNext: () => audioBackend().clearUpNext(),
  moveQueue: (from, to) => audioBackend().moveQueue(from, to),
  loadMore: () => audioBackend().loadMore(),
  setVolume: (volume) => video.setVolume(volume),
  toggleShuffle: () => audioBackend().toggleShuffle(),
  toggleRepeat: () => audioBackend().toggleRepeat(),
};
