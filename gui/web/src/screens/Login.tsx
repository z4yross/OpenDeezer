import { useEffect, useRef, useState } from 'react';
import type { FormEvent, InputHTMLAttributes, Ref } from 'react';
import { api } from '../api/client';
import { isMock, modeUrl } from '../api/config';
import type { LoginErrorKind, WebLoginStatus } from '../api/types';
import { navigate } from '../router';
import { getToken } from '../api/token';
import { session, useIsDevice, useSession } from '../state/session';

const reasons: Record<Exclude<LoginErrorKind, ''> | 'unreachable', string> = {
  expired: 'That ARL is not valid or has expired. Copy a fresh one from deezer.com and try again.',
  network: 'Deezer could not be reached. Check the connection and try again.',
  other: 'Sign-in failed. The audio output may be unavailable; check it and try again.',
  unreachable: 'The engine stopped answering. Try again in a moment.',
};

/** Why a sign-in through the Deezer window ended without a session. */
const windowReasons: Record<Exclude<WebLoginStatus['error'], ''>, string> = {
  timeout: 'The Deezer window waited too long and closed. Open it again when you are ready.',
  failed: 'The Deezer sign-in window could not be opened. Paste your ARL cookie below instead.',
  expired: 'Deezer signed you in, but the session was not accepted. Try again.',
  network: reasons.network,
  other: reasons.other,
};

/**
 * The ARL field. It is a masked text field, not a password field: browsers
 * offer to save what is typed into a password field, and the ARL must not end
 * up in a password manager. Always uncontrolled, so the value never enters
 * React state.
 */
function ArlInput({ ref, ...rest }: InputHTMLAttributes<HTMLInputElement> & { ref: Ref<HTMLInputElement> }) {
  return (
    <input
      id="arl"
      ref={ref}
      type="text"
      className="masked"
      name="deezer-session-cookie"
      placeholder="••••••••••••••••••••••••"
      autoComplete="off"
      autoCapitalize="off"
      autoCorrect="off"
      spellCheck={false}
      data-1p-ignore
      data-lpignore="true"
      data-bwignore
      {...rest}
    />
  );
}

/** Demo sign-in. Nothing is sent, kept or stored; any input leads to the app. */
function DemoLogin() {
  const field = useRef<HTMLInputElement>(null);
  const [filled, setFilled] = useState(false);
  const enter = (event?: FormEvent) => {
    event?.preventDefault();
    if (field.current) field.current.value = '';
    navigate('/');
  };
  return (
    <main className="sheet login">
      <h1>Connect Deezer</h1>
      <p>OpenDeezer plays from your own Deezer account. Sign in once and it stays on this computer.</p>
      <button type="button" className="login-primary" onClick={() => enter()}>
        Sign in with Deezer
      </button>
      <form onSubmit={enter}>
        <label htmlFor="arl">Or paste your ARL cookie</label>
        <div className="login-field">
          <ArlInput ref={field} onInput={(e) => setFilled(e.currentTarget.value !== '')} />
          <button type="submit" className="text-btn">
            {filled ? 'Connect' : 'Paste'}
          </button>
        </div>
      </form>
      <p className="login-note">
        This is the demo: nothing you type here is sent or kept. The app keeps the session on this computer, in the
        engine&apos;s config folder.
      </p>
    </main>
  );
}

/**
 * The desktop app's window with Deezer's own sign-in page. `status` stays null
 * where there is none to ask about; `status.available` is false in a browser
 * and on a joined device. A sign-in that works out arrives like any other, as
 * an `auth` event; everything else is read here, by asking while it runs.
 */
function useDeezerWindow() {
  const [status, setStatus] = useState<WebLoginStatus | null>(null);
  const [starting, setStarting] = useState(false);
  const running = status !== null && status.state !== 'idle';

  useEffect(() => {
    const abort = new AbortController();
    api.webLogin(abort.signal).then(setStatus, () => {});
    return () => abort.abort();
  }, []);

  useEffect(() => {
    if (!running) return;
    const abort = new AbortController();
    const timer = setInterval(() => {
      api.webLogin(abort.signal).then(setStatus, () => {});
    }, 1000);
    return () => {
      clearInterval(timer);
      abort.abort();
    };
  }, [running]);

  return {
    available: status?.available ?? false,
    state: starting ? 'open' : (status?.state ?? 'idle'),
    error: running || starting ? '' : (status?.error ?? ''),
    async start() {
      setStarting(true);
      try {
        setStatus(await api.startWebLogin());
      } catch {
        // Already open (409) shows as open; anything else as it is.
        const now = await api.webLogin().catch(() => null);
        setStatus(now && (now.state !== 'idle' || now.error) ? now : { available: true, state: 'idle', error: 'failed' });
      }
      setStarting(false);
    },
    async cancel() {
      const now = await api.cancelWebLogin().catch(() => null);
      if (now) setStatus(now);
    },
    /** Forget the last error (another attempt is being made). */
    clear() {
      setStatus((s) => (s && s.error ? { ...s, error: '' } : s));
    },
  } as const;
}

/**
 * Sign-in against the engine: through the Deezer window where the desktop app
 * offers one, or with an ARL. The ARL never enters React state, is read once
 * on submit, handed to the request body and wiped from the field. It is not
 * stored, logged or shown.
 */
function EngineLogin() {
  const field = useRef<HTMLInputElement>(null);
  const [filled, setFilled] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<keyof typeof reasons | ''>('');
  const deezer = useDeezerWindow();
  // A sign-in the engine started itself (the stored session at start-up) shows the same waiting state.
  const engineBusy = useSession((s) => s.auth?.loggingIn ?? false);
  const remembered = useSession((s) => s.auth?.loginError ?? '');
  const windowBusy = deezer.state !== 'idle';
  const waiting = busy || engineBusy || windowBusy;
  const message = failure
    ? reasons[failure]
    : deezer.error
      ? windowReasons[deezer.error]
      : !waiting && remembered
        ? reasons[remembered]
        : '';

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    const input = field.current;
    if (!input || waiting) return;
    const value = input.value.trim();
    if (!value) return input.focus();
    setBusy(true);
    setFailure('');
    deezer.clear();
    const result = await session.login(value);
    input.value = '';
    setFilled(false);
    setBusy(false);
    setFailure(result);
    if (result) input.focus();
  };

  const paste = async () => {
    const input = field.current;
    if (!input) return;
    try {
      const text = await navigator.clipboard.readText();
      input.value = text.trim();
      setFilled(input.value !== '');
    } catch {
      // No clipboard permission: the listener pastes by hand.
    }
    input.focus();
  };

  const openWindow = () => {
    setFailure('');
    void deezer.start();
  };

  return (
    <main className="sheet login">
      <h1>Connect Deezer</h1>
      <p>OpenDeezer plays from your own Deezer account. Sign in once and it stays on this computer.</p>
      {deezer.available &&
        (windowBusy ? (
          <div className="login-wait" role="status" aria-live="polite">
            <span>{deezer.state === 'open' ? 'Finish signing in in the Deezer window.' : 'Signing in'}</span>
            {deezer.state === 'open' && (
              <button type="button" className="text-btn" onClick={() => void deezer.cancel()}>
                Cancel
              </button>
            )}
          </div>
        ) : (
          <button type="button" className="login-primary" disabled={waiting} onClick={openWindow}>
            Sign in with Deezer
          </button>
        ))}
      <form onSubmit={(event) => void submit(event)}>
        <label htmlFor="arl">{deezer.available ? 'Or paste your ARL cookie' : 'Paste your ARL cookie'}</label>
        <div className="login-field">
          <ArlInput
            ref={field}
            disabled={waiting}
            aria-describedby={message ? 'login-error' : undefined}
            aria-invalid={failure ? true : undefined}
            onInput={(e) => setFilled(e.currentTarget.value !== '')}
          />
          {filled || busy || engineBusy ? (
            <button type="submit" className="text-btn" disabled={waiting}>
              {busy || engineBusy ? 'Connecting' : 'Connect'}
            </button>
          ) : (
            <button type="button" className="text-btn" disabled={waiting} onClick={() => void paste()}>
              Paste
            </button>
          )}
        </div>
      </form>
      {message && (
        <p className="login-error" id="login-error" role="alert">
          {message}
        </p>
      )}
      <p className="login-note">
        {deezer.available
          ? 'The Deezer window is Deezer’s own page: your password goes to Deezer and nowhere else. '
          : ''}
        The session is kept by the engine on this computer, in its own config folder. This window never stores it.
      </p>
    </main>
  );
}

export function Login() {
  return isMock ? <DemoLogin /> : <EngineLogin />;
}

/** First contact with the engine: nothing to show yet. */
export function Connecting() {
  return (
    <main className="sheet login" role="status" aria-live="polite">
      <h1>Connecting</h1>
      <p>Reaching the OpenDeezer engine on this computer.</p>
    </main>
  );
}

/** The engine does not answer. The app keeps trying on its own; the button tries now. */
export function Unreachable() {
  // A device that joined through the link: the engine is somebody else's computer, and there is no demo to offer.
  const device = useIsDevice() || getToken() !== '';
  if (device) {
    return (
      <main className="sheet login" role="alert">
        <h1>Reconnecting…</h1>
        <p>
          The computer that plays the music is not answering. This page keeps trying and comes back on its own. If it
          does not, check that this phone is on the same Wi-Fi as the computer.
        </p>
        <div className="gate-actions">
          <button type="button" className="login-primary" onClick={session.retry}>
            Try again
          </button>
        </div>
      </main>
    );
  }
  return (
    <main className="sheet login" role="alert">
      <h1>Engine not reachable</h1>
      <p>
        OpenDeezer plays through its engine, and the engine is not answering. Start it, and this window connects on its
        own.
      </p>
      <div className="gate-actions">
        <button type="button" className="login-primary" onClick={session.retry}>
          Try again
        </button>
        <a className="pill" href={modeUrl(true)}>
          Open the demo instead
        </a>
      </div>
      <p className="gate-note">The demo runs on made-up music and plays no sound.</p>
    </main>
  );
}
