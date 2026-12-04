/**
 * YouTube's own player for a podcast episode that plays as its video
 * (state/videoPlayback.ts). One player for the whole app, mounted once: it
 * sits over the cover of the now-playing screen when that screen shows one
 * (VideoSlot), and floats in a corner on every other screen, so the video
 * keeps playing while the listener browses. Nothing is drawn over the
 * player itself.
 *
 * The player is youtube.com's embed (not youtube-nocookie.com): it then sees
 * the Google session of the app's web profile, and YouTube Premium plays
 * without ads. It is driven with postMessage (state/ytWidget.ts): YouTube's
 * IFrame API script is never loaded into the app's page. The page is served with
 * `Referrer-Policy: no-referrer`; the iframe asks for its origin to be sent
 * (YouTube refuses an embed with no referrer, error 153).
 */
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';
import type { ReactNode } from 'react';
import { navigate } from '../router';
import { store } from '../state/store';
import { useVideo, video } from '../state/videoPlayback';
import { embedUrl } from '../state/videoSwitch';
import { YT_ORIGIN, createWidget } from '../state/ytWidget';
import { getTrack } from '../data/catalog';
import { Icon } from './Icon';
import '../styles/video.css';

/** How long the player may take to answer before the episode goes back to Deezer's audio. */
const READY_WITHIN_MS = 20_000;
/** How often "listening" is said until the player answers. */
const HANDSHAKE_MS = 250;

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

function Frame({ videoId }: { videoId: string }) {
  const host = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const box = host.current;
    if (!box) return;
    let cancelled = false;
    const iframe = document.createElement('iframe');
    iframe.className = 'video-frame';
    iframe.title = 'YouTube video player';
    iframe.allow = 'autoplay; encrypted-media; picture-in-picture; fullscreen';
    iframe.allowFullscreen = true;
    // No pop-ups: a link of the player (its logo, "Watch on YouTube") would open a window of the app's own,
    // signed-in web profile with nothing to keep it in check. The episode bar opens YouTube in the system browser.
    iframe.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-presentation');
    // The app's pages send no referrer; YouTube's embed needs the origin.
    iframe.referrerPolicy = 'strict-origin-when-cross-origin';
    iframe.src = embedUrl(videoId, window.location.origin);

    let hello = 0;
    let giveUp = 0;
    const widget = createWidget(
      (text) => iframe.contentWindow?.postMessage(text, YT_ORIGIN),
      () => iframe.contentWindow,
      {
        onReady: () => {
          window.clearTimeout(giveUp);
          window.clearInterval(hello);
          if (cancelled) return;
          video.attach({
            play: widget.play,
            pause: widget.pause,
            seek: widget.seek,
            time: widget.time,
            duration: widget.duration,
            setVolume: widget.setVolume,
          });
          widget.setVolume(store.get().volume);
          // A pause asked for while the player loaded holds.
          if (store.get().playing) widget.play();
          else widget.pause();
        },
        onState: (state, time, duration) => {
          if (!cancelled) video.onState(state, time, duration);
        },
        onError: (code) => {
          if (!cancelled) video.onError(code);
        },
      },
    );
    const onMessage = (event: MessageEvent) => {
      widget.accept(event.origin, event.source, event.data);
    };
    window.addEventListener('message', onMessage);
    hello = window.setInterval(() => widget.handshake(), HANDSHAKE_MS);
    iframe.addEventListener('load', () => widget.handshake());
    giveUp = window.setTimeout(() => {
      if (!cancelled && !widget.ready()) video.onError(5);
    }, READY_WITHIN_MS);
    box.appendChild(iframe);

    return () => {
      cancelled = true;
      window.clearTimeout(giveUp);
      window.clearInterval(hello);
      window.removeEventListener('message', onMessage);
      video.attach(null);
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
