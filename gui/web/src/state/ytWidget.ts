/**
 * YouTube's embedded player driven by postMessage, without YouTube's IFrame
 * API script: no third-party script ever runs in the app's own page (it
 * would have the page's rights over the engine API). The embed is loaded with
 * `enablejsapi=1&origin=<this page>`; this module speaks the widget protocol
 * the IFrame API itself uses:
 *
 * - to the player: `{"event":"listening"}` until it answers, then
 *   `{"event":"command","func":<name>,"args":[...]}`;
 * - from the player: `initialDelivery`, `onReady`, `infoDelivery` (current
 *   time, length, state), `onStateChange` and `onError`.
 *
 * Messages are only taken from https://www.youtube.com and from the one
 * iframe the caller names (see `accept`). No imports: it runs under
 * `node --test`.
 */

export const YT_ORIGIN = 'https://www.youtube.com';

/** Player states of the widget protocol. */
export const YT_STATE: Record<number, 'playing' | 'paused' | 'buffering' | 'ended' | undefined> = {
  0: 'ended',
  1: 'playing',
  2: 'paused',
  3: 'buffering',
};

export interface WidgetEvents {
  onReady(): void;
  onState(state: 'playing' | 'paused' | 'buffering' | 'ended', time: number, duration: number): void;
  onError(code: number): void;
}

export interface Widget {
  /** Feed every `message` event of the window; it reports whether the message was the player's. */
  accept(origin: string, source: unknown, data: unknown): boolean;
  /** Say "listening" until the player answers (call on the iframe's load and on a timer). */
  handshake(): void;
  ready(): boolean;
  play(): void;
  pause(): void;
  seek(seconds: number): void;
  /** Seconds; between two reports of the player it runs on the clock while playing. */
  time(): number;
  duration(): number;
  /** 0..1 */
  setVolume(volume: number): void;
}

/**
 * @param post   sends one message to the iframe (contentWindow.postMessage(text, YT_ORIGIN))
 * @param source the iframe's window, the only source taken
 * @param now    milliseconds
 */
export function createWidget(post: (text: string) => void, source: () => unknown, events: WidgetEvents, now: () => number = () => Date.now()): Widget {
  const id = 1;
  let answered = false;
  let isReady = false;
  let state = -1;
  let time = 0;
  let timeAt = now();
  let length = 0;

  const send = (event: Record<string, unknown>) => post(JSON.stringify({ ...event, id, channel: 'widget' }));
  const command = (func: string, args: unknown[] = []) => send({ event: 'command', func, args });

  const position = (): number => (state === 1 ? time + (now() - timeAt) / 1000 : time);

  function report(): void {
    const s = YT_STATE[state];
    if (s) events.onState(s, position(), length);
  }

  function info(i: Record<string, unknown>): void {
    let stateChanged = false;
    if (typeof i.currentTime === 'number' && Number.isFinite(i.currentTime)) {
      time = i.currentTime;
      timeAt = now();
    }
    if (typeof i.duration === 'number' && Number.isFinite(i.duration) && i.duration > 0) length = i.duration;
    if (typeof i.playerState === 'number' && i.playerState !== state) {
      // Settle the clock at the old state before switching.
      time = position();
      timeAt = now();
      state = i.playerState;
      stateChanged = true;
    }
    if (stateChanged) report();
  }

  return {
    accept(origin, src, data) {
      if (origin !== YT_ORIGIN || src === null || src !== source()) return false;
      let msg: unknown = data;
      if (typeof data === 'string') {
        try {
          msg = JSON.parse(data);
        } catch {
          return false;
        }
      }
      if (typeof msg !== 'object' || msg === null) return false;
      const { event, info: payload } = msg as { event?: unknown; info?: unknown };
      if (typeof event !== 'string') return false;
      answered = true;
      switch (event) {
        case 'initialDelivery':
        case 'infoDelivery':
          if (typeof payload === 'object' && payload !== null) info(payload as Record<string, unknown>);
          break;
        case 'onReady':
          if (!isReady) {
            isReady = true;
            command('addEventListener', ['onStateChange']);
            command('addEventListener', ['onError']);
            events.onReady();
          }
          break;
        case 'onStateChange':
          if (typeof payload === 'number') info({ playerState: payload });
          break;
        case 'onError':
          if (typeof payload === 'number') events.onError(payload);
          break;
      }
      return true;
    },
    handshake() {
      if (!answered) send({ event: 'listening' });
    },
    ready: () => isReady,
    play: () => command('playVideo'),
    pause: () => command('pauseVideo'),
    seek(seconds) {
      time = Math.max(0, seconds);
      timeAt = now();
      command('seekTo', [time, true]);
    },
    time: position,
    duration: () => length,
    setVolume: (v) => command('setVolume', [Math.round(Math.max(0, Math.min(1, v)) * 100)]),
  };
}
