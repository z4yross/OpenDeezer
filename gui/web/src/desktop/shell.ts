/**
 * The desktop app's frameless window (Wails v2 on Windows, corelib/desktop_main.go).
 *
 * The window has no Windows title bar, so the page moves, resizes, minimises,
 * maximises and closes it. The page is served by the engine's loopback server,
 * not by Wails, so the Wails JS runtime is not on it; this module speaks the
 * few runtime messages it needs straight to the WebView2 host, which accepts
 * them from this origin only (BindingsAllowedOrigins in desktop_main.go):
 *
 *   "drag"            move the window (left button held on a drag region)
 *   "resize:<edge>"   resize from an edge (see edges.ts)
 *   "Wm" / "Wt"       minimise / toggle maximise
 *   "Q"               close: the same path as the title bar's close button,
 *                     so the engine stops and the queue is kept for the next start
 *   "EE{name,data}"   a window event: "opendeezer:seeThrough" with [true] while the
 *                     transparent mode (seeThrough.ts) is on, [false] while it is off;
 *                     the app clears or restores the window's own grounds
 *   "C{...}"          a runtime call; the answer comes back on window.wails.Callback
 *
 * A drag region is any element whose computed `--wails-draggable` is `drag`,
 * the property Wails v2 itself reads (the value inherits, so interactive
 * elements inside a region set `no-drag`). Double-clicking one toggles
 * maximise, as a title bar does.
 *
 * Only the desktop window gets any of this: a browser, the Android app and the
 * demo data have no WebView2 host and never see the controls.
 */
import { useSyncExternalStore } from 'react';
import { isMock } from '../api/config';
import { edgeAt } from './edges';
import type { Edge } from './edges';
import { getSeeThrough, startSeeThrough, subscribeSeeThrough } from './seeThrough';
import type { SeeThrough } from './seeThrough';

interface HostWebView {
  postMessage(message: string): void;
}

/** The part of the Wails runtime the host calls into: its flags and the answers to calls. */
interface WailsShim {
  flags: { enableResize: boolean };
  Callback(message: string): void;
}

declare global {
  interface Window {
    chrome?: { webview?: HostWebView };
    wails?: WailsShim;
  }
}

const DRAG_PROPERTY = '--wails-draggable';

/** The window event of the transparent mode (seeThroughEvent in corelib/desktop_main.go). */
const SEE_THROUGH_EVENT = 'opendeezer:seeThrough';

/**
 * Whether the window can show through: the app says so on the address it opens (windowURL in
 * desktop_main.go), only on a Windows build where that costs nothing while the mode is off.
 */
function windowCanSeeThrough(): boolean {
  const params = new URLSearchParams(window.location.search);
  return params.get('seeThrough') === '1' || params.get('shell') === 'desktop';
}
const DRAG_VALUE = 'drag';

let host: HostWebView | null = null;
let maximised = false;
const listeners = new Set<() => void>();

/** The WebView2 host of the desktop app, or null anywhere else. */
function findHost(): HostWebView | null {
  // Dev server only: `?shell=desktop` previews the window chrome in a browser (the buttons do nothing).
  const serving = import.meta.env.DEV || import.meta.env.MODE === 'development';
  if (serving && new URLSearchParams(window.location.search).get('shell') === 'desktop') {
    return { postMessage: (message) => console.debug('[opendeezer] window:', message) };
  }
  const webview = window.chrome?.webview;
  if (isMock || !webview || typeof webview.postMessage !== 'function') return null;
  return webview;
}

function send(message: string): void {
  host?.postMessage(message);
}

/**
 * Open an https page in the system browser: the desktop window asks its host ("BO:<url>", the Wails
 * runtime's BrowserOpenURL); anywhere else a new tab. Anything but https is ignored.
 */
export function openExternal(url: string): void {
  if (!/^https:\/\//.test(url)) return;
  const webview = host ?? findHost();
  if (webview) webview.postMessage('BO:' + url);
  else window.open(url, '_blank', 'noopener');
}

/* ---------- runtime calls ---------- */

let lastCall = 0;
const calls = new Map<string, (result: unknown) => void>();

/** Asks the window something; undefined when it does not answer within a second or answers with an error. */
function call(name: string): Promise<unknown> {
  const id = `od-${++lastCall}`;
  return new Promise((resolve) => {
    calls.set(id, resolve);
    send('C' + JSON.stringify({ name, args: [], callbackID: id }));
    window.setTimeout(() => {
      if (calls.delete(id)) resolve(undefined);
    }, 1000);
  });
}

function onCallback(message: string): void {
  let answer: { result?: unknown; error?: unknown; callbackid?: string };
  try {
    answer = JSON.parse(message);
  } catch {
    return;
  }
  const resolve = answer.callbackid ? calls.get(answer.callbackid) : undefined;
  if (!resolve || !answer.callbackid) return;
  calls.delete(answer.callbackid);
  resolve(answer.error ? undefined : answer.result);
}

/* ---------- maximised ---------- */

function setMaximised(value: boolean): void {
  if (value === maximised) return;
  maximised = value;
  listeners.forEach((listener) => listener());
}

let refreshTimer = 0;

/** The window says whether it is maximised; asked again after every resize. */
function refreshMaximised(): void {
  window.clearTimeout(refreshTimer);
  refreshTimer = window.setTimeout(() => {
    void call(':wails:WindowIsMaximised').then((value) => {
      if (typeof value === 'boolean') setMaximised(value);
    });
  }, 80);
}

/* ---------- move and resize ---------- */

function isDragRegion(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  return window.getComputedStyle(target).getPropertyValue(DRAG_PROPERTY).trim() === DRAG_VALUE;
}

let edge: Edge | null = null;
let dragArmed = false;

function setEdge(next: Edge | null): void {
  if (next === edge) return;
  edge = next;
  const root = document.documentElement;
  // shell.css makes everything inherit this cursor while it is set.
  if (next) {
    root.dataset.resizeEdge = next;
    root.style.cursor = next;
  } else {
    delete root.dataset.resizeEdge;
    root.style.cursor = '';
  }
}

function canResize(): boolean {
  return !maximised && (window.wails?.flags.enableResize ?? true);
}

function listen(): void {
  // Capture phase: the window gets the press before anything on the page reacts to it.
  window.addEventListener(
    'mousemove',
    (e) => {
      if (dragArmed) {
        dragArmed = false;
        // The move starts on the first movement, so a plain click (or a double click) stays a click.
        if (e.buttons & 1) {
          send('drag');
          return;
        }
      }
      setEdge(e.buttons === 0 && canResize() ? edgeAt(e.clientX, e.clientY, window.innerWidth, window.innerHeight) : null);
    },
    true,
  );
  window.addEventListener(
    'mousedown',
    (e) => {
      if (e.button !== 0) return;
      // The edge under the press itself, not the one the last mousemove left behind: a pointer
      // that crossed the top band and reached a button without another move reported (a jump,
      // a coalesced move) would otherwise have its click taken for a resize.
      const pressed = canResize() ? edgeAt(e.clientX, e.clientY, window.innerWidth, window.innerHeight) : null;
      setEdge(pressed);
      if (pressed) {
        e.preventDefault();
        e.stopPropagation();
        send(`resize:${pressed}`);
        setEdge(null);
        return;
      }
      dragArmed = e.detail === 1 && isDragRegion(e.target);
    },
    true,
  );
  window.addEventListener('mouseup', () => (dragArmed = false), true);
  document.documentElement.addEventListener('mouseleave', () => setEdge(null));
  window.addEventListener(
    'dblclick',
    (e) => {
      if (e.button === 0 && isDragRegion(e.target)) send('Wt');
    },
    true,
  );
  window.addEventListener('resize', refreshMaximised);
}

/* ---------- API ---------- */

/** Looks for the desktop window once, before the app is drawn, and takes over its frame if there is one. */
export function startDesktopShell(): void {
  if (host) return;
  host = findHost();
  if (!host) return;
  document.documentElement.dataset.shell = 'desktop';
  // Before the first paint, so a transparent window does not flash its opaque ground.
  if (windowCanSeeThrough()) {
    startSeeThrough(document.documentElement, (clear) =>
      send('EE' + JSON.stringify({ name: SEE_THROUGH_EVENT, data: [clear] })),
    );
  }
  // The host sets window.wails.flags.enableResize itself (off in full screen) and answers calls here.
  window.wails = { flags: { enableResize: true }, Callback: onCallback };
  listen();
  // Also tells whether the window takes this page's messages at all: a refused origin gets no answer.
  void call(':wails:WindowIsMaximised').then((value) => {
    if (typeof value === 'boolean') setMaximised(value);
    else console.warn('[opendeezer] the window does not answer: its buttons and handle will do nothing (opendeezer.log says why)');
  });
}

/** True inside the desktop app's window. Settled before the app is drawn. */
export function inDesktopShell(): boolean {
  return host !== null;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Whether the desktop window is maximised (false anywhere else). */
export function useMaximised(): boolean {
  return useSyncExternalStore(subscribe, () => maximised);
}

/** Transparent mode of the window (see seeThrough.ts); always off outside the desktop app. */
export function useSeeThrough(): SeeThrough {
  return useSyncExternalStore(subscribeSeeThrough, getSeeThrough);
}

export const desktopWindow = {
  minimise: () => send('Wm'),
  toggleMaximise: () => {
    send('Wt');
    refreshMaximised();
  },
  close: () => send('Q'),
};
