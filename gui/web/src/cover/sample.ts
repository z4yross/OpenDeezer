/**
 * Read a cover's inks from its image: draw it small on a canvas, hand the
 * pixels to pickInks, remember the answer per URL.
 *
 * The API does not proxy artwork; covers come straight from Deezer's image
 * CDN, which allows cross-origin reads. Where a host does not (the canvas is
 * tainted) or the image fails to load, the cover gets a fallback palette.
 */
import { useEffect, useState } from 'react';
import type { Inks, Track } from '../data/types';
import { IDLE_INKS, fallbackInks, pickInks } from './inks';

const SAMPLE_SIZE = 32;
const CACHE_LIMIT = 400;
/** How long the backdrop waits for a cover before settling for a fallback. */
const WAIT_MS = 1500;

const cache = new Map<string, Inks>();
const pending = new Map<string, Promise<Inks>>();

export const isArtworkUrl = (cover: string): boolean => /^(https?:)?\/\//i.test(cover) || cover.startsWith('data:');

function remember(url: string, inks: Inks): Inks {
  if (cache.size >= CACHE_LIMIT) cache.delete(cache.keys().next().value as string);
  cache.set(url, inks);
  return inks;
}

function read(image: HTMLImageElement): Inks | null {
  try {
    const canvas = document.createElement('canvas');
    canvas.width = SAMPLE_SIZE;
    canvas.height = SAMPLE_SIZE;
    const context = canvas.getContext('2d', { willReadFrequently: true });
    if (!context) return null;
    context.drawImage(image, 0, 0, SAMPLE_SIZE, SAMPLE_SIZE);
    // Throws a SecurityError when the image came without CORS approval.
    return pickInks(context.getImageData(0, 0, SAMPLE_SIZE, SAMPLE_SIZE).data);
  } catch {
    return null;
  }
}

/** The inks of the artwork at `url`. Never rejects. */
export function sampleInks(url: string): Promise<Inks> {
  const known = cache.get(url);
  if (known) return Promise.resolve(known);
  let job = pending.get(url);
  if (!job) {
    job = new Promise<Inks>((resolve) => {
      const image = new Image();
      image.crossOrigin = 'anonymous';
      image.decoding = 'async';
      image.onload = () => resolve(read(image) ?? fallbackInks(url));
      image.onerror = () => resolve(fallbackInks(url));
      image.src = url;
    }).then((inks) => {
      pending.delete(url);
      return remember(url, inks);
    });
    pending.set(url, job);
  }
  return job;
}

/** Inks that are known without waiting, if any. */
function inksNow(track: Track): Inks | undefined {
  if (track.inks) return track.inks;
  if (track.id === '') return IDLE_INKS;
  if (!isArtworkUrl(track.cover)) return fallbackInks(track.id);
  return cache.get(track.cover);
}

export interface Settled {
  track: Track;
  inks: Inks;
}

/**
 * The track the backdrop shows, with its inks. On a track change it keeps the
 * previous one until the new cover has been read, so letters and colours swap
 * together, once.
 */
export function useSettledInks(track: Track): Settled {
  const [shown, setShown] = useState<Settled>(() => ({ track, inks: inksNow(track) ?? fallbackInks(track.id) }));

  useEffect(() => {
    const ready = inksNow(track);
    if (ready) {
      setShown({ track, inks: ready });
      return;
    }
    let alive = true;
    const timer = window.setTimeout(() => {
      // Too slow: settle now. The sample still lands in the cache for next time.
      if (alive) setShown({ track, inks: fallbackInks(track.cover) });
      alive = false;
    }, WAIT_MS);
    void sampleInks(track.cover).then((inks) => {
      if (!alive) return;
      window.clearTimeout(timer);
      setShown({ track, inks });
    });
    return () => {
      alive = false;
      window.clearTimeout(timer);
    };
    // The catalog may hand out a fresh object for the same track; only these fields matter here.
  }, [track.id, track.cover, track.title, track.inks]);

  return shown;
}
