/**
 * YouTube's own player for a podcast episode that plays as its video
 * (state/videoPlayback.ts). One player for the whole app, mounted once: it
 * sits over the cover of the now-playing screen when that screen shows one
 * (VideoSlot), and floats in a corner on every other screen, so the video
 * keeps playing while the listener browses. Nothing is drawn over the
 * player itself.
 *
 * The player is youtube.com's embed with the IFrame Player API (not
 * youtube-nocookie.com): it then sees the Google session of the app's web
 * profile, and YouTube Premium plays without ads. The page is served with
 * `Referrer-Policy: no-referrer`; the iframe asks for its origin to be sent
 * (YouTube refuses an embed with no referrer, error 153).
 */
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';
import type { ReactNode } from 'react';
import { navigate } from '../router';
import { store } from '../state/store';
import { useVideo, video } from '../state/videoPlayback';
import { embedUrl } from '../state/videoSwitch';
import { getTrack } from '../data/catalog';
import { Icon } from './Icon';
import '../styles/video.css';

/* ---------- the IFrame Player API, loaded once ---------- */

interface YTPlayer {
  playVideo(): void;
  pauseVideo(): void;
  seekTo(seconds: number, allowSeekAhead: boolean): void;
  getCurrentTime(): number;
  getDuration(): number;
  setVolume(volume: number): void;
  destroy(): void;
}

interface YTNamespace {
  Player: new (
    el: HTMLIFrameElement,
    options: {
      events: {
        onReady?: () => void;
        onStateChange?: (e: { data: number }) => void;
        onError?: (e: { data: number }) => void;
      };
    },
  ) => YTPlayer;
}

declare global {
  interface Window {
    YT?: YTNamespace;
    onYouTubeIframeAPIReady?: () => void;
  }
}

const API_URL = 'https://www.youtube.com/iframe_api';
/** How long the API and the player may take before the episode goes back to Deezer's audio. */
const READY_WITHIN_MS = 20_000;

let apiPromise: Promise<YTNamespace> | null = null;

function loadApi(): Promise<YTNamespace> {
  if (window.YT?.Player) return Promise.resolve(window.YT);
  apiPromise ??= new Promise<YTNamespace>((resolve, reject) => {
    const previous = window.onYouTubeIframeAPIReady;
    window.onYouTubeIframeAPIReady = () => {
      previous?.();
      if (window.YT?.Player) resolve(window.YT);
    };
    const script = document.createElement('script');
    script.src = API_URL;
    script.async = true;
    script.onerror = () => {
      apiPromise = null;
      script.remove();
      reject(new Error('the YouTube player could not be loaded'));
    };
    document.head.appendChild(script);
  });
  return apiPromise;
}

/* ---------- where the player sits ---------- */

let slot: HTMLElement | null = null;
const slotListeners = new Set<() => void>();
function setSlot(el: HTMLElement | null): void {
  if (slot === el) return;
  slot = el;
  slotListeners.forEach((l) => l());
}
const subscribeSlot = (l: () => void) => {
  slotListeners.add(l);
  return () => {
    slotListeners.delete(l);
  };
};

/**
 * Wraps the cover of the now-playing screen. While the current episode plays
 * as its video, the cover gives way to the player.
 */
export function VideoSlot({ children }: { children: ReactNode }) {
  const view = useVideo();
  const current = useSyncExternalStore(store.subscribe, () => store.get().currentId);
  const here = view !== null && view.episodeId === current;
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (!here) return;
    const el = ref.current;
    setSlot(el);
    return () => {
      if (slot === el) setSlot(null);
    };
  }, [here]);
  if (!here) return <>{children}</>;
  return <div className="video-slot" ref={ref} aria-hidden="true" />;
}

interface Box {
  left: number;
  top: number;
  width: number;
  height: number;
}

const sameBox = (a: Box | null, b: Box | null) =>
  a === b || (!!a && !!b && a.left === b.left && a.top === b.top && a.width === b.width && a.height === b.height);

/** The slot's place on screen, followed through scrolling, resizing and layout changes. */
function useSlotBox(el: HTMLElement | null): Box | null {
  const [box, setBox] = useState<Box | null>(null);
  useLayoutEffect(() => {
    if (!el) {
      setBox(null);
      return;
    }
    let last: Box | null = null;
    const measure = () => {
      const r = el.getBoundingClientRect();
      const next = r.width > 0 && r.height > 0 ? { left: r.left, top: r.top, width: r.width, height: r.height } : null;
      if (!sameBox(last, next)) {
        last = next;
        setBox(next);
      }
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    window.addEventListener('resize', measure);
    window.addEventListener('scroll', measure, true);
    // Sheets slide and covers animate without resizing the slot itself.
    const timer = window.setInterval(measure, 400);
    return () => {
      ro.disconnect();
      window.removeEventListener('resize', measure);
      window.removeEventListener('scroll', measure, true);
      window.clearInterval(timer);
    };
  }, [el]);
  return box;
}

/* ---------- the player ---------- */

const STATES: Record<number, 'playing' | 'paused' | 'buffering' | 'ended' | undefined> = { 0: 'ended', 1: 'playing', 2: 'paused', 3: 'buffering' };

function Frame({ videoId }: { videoId: string }) {
  const host = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const box = host.current;
    if (!box) return;
    let cancelled = false;
    let player: YTPlayer | null = null;
    const iframe = document.createElement('iframe');
    iframe.className = 'video-frame';
    iframe.title = 'YouTube video player';
    iframe.allow = 'autoplay; encrypted-media; picture-in-picture; fullscreen';
    iframe.allowFullscreen = true;
    // The app's pages send no referrer; YouTube's embed needs the origin.
    iframe.referrerPolicy = 'strict-origin-when-cross-origin';
    iframe.src = embedUrl(videoId, window.location.origin);
    box.appendChild(iframe);

    const giveUp = window.setTimeout(() => {
      if (!cancelled) video.onError(5);
    }, READY_WITHIN_MS);

    loadApi().then(
      (YT) => {
        if (cancelled) return;
        player = new YT.Player(iframe, {
          events: {
            onReady: () => {
              window.clearTimeout(giveUp);
              if (cancelled || !player) return;
              const p = player;
              video.attach({
                play: () => p.playVideo(),
                pause: () => p.pauseVideo(),
                seek: (s) => p.seekTo(s, true),
                time: () => p.getCurrentTime() || 0,
                duration: () => p.getDuration() || 0,
                setVolume: (v) => p.setVolume(Math.round(Math.max(0, Math.min(1, v)) * 100)),
              });
              p.setVolume(Math.round(store.get().volume * 100));
              // A pause asked for while the player loaded holds.
              if (store.get().playing) p.playVideo();
              else p.pauseVideo();
            },
            onStateChange: (e) => {
              const state = STATES[e.data];
              if (!state || cancelled || !player) return;
              video.onState(state, player.getCurrentTime() || 0, player.getDuration() || 0);
            },
            onError: (e) => {
              if (!cancelled) video.onError(e.data);
            },
          },
        });
      },
      () => {
        window.clearTimeout(giveUp);
        if (!cancelled) video.onError(5);
      },
    );

    return () => {
      cancelled = true;
      window.clearTimeout(giveUp);
      video.attach(null);
      try {
        player?.destroy();
      } catch {
        // already gone
      }
      iframe.remove();
    };
  }, [videoId]);
  return <div className="video-frame-host" ref={host} />;
}

/** Mounted once by App. Renders nothing while no video plays. */
export function VideoStage() {
  const view = useVideo();
  const el = useSyncExternalStore(subscribeSlot, () => slot);
  const box = useSlotBox(view ? el : null);
  if (!view) return null;
  const docked = box !== null;
  const track = getTrack(view.episodeId);
  return (
    <div
      className={`video-stage ${docked ? 'is-docked' : 'is-floating'}`}
      style={docked ? { left: box.left, top: box.top, width: box.width, height: box.height } : undefined}
    >
      {!docked && (
        <div className="video-bar">
          <span className="video-bar-title" title={track.title}>
            {track.title}
          </span>
          <button type="button" className="icon-btn" aria-label="Open the episode" onClick={() => navigate('/')}>
            <Icon name="chevron" size={18} />
          </button>
          <button type="button" className="icon-btn" aria-label="Close the video" onClick={() => video.leave()}>
            <Icon name="close" size={18} />
          </button>
        </div>
      )}
      <Frame key={view.videoId} videoId={view.videoId} />
    </div>
  );
}
