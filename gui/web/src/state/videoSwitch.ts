/**
 * Podcast episodes as YouTube videos: the pure part (no imports with side
 * effects, so it runs under `node --test`). The engine finds the video (GET
 * /api/podcasts/episodes/{id}/video) with YouTube's own web search, no key
 * needed, or with the owner's optional YouTube Data API key; this app embeds
 * YouTube's own player. Nothing is downloaded from YouTube.
 */

/** GET /api/podcasts/episodes/{id}/video. */
export interface EpisodeVideo {
  episodeId: string;
  /** Episode videos are on (the default; no key needed). */
  configured: boolean;
  /** "" when no video matches. */
  videoId: string;
  title: string;
  channel: string;
  durationSec: number;
  confidence: number;
  /** Played as the video by default. */
  confident: boolean;
  source: 'search' | 'link' | 'none';
  /** The owner picked Deezer's audio for this episode. */
  useAudio: boolean;
  /** Where the owner stopped in this video (seconds); 0 when nowhere. Deezer's audio position is another matter. */
  resumeSec?: number;
  episode?: { title: string; show: string; artworkUrl: string; durationMs: number };
}

/** GET /api/podcasts/video. */
export interface PodcastVideoStatus {
  /** Episode videos are on. */
  configured: boolean;
  /** An optional YouTube Data API key is set; searches use it. */
  hasKey: boolean;
  /** How episodes are searched: YouTube's web search without a key, or the Data API. */
  search: 'web' | 'api';
  keyFromEnv: boolean;
  signIn: { available: boolean; open: boolean; last: '' | 'signed_in' | 'closed' | 'failed' };
}

/** How an episode starts. */
export type EpisodeMode = 'video' | 'audio';

/**
 * What an episode plays as: its video when one matches confidently (or the
 * owner set it) and the owner did not pick the audio; Deezer's audio
 * otherwise. A video that is only a likely match is offered, not played.
 */
export function startMode(match: EpisodeVideo | null | undefined): EpisodeMode {
  if (!match || !match.configured || !match.videoId || match.useAudio) return 'audio';
  return match.confident || match.source === 'link' ? 'video' : 'audio';
}

/** Whether the now-playing screen offers "Watch the video" for an episode playing as audio. */
export function canOfferVideo(match: EpisodeVideo | null | undefined): boolean {
  return !!match && match.configured && match.videoId !== '';
}

/**
 * YouTube player errors (onError) that mean this video will not play here, so
 * the episode goes back to Deezer's audio: 2 bad id, 5 HTML5 player error,
 * 100 removed or private, 101 and 150 embedding not allowed by its owner, 153
 * the embed was refused (no referrer).
 */
export function fallsBackToAudio(code: number): boolean {
  return [2, 5, 100, 101, 150, 153].includes(code);
}

/** The notice shown when a video cannot play. */
export function fallbackNotice(code: number): string {
  if (code === 101 || code === 150) return "The channel does not let this video play outside YouTube. Playing Deezer's audio instead.";
  if (code === 100) return "The video is gone from YouTube. Playing Deezer's audio instead.";
  return "YouTube could not play the video. Playing Deezer's audio instead.";
}

/** How far back from the saved spot a video resumes, so the listener finds the thread again. */
export const RESUME_BACK_SEC = 5;
/** The video's position is saved when it moved this much since the last save, and on pause and close. */
export const SAVE_EVERY_SEC = 8;

/** Where a video starts: a few seconds before the saved spot; the start when there is none or it was near the end. */
export function resumeAt(match: Pick<EpisodeVideo, 'resumeSec'>, duration: number): number {
  const saved = match.resumeSec ?? 0;
  if (saved < RESUME_BACK_SEC * 2) return 0;
  if (duration > 0 && watchedToTheEnd(saved, duration)) return 0;
  return Math.max(0, saved - RESUME_BACK_SEC);
}

/** How long after our pause an engine report that it plays counts as older than the pause. */
export const STALE_REPORT_MS = 3000;

/**
 * Watched enough to count as listened: what is left is at most 5 % of the
 * length, and at most 3 minutes (the rule of the listened marks, isListened).
 */
export function watchedToTheEnd(position: number, duration: number): boolean {
  return duration > 0 && duration - position <= Math.min(duration * 0.05, 180);
}

/**
 * The player's address. youtube.com (not youtube-nocookie.com): only there
 * does the player see the Google session of the app's web profile, and with
 * it YouTube Premium (no ads). `origin` is this page's, for the JS API.
 */
export function embedUrl(videoId: string, origin: string): string {
  const q = new URLSearchParams({
    enablejsapi: '1',
    origin,
    autoplay: '1',
    playsinline: '1',
    rel: '0',
    controls: '1',
    fs: '1',
    iv_load_policy: '3',
  });
  return `https://www.youtube.com/embed/${encodeURIComponent(videoId)}?${q.toString()}`;
}

/** The line under "Episode videos" in Settings. */
export function settingLine(status: PodcastVideoStatus | null, error = ''): string {
  if (error) return error;
  if (!status) return 'Checking';
  if (!status.configured) {
    return 'Off. Podcast episodes play as Deezer audio only.';
  }
  return 'On. Podcast episodes with a matching YouTube video play as the video. The engine looks them up on YouTube without signing in; no key is needed.';
}

/** The line under the optional API key in Settings. */
export function keyLine(status: PodcastVideoStatus): string {
  if (status.keyFromEnv) return 'Searching with the YouTube Data API key from OPENDEEZER_YOUTUBE_API_KEY.';
  if (status.hasKey) return 'Searching with your YouTube Data API key. It stays on this computer. Remove it to search without a key.';
  return "Optional. Without a key the engine uses YouTube's web search. A Data API v3 key uses the official API instead.";
}

/** The line under "YouTube Premium" in Settings: the state, then what to do. */
export function signInLine(status: PodcastVideoStatus | null): string {
  if (!status?.signIn.available) {
    return 'Signing in to YouTube is only possible in the Windows app, so ads may show in the videos here.';
  }
  if (status.signIn.open) return 'Signing in. Finish in the YouTube window.';
  switch (status.signIn.last) {
    case 'signed_in':
      return 'Signed in to YouTube. Episode videos play with your account, so YouTube Premium means no ads.';
    case 'failed':
      return 'Not signed in. The sign-in window could not open; see the log for why.';
    default:
      return 'Not signed in. Sign in with your YouTube Premium account to play episode videos without ads.';
  }
}

/* ---------- switching between Deezer's audio and the video ---------- */

/** An episode to start, as the player was asked for it. */
export interface VideoRef {
  id: string;
  /** Shown as the source (the show). */
  label: string;
  durationMs?: number;
}

/** The episode that plays as its video. */
export interface VideoView {
  episodeId: string;
  videoId: string;
  ref: VideoRef;
  match: EpisodeVideo;
}

/** YouTube's player as the switch drives it (components/VideoStage.tsx). Seconds; volume 0..1. */
export interface VideoController {
  play(): void;
  pause(): void;
  seek(seconds: number): void;
  time(): number;
  duration(): number;
  setVolume(volume: number): void;
}

/** What the player shows while the video plays. */
export interface VideoPatch {
  currentId?: string;
  source?: string;
  playing?: boolean;
  status?: 'stopped' | 'loading' | 'playing' | 'paused' | 'error';
  position?: number;
  duration?: number;
  volume?: number;
}

/** A row of the queue the video goes on to. */
export interface QueueRow {
  id: string;
  /** A podcast episode (it may play as its video); a song otherwise. */
  episode: boolean;
  /** Shown as the source (the show). */
  label: string;
  durationMs?: number;
}

/** Where the queue's cursor moves: next-unheard goes past episodes already heard. */
export type StepTo = 'next' | 'prev' | 'next-unheard';

/** A "previous" this late into a video starts it over instead (as most players do). */
export const PREV_RESTARTS_AFTER_SEC = 5;

/** Everything the switch does to the world, so it can be tested on its own. */
export interface SwitchDeps {
  /**
   * The episode's show becomes the queue, the cursor on the episode, and the
   * engine plays nothing (the video does). Nothing changes when the queue's
   * row is that episode already.
   */
  queueEpisode(ref: VideoRef): void;
  /** Move the queue's cursor without playing: the row it lands on, null when it did not move. */
  step(to: StepTo): Promise<QueueRow | null>;
  /** Play a row that is not an episode (a song), on the engine. */
  playRow(row: QueueRow): void;
  /** Video may play here: the computer's own window, its own output, no other device in control. */
  allowed(): boolean;
  /** The engine's match; null when it has none or cannot say. */
  lookup(episodeId: string): Promise<EpisodeVideo | null>;
  setUseAudio(episodeId: string, useAudio: boolean): Promise<EpisodeVideo>;
  setLink(episodeId: string, link: string): Promise<EpisodeVideo>;
  /**
   * Hold the engine's reports back (the store shows the video) and pause it.
   * Reports whether it was playing, so a pause was sent.
   */
  quietEngine(): boolean;
  /** Send the pause again (a report from before the first one arrived). */
  pauseEngine(): void;
  /** Milliseconds. */
  now(): number;
  /** Show the engine's own state again. */
  restoreEngine(): void;
  /** Deezer's audio of the episode, on the engine. */
  playAudio(ref: VideoRef): void;
  /** The player store. */
  patch(p: VideoPatch): void;
  state(): { playing: boolean; position: number; duration: number };
  /** Register the episode so the now-playing screens can show it. */
  showEpisode(ref: VideoRef, match: EpisodeVideo): void;
  notify(text: string): void;
  /** Mark the episode as listened. */
  markPlayed(episodeId: string): void;
  /** Save where the owner is in the video (its own position, not Deezer's). */
  savePosition(episodeId: string, videoId: string, sec: number): void;
  /** Forget it (watched to the end). */
  clearPosition(episodeId: string): void;
}

export type VideoSwitch = ReturnType<typeof createVideoSwitch>;

export function createVideoSwitch(deps: SwitchDeps) {
  let view: VideoView | null = null;
  let controller: VideoController | null = null;
  let marked = false;
  /** The video reached its end and the queue went on (once per video). */
  let ended = false;
  /** Where the next attached player starts, 0 for the start. */
  let startAt = 0;
  /** The last position saved for the playing video. */
  let savedAt = -1;
  /**
   * The engine while the video plays: "pausing" until a report shows it
   * paused (reports from before the pause may still say playing), then
   * "quiet". A report that it plays after that is a play from elsewhere.
   */
  let engine: 'pausing' | 'quiet' = 'quiet';
  let pausingSince = 0;
  let pausedAgainAt = 0;
  /** Bumped by every start: a match that arrives after the listener moved on is dropped. */
  let seq = 0;
  const matches = new Map<string, EpisodeVideo>();
  const listeners = new Set<() => void>();
  const emit = () => listeners.forEach((l) => l());

  const remember = (m: EpisodeVideo): EpisodeVideo => {
    matches.set(m.episodeId, m);
    emit();
    return m;
  };

  function enter(ref: VideoRef, match: EpisodeVideo): void {
    if (view && view.episodeId === ref.id && view.videoId === match.videoId) {
      controller?.play();
      return;
    }
    if (view) save();
    else if (deps.quietEngine()) {
      engine = 'pausing';
      pausingSince = deps.now();
      pausedAgainAt = pausingSince; // the pause just sent counts
    } else engine = 'quiet';
    controller = null;
    marked = false;
    ended = false;
    view = { episodeId: ref.id, videoId: match.videoId, ref, match };
    deps.showEpisode(ref, match);
    // The engine still holds the show's queue: next, previous and the end of the video go through it.
    deps.queueEpisode(ref);
    const duration = match.durationSec || (match.episode?.durationMs ? match.episode.durationMs / 1000 : (ref.durationMs ?? 0) / 1000);
    startAt = resumeAt(match, duration);
    savedAt = startAt;
    deps.patch({ currentId: ref.id, source: ref.label, playing: true, status: 'loading', position: startAt, duration });
    emit();
  }

  /** Save the video's position now (pause, close, a new video), unless it was watched to the end. */
  function save(position = controller ? controller.time() : deps.state().position): void {
    if (!view || marked || !controller) return;
    const sec = Math.floor(position);
    if (sec === savedAt) return;
    savedAt = sec;
    deps.savePosition(view.episodeId, view.videoId, sec);
    const m = matches.get(view.episodeId);
    if (m) matches.set(view.episodeId, { ...m, resumeSec: sec });
  }

  function leave(): void {
    if (!view) return;
    save();
    controller?.pause();
    controller = null;
    view = null;
    emit();
    deps.restoreEngine();
  }

  function markOnce(): void {
    if (marked || !view) return;
    marked = true;
    deps.markPlayed(view.episodeId);
    // Watched: the next time starts from the beginning.
    deps.clearPosition(view.episodeId);
    const m = matches.get(view.episodeId);
    if (m) matches.set(view.episodeId, { ...m, resumeSec: 0 });
  }

  async function ensure(episodeId: string): Promise<EpisodeVideo | null> {
    const known = matches.get(episodeId);
    if (known) return known;
    const m = await deps.lookup(episodeId).catch(() => null);
    return m ? remember(m) : null;
  }

  async function start(ref: VideoRef): Promise<EpisodeMode> {
    const token = ++seq;
    if (!deps.allowed()) {
      leave();
      deps.playAudio(ref);
      return 'audio';
    }
    const match = await ensure(ref.id);
    if (token !== seq) return 'audio';
    if (match && startMode(match) === 'video') {
      enter(ref, match);
      return 'video';
    }
    leave();
    deps.playAudio(ref);
    return 'audio';
  }

  /**
   * Move through the queue from the video: the row the cursor lands on plays,
   * an episode as its video when it has one (else Deezer's audio), a song on
   * the engine. False when the cursor did not move (the end of the queue, or
   * every episode left was heard): the video stays where it is.
   */
  async function goOn(to: StepTo): Promise<boolean> {
    const token = ++seq;
    const row = await deps.step(to).catch(() => null);
    if (token !== seq || !row) return false;
    if (!row.episode) {
      leave();
      deps.playRow(row);
      return true;
    }
    await start({ id: row.id, label: row.label, durationMs: row.durationMs });
    return true;
  }

  return {
    subscribe(listener: () => void): () => void {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    /** The episode playing as video, or null. */
    current: (): VideoView | null => view,
    active: (): boolean => view !== null,
    /** The match known for an episode, without asking. */
    known: (episodeId: string): EpisodeVideo | undefined => matches.get(episodeId),
    /** Ask the engine once per episode. */
    ensure,

    /** Any start (track, album, Flow) supersedes an episode still waiting for its match. */
    supersede(): void {
      seq++;
    },

    /** Start an episode: its video when it has one to play, Deezer's audio otherwise. */
    start,

    /** "Next" while the video plays: the queue's next row, as its video or as audio. */
    next: (): Promise<boolean> => goOn('next'),

    /** "Previous" while the video plays: the start of the video when it is under way, else the queue's previous row. */
    prev(): Promise<boolean> {
      if (view && deps.state().position > PREV_RESTARTS_AFTER_SEC) {
        controller?.seek(0);
        deps.patch({ position: 0 });
        return Promise.resolve(true);
      }
      return goOn('prev');
    },

    /** Leave the video; the engine's own state shows again. */
    leave,

    /** Save the video's position now (the window is closing). */
    flush: (): void => save(),

    /**
     * An engine report held back while the video plays. Its audio must not
     * play under the video: a report from before our pause gets the pause
     * again; a play that came later (a joined phone, Connect, the media keys)
     * wins, and the video gives way to it.
     */
    onEngineReport(state: string): 'ignored' | 'paused-again' | 'left' {
      if (!view) return 'ignored';
      const at = deps.now();
      // A track that loads is about to play: it counts as playing.
      const playing = state === 'playing' || state === 'loading';
      if (engine === 'pausing') {
        if (!playing) {
          engine = 'quiet';
          return 'ignored';
        }
        // Still loading what was there before the video: the engine keeps the
        // pause for when the load ends, so the wait starts over.
        if (state === 'loading') pausingSince = at;
        if (at - pausingSince < STALE_REPORT_MS) {
          if (at - pausedAgainAt >= 1000) {
            pausedAgainAt = at;
            deps.pauseEngine();
            return 'paused-again';
          }
          return 'ignored';
        }
      }
      if (!playing) return 'ignored';
      seq++;
      leave();
      deps.notify('Playing on the computer again. The video was closed.');
      return 'left';
    },

    /** "Play the audio instead": remembered for the episode. */
    async useAudio(): Promise<void> {
      if (!view) return;
      const { ref, episodeId } = view;
      seq++;
      leave();
      deps.playAudio(ref);
      await deps.setUseAudio(episodeId, true).then(remember, () => undefined);
    },

    /** "Watch the video" for an episode that plays as audio. */
    async watchVideo(ref: VideoRef): Promise<boolean> {
      const token = ++seq;
      let match = await ensure(ref.id);
      if (!match || !canOfferVideo(match) || !deps.allowed()) return false;
      if (match.useAudio) match = await deps.setUseAudio(ref.id, false).then(remember, () => match);
      if (token !== seq || !match) return false;
      enter(ref, { ...match, useAudio: false });
      return true;
    },

    /** "Wrong video?": the owner's link replaces the match, and plays when the episode is the current one. */
    async correct(ref: VideoRef, link: string): Promise<EpisodeVideo> {
      const match = remember(await deps.setLink(ref.id, link));
      if (deps.allowed()) {
        if (view?.episodeId === ref.id) {
          // Another video of the same episode: the player starts over with it.
          view = { ...view, videoId: match.videoId, match };
          controller = null;
          marked = false;
          ended = false;
          startAt = 0;
          savedAt = -1;
          deps.patch({ playing: true, status: 'loading', position: 0 });
          emit();
        } else {
          seq++;
          enter(ref, match);
        }
      }
      return match;
    },

    /* ---- the player, while the video plays ---- */

    attach(c: VideoController | null): void {
      controller = c;
      if (c && startAt > 0) {
        c.seek(startAt);
        deps.patch({ position: startAt });
        startAt = 0;
      }
    },

    toggle(): void {
      if (!view) return;
      const s = deps.state();
      if (s.playing) {
        controller?.pause();
        deps.patch({ playing: false, status: 'paused' });
        save();
        return;
      }
      if (s.duration > 0 && s.position >= s.duration - 0.5) {
        controller?.seek(0);
        ended = false; // watched again: its end goes on again
      }
      controller?.play();
      deps.patch({ playing: true, status: 'playing' });
    },

    seek(seconds: number): void {
      if (!view) return;
      const { duration } = deps.state();
      const position = Math.max(0, duration > 0 ? Math.min(seconds, duration) : seconds);
      controller?.seek(position);
      deps.patch({ position });
    },

    tick(): void {
      if (!view || !controller) return;
      const position = Math.round(controller.time() * 4) / 4;
      deps.patch({ position });
      if (watchedToTheEnd(position, deps.state().duration)) markOnce();
      else if (Math.abs(position - savedAt) >= SAVE_EVERY_SEC) save(position);
    },

    setVolume(volume: number): void {
      controller?.setVolume(volume);
      deps.patch({ volume });
    },

    /** YouTube's player changed state. */
    onState(state: 'playing' | 'paused' | 'buffering' | 'ended', time: number, duration: number): void {
      if (!view) return;
      const d = duration > 0 ? { duration } : {};
      if (state === 'playing') deps.patch({ playing: true, status: 'playing', position: time, ...d });
      else if (state === 'paused') {
        deps.patch({ playing: false, status: 'paused', position: time, ...d });
        save(time);
      }
      else if (state === 'buffering') deps.patch({ status: 'loading', ...d });
      else {
        deps.patch({ playing: false, status: 'stopped', position: duration > 0 ? duration : time, ...d });
        markOnce();
        // On to the next episode of the show not heard yet, as the engine does after an episode.
        if (!ended) {
          ended = true;
          void goOn('next-unheard');
        }
      }
    },

    /** YouTube's player failed: Deezer's audio takes over when the video cannot play here. */
    onError(code: number): void {
      if (!view || !fallsBackToAudio(code)) return;
      const { ref, episodeId } = view;
      seq++;
      controller = null; // nothing to save from a player that failed
      leave();
      deps.notify(fallbackNotice(code));
      deps.playAudio(ref);
      // A video its channel keeps on YouTube, or one that is gone, will not play next time either.
      if (code === 100 || code === 101 || code === 150) void deps.setUseAudio(episodeId, true).then(remember, () => undefined);
    },
  };
}
