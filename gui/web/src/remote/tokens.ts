/**
 * Pure rules of the Remote screen (network access, connected devices, integration tokens). No imports, so
 * they run under `node --test` as they are.
 */

export type Scope = 'control' | 'stream' | 'library';

/** What a scope lets an app do, in the words the screen uses. */
export const scopeNames: Record<Scope, { title: string; note: string }> = {
  control: { title: 'See and control', note: 'See what is playing, play, pause, skip, change the volume and the queue, search' },
  stream: { title: 'Play audio elsewhere', note: 'Fetch the music itself, to play it on a speaker or a cast device' },
  library: {
    title: 'Search and browse',
    note: 'Search, and read your playlists and liked songs, without seeing or changing what is playing. For an app that plays the music itself, such as a DJ app',
  },
};

const order: readonly Scope[] = ['control', 'stream', 'library'];

/** The scopes of a connection in plain words, always in the same order. A scope this app does not know is shown as it is. */
export function scopeWords(scopes: readonly string[] | null | undefined): string[] {
  const given = scopes ?? [];
  const known = order.filter((scope) => given.includes(scope)).map((scope) => scopeNames[scope].title);
  const unknown = given.filter((scope) => !order.includes(scope as Scope));
  return [...known, ...unknown];
}

/** The scopes to ask for from the checkboxes. */
export function pickScopes(control: boolean, stream: boolean, library = false): Scope[] {
  const picked: Record<Scope, boolean> = { control, stream, library };
  return order.filter((scope) => picked[scope]);
}

const loopback = (host: string): boolean => host === 'localhost' || host === '0.0.0.0' || host === '[::1]' || /^127\./.test(host);

/**
 * What to type into the other app: the address and port of this computer on
 * the home network, read off `lan.url`. Null when there is none, and for a
 * loopback address, which is useless from another machine.
 */
export function lanAddress(lanUrl: string | null | undefined): { host: string; port: string } | null {
  let url: URL;
  try {
    url = new URL(lanUrl ?? '');
  } catch {
    return null;
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
  if (!url.hostname || loopback(url.hostname)) return null;
  return { host: url.hostname, port: url.port || (url.protocol === 'https:' ? '443' : '80') };
}

/**
 * The same, from what the engine says about network access: `host` and `port`
 * when it sends them, `url` for an older engine.
 */
export function lanTarget(lan: { enabled: boolean; host?: string; port?: number; url: string }): { host: string; port: string } | null {
  if (!lan.enabled) return null;
  const host = (lan.host ?? '').trim();
  const port = Number(lan.port ?? 0);
  if (host && !loopback(host) && Number.isInteger(port) && port > 0) return { host, port: String(port) };
  return lanAddress(lan.url);
}

/**
 * Where an app on this same computer finds the engine: `http://127.0.0.1:<port>`, with the port this page
 * itself was loaded from (the engine moves to a free one when its usual port is taken). Null when the page
 * was not loaded from this computer's own engine, so there is no port to read.
 */
export function localBase(pageOrigin: string | null | undefined): string | null {
  let url: URL;
  try {
    url = new URL(pageOrigin ?? '');
  } catch {
    return null;
  }
  if (url.protocol !== 'http:' || !url.port) return null;
  if (url.hostname !== 'localhost' && url.hostname !== '[::1]' && !/^127\./.test(url.hostname)) return null;
  return `http://127.0.0.1:${url.port}`;
}

export type Restore = 'pending' | 'address_missing' | 'address_unknown' | 'failed';

/**
 * What to tell the owner when network access did not come back after a
 * restart although it was set to. Null when there is nothing to say. `again`
 * is false while the engine is still trying on its own.
 */
export function restoreText(restore: string | null | undefined, keepAddr: string | null | undefined): { title: string; body: string; settled: boolean } | null {
  const at = (keepAddr ?? '').trim();
  switch (restore) {
    case 'pending':
      return {
        title: 'Still bringing network access back',
        body: at
          ? `This computer is not at ${at} yet, the address network access was kept on. It keeps trying for a few minutes in case the network is only late.`
          : 'The network is not ready yet. It keeps trying for a few minutes.',
        settled: false,
      };
    case 'address_missing':
      return {
        title: 'Network access did not come back after the restart',
        body: at
          ? `It was kept on at ${at}, and this computer is not at that address now: it is on a different network, or the network gave it a new address.`
          : 'This computer is not at the address it was kept on: it is on a different network, or the network gave it a new address.',
        settled: true,
      };
    case 'address_unknown':
      return {
        title: 'Network access did not come back after the restart',
        body: 'The address it was on was not remembered. Switch it on again and it will be remembered from now on.',
        settled: true,
      };
    case 'failed':
      return {
        title: 'Network access did not come back after the restart',
        body: at
          ? `This computer could not listen at ${at}. Another program may be using the port.`
          : 'This computer could not listen on its network address. Another program may be using the port.',
        settled: true,
      };
    default:
      return null;
  }
}

/** The name a connection is created with: trimmed, whitespace collapsed, 40 characters like the engine cuts it. */
export function cleanLabel(label: string): string {
  return label.replace(/\s+/g, ' ').trim().slice(0, 40);
}

/** The most connections the engine keeps (`409 too_many_tokens` beyond). */
export const MAX_TOKENS = 16;

/** A connected device as the owner reads it: its label first, the address second. */
export function deviceText(device: { label?: string; remoteIp: string }): { title: string; note: string } {
  const label = (device.label ?? '').trim();
  return { title: label || device.remoteIp || 'A device', note: label ? device.remoteIp : '' };
}
