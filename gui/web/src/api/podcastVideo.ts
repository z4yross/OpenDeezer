/**
 * Calls of the podcast video feature (docs/web-api.md, "Podcast episodes as
 * YouTube videos"). The engine serves them to the computer's own window
 * only; a joined device gets 403 and plays the audio. The demo data answers
 * with a made-up match, so the feature can be seen without the engine.
 */
import { isMock } from './config';
import { http } from './client';
import type { EpisodeVideo, PodcastVideoStatus } from '../state/videoSwitch';

const id = encodeURIComponent;

/** YouTube's own sample video of the IFrame API docs: embeddable, and what the demo plays. */
export const DEMO_VIDEO_ID = 'M7lc1UVf-VE';

let demoStatus: PodcastVideoStatus = {
  configured: true,
  hasKey: false,
  search: 'web',
  keyFromEnv: false,
  signIn: { available: false, open: false, last: '' },
};
const demoChoices = new Map<string, Partial<EpisodeVideo>>();

function demoMatch(episodeId: string): EpisodeVideo {
  return {
    episodeId,
    configured: demoStatus.configured,
    videoId: demoStatus.configured ? DEMO_VIDEO_ID : '',
    title: 'YouTube Developers Live: Embedded Web Player Customization',
    channel: 'Google for Developers',
    durationSec: 1344,
    confidence: 0.9,
    confident: true,
    source: 'search',
    useAudio: false,
    ...demoChoices.get(episodeId),
  };
}

export const videoApi = {
  status: (signal?: AbortSignal): Promise<PodcastVideoStatus> =>
    isMock ? Promise.resolve(demoStatus) : http.request<PodcastVideoStatus>('/podcasts/video', { signal }),

  /** The optional Data API key; "" removes it (searches go keyless). The answer never carries it. */
  setKey: (apiKey: string): Promise<PodcastVideoStatus> => {
    if (isMock) {
      const hasKey = apiKey.trim() !== '';
      demoStatus = { ...demoStatus, hasKey, search: hasKey ? 'api' : 'web' };
      return Promise.resolve(demoStatus);
    }
    return http.request<PodcastVideoStatus>('/podcasts/video', { method: 'PUT', body: { apiKey } });
  },

  /** Episode videos on or off. */
  setEnabled: (enabled: boolean): Promise<PodcastVideoStatus> => {
    if (isMock) {
      demoStatus = { ...demoStatus, configured: enabled };
      return Promise.resolve(demoStatus);
    }
    return http.request<PodcastVideoStatus>('/podcasts/video', { method: 'PUT', body: { enabled } });
  },

  /** Opens the "Sign in to YouTube" window on the computer. */
  signIn: (): Promise<PodcastVideoStatus> =>
    isMock ? Promise.resolve(demoStatus) : http.request<PodcastVideoStatus>('/podcasts/video/youtube-sign-in', { method: 'POST' }),

  episode: (episodeId: string, signal?: AbortSignal): Promise<EpisodeVideo> =>
    isMock ? Promise.resolve(demoMatch(episodeId)) : http.request<EpisodeVideo>(`/podcasts/episodes/${id(episodeId)}/video`, { signal }),

  /** Deezer's audio (true) or the video (false) for this episode, remembered by the engine. */
  setUseAudio: (episodeId: string, useAudio: boolean): Promise<EpisodeVideo> => {
    if (isMock) {
      demoChoices.set(episodeId, { ...demoChoices.get(episodeId), useAudio });
      return Promise.resolve(demoMatch(episodeId));
    }
    return http.request<EpisodeVideo>(`/podcasts/episodes/${id(episodeId)}/video`, { method: 'PUT', body: { useAudio } });
  },

  /** The right video, as a YouTube link the owner pasted. */
  setLink: (episodeId: string, link: string): Promise<EpisodeVideo> => {
    if (isMock) {
      const m = /(?:v=|youtu\.be\/|embed\/|shorts\/)([\w-]{11})/.exec(link) ?? /^([\w-]{11})$/.exec(link.trim());
      if (!m) return Promise.reject(new Error('Not a YouTube video link'));
      demoChoices.set(episodeId, { videoId: m[1], source: 'link', confident: true, confidence: 1, useAudio: false, title: 'Your video' });
      return Promise.resolve(demoMatch(episodeId));
    }
    return http.request<EpisodeVideo>(`/podcasts/episodes/${id(episodeId)}/video`, { method: 'PUT', body: { link } });
  },

  /** Where the owner is in the episode's video; the engine keeps it per Deezer user. Failures are ignored. */
  savePosition: async (episodeId: string, videoId: string, positionSec: number): Promise<void> => {
    if (isMock) {
      demoChoices.set(episodeId, { ...demoChoices.get(episodeId), resumeSec: positionSec });
      return;
    }
    await http
      .send(`/podcasts/episodes/${id(episodeId)}/video-position`, { method: 'PUT', body: { videoId, positionSec } })
      .catch(() => undefined);
  },

  clearPosition: async (episodeId: string): Promise<void> => {
    if (isMock) {
      demoChoices.set(episodeId, { ...demoChoices.get(episodeId), resumeSec: 0 });
      return;
    }
    await http.send(`/podcasts/episodes/${id(episodeId)}/video-position`, { method: 'DELETE' }).catch(() => undefined);
  },

  /**
   * Mark the episode as listened. The route belongs to the listened marks
   * (PUT /api/podcasts/episodes/{id}/played); an engine without them
   * answers 404 or 405, which is ignored here.
   */
  markPlayed: async (episodeId: string): Promise<void> => {
    if (isMock) return;
    try {
      await http.send(`/podcasts/episodes/${id(episodeId)}/played`, { method: 'PUT' });
    } catch {
      // Without the marks there is nothing to record.
    }
  },
};
