/**
 * Settings › Account: podcast episodes as YouTube videos. On by default: the
 * engine finds the videos with YouTube's own web search, no key needed. A
 * YouTube Data API key is an optional advanced choice, pasted here and written
 * by the engine; it is never read back. "Sign in to YouTube" opens Google's
 * sign-in in a window of the desktop app that shares this window's web
 * profile, so the embedded players play with the owner's account (no ads with
 * YouTube Premium). It shows whether or not a key is set.
 */
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { errorText, isAbort } from '../api/client';
import { videoApi } from '../api/podcastVideo';
import { notify } from '../state/notice';
import { keyLine, settingLine, signInLine } from '../state/videoSwitch';
import type { PodcastVideoStatus } from '../state/videoSwitch';
import { Toggle } from './bits';
import '../styles/video.css';

export function PodcastVideoSetting() {
  const [status, setStatus] = useState<PodcastVideoStatus | null>(null);
  const [error, setError] = useState('');
  const [key, setKey] = useState('');
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const control = new AbortController();
    videoApi.status(control.signal).then(setStatus, (e: unknown) => {
      if (!isAbort(e)) setError(errorText(e));
    });
    return () => control.abort();
  }, []);

  // While the sign-in window is open, follow it.
  const open = status?.signIn.open ?? false;
  useEffect(() => {
    if (!open) return;
    const timer = window.setInterval(() => {
      videoApi.status().then(setStatus, () => undefined);
    }, 1500);
    return () => window.clearInterval(timer);
  }, [open]);

  const saveKey = (value: string) => {
    if (busy) return;
    setBusy(true);
    videoApi
      .setKey(value)
      .then(
        (next) => {
          setStatus(next);
          setEditing(false);
          setKey('');
        },
        (e: unknown) => notify(`YouTube key: ${errorText(e)}`),
      )
      .finally(() => setBusy(false));
  };
  const setEnabled = (on: boolean) => {
    if (busy) return;
    setBusy(true);
    videoApi
      .setEnabled(on)
      .then(setStatus, (e: unknown) => notify(`Episode videos: ${errorText(e)}`))
      .finally(() => setBusy(false));
  };
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (key.trim()) saveKey(key.trim());
  };
  const signIn = () => {
    videoApi.signIn().then(setStatus, (e: unknown) => notify(`YouTube: ${errorText(e)}`));
  };

  return (
    <>
      <div className="setting">
        <div>
          <b>Episode videos from YouTube</b>
          <small>{settingLine(status, error)}</small>
        </div>
        {status && <Toggle label="Episode videos from YouTube" on={status.configured} onChange={setEnabled} />}
      </div>
      {status && (
        <div className="setting">
          <div>
            <b>YouTube Premium</b>
            <small>{signInLine(status)}</small>
          </div>
          {status.signIn.available && (
            <button type="button" className="chip" disabled={open} onClick={signIn}>
              {open ? 'Signing in' : status.signIn.last === 'signed_in' ? 'Sign in again' : 'Sign in to YouTube'}
            </button>
          )}
        </div>
      )}
      {status?.configured && (
        <details className="setting video-advanced" open={status.hasKey || editing}>
          <summary>
            <b>Advanced: YouTube Data API key</b>
          </summary>
          <div className="video-advanced-body">
            <small>{keyLine(status)}</small>
            {!status.keyFromEnv && (status.hasKey && !editing ? (
              <div className="chip-row">
                <button type="button" className="chip" onClick={() => setEditing(true)}>
                  Change key
                </button>
                <button type="button" className="chip" disabled={busy} onClick={() => saveKey('')}>
                  Remove key
                </button>
              </div>
            ) : (
              <form className="video-key" onSubmit={submit}>
                <input
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="YouTube Data API v3 key (optional)"
                  aria-label="YouTube Data API v3 key (optional)"
                  value={key}
                  onChange={(e) => setKey(e.target.value)}
                />
                <button type="submit" className="chip" disabled={busy || !key.trim()}>
                  Save
                </button>
                {editing && (
                  <button type="button" className="chip" onClick={() => setEditing(false)}>
                    Cancel
                  </button>
                )}
              </form>
            ))}
          </div>
        </details>
      )}
    </>
  );
}
