/**
 * Downloads started from this window. The engine's download calls block until
 * the files are on disk and report nothing in between, and it cannot list what
 * was downloaded before: so this is a list of this session's requests, each
 * either running, done or failed. No progress figure exists to show.
 */
import { useSyncExternalStore } from 'react';
import { ApiError, api } from '../api/client';
import { isMock } from '../api/config';
import { plural } from '../data/format';
import type { DownloadItem } from '../data/types';
import { notify } from './notice';

export interface DownloadRequest {
  kind: 'track' | 'album' | 'playlist';
  id: string;
  title: string;
  cover: string;
}

let items: DownloadItem[] = [];
let serial = 0;
/** "kind:id" of what is being downloaded right now. */
const running = new Set<string>();
const listeners = new Set<() => void>();

function update(id: string, patch: Partial<DownloadItem>): void {
  items = items.map((item) => (item.id === id ? { ...item, ...patch } : item));
  listeners.forEach((listener) => listener());
}

const kindName = { track: 'Track', album: 'Album', playlist: 'Playlist' } as const;

export function startDownload(request: DownloadRequest): void {
  if (isMock) return notify('Downloads need the engine; this is the demo.');
  const key = `${request.kind}:${request.id}`;
  if (running.has(key)) return notify(`${request.title} is already downloading.`);
  running.add(key);

  const id = `dl-${++serial}`;
  items = [{ id, title: request.title, detail: kindName[request.kind], cover: request.cover, state: 'Downloading', link: linkOf(request) }, ...items];
  listeners.forEach((listener) => listener());
  notify(`Downloading ${request.title}.`);

  const done = (state: string, detail: string) => {
    running.delete(key);
    update(id, { state, detail: `${kindName[request.kind]} · ${detail}` });
    notify(state === 'On disk' ? `${request.title} is on disk.` : `${request.title}: ${detail}.`);
  };

  const job =
    request.kind === 'track'
      ? api.downloadTrack(request.id).then(({ path }) => done('On disk', path))
      : (request.kind === 'album' ? api.downloadAlbum(request.id) : api.downloadPlaylist(request.id)).then((summary) => {
          const saved = `${plural(summary.saved, 'track')} saved in ${summary.dir}`;
          if (summary.failed > 0 || summary.error) done(summary.saved > 0 ? 'Partly on disk' : 'Failed', `${saved}, ${summary.failed} failed`);
          else done('On disk', saved);
        });
  job.catch((error: unknown) => {
    const why = error instanceof ApiError && error.status >= 400 && error.status < 500 ? error.message : 'the engine could not download it';
    done('Failed', why);
  });
}

function linkOf(request: DownloadRequest): string | undefined {
  if (request.kind === 'track') return undefined;
  return `/${request.kind}/${encodeURIComponent(request.id)}`;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useSessionDownloads(): DownloadItem[] {
  return useSyncExternalStore(subscribe, () => items);
}
