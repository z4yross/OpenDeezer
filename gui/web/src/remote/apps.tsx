/**
 * "Other apps" on the Remote screen: connections for programs that act for the
 * owner over the home network, such as Home Assistant. Each one holds an
 * integration token (docs/web-api.md).
 *
 * The token's secret is sent by the engine once, when the connection is made.
 * It lives in this component's state while the dialog that shows it is open
 * and nowhere else: no store, no storage, no notice, no log.
 */
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { ApiError, isAbort } from '../api/client';
import { apiBase, isMock } from '../api/config';
import type { CreatedToken, IntegrationToken, LanInfo, TokenScope } from '../api/types';
import { Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { Empty, ErrorState, Loading } from '../components/states';
import { remoteHost } from './backend';
import { MAX_TOKENS, cleanLabel, lanTarget, localBase, pickScopes, scopeNames, scopeWords } from './tokens';
import { attempt, explain, when } from './ui';

const FOCUSABLE = 'button:not(:disabled), input:not(:disabled), [tabindex="0"]';

/**
 * A modal dialog over the whole window. Focus goes in, Tab stays inside it,
 * Escape closes it, and focus returns to where it was when it goes away. It
 * is drawn on the body: the sheet it belongs to scrolls and would carry it off.
 * `fallback` names where focus goes when the control that opened it had none
 * left to give back (it was disabled while the request ran, or it is gone).
 */
function Dialog({ title, onClose, fallback, children }: { title: string; onClose: () => void; fallback?: () => HTMLElement | null; children: ReactNode }) {
  const box = useRef<HTMLDivElement>(null);
  const heading = useId();
  useEffect(() => {
    const before = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const items = () => Array.from(box.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? []);
    (box.current?.querySelector<HTMLElement>('[data-autofocus]') ?? items()[0])?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        onClose();
      } else if (event.key === 'Tab') {
        const all = items();
        if (all.length === 0) return;
        event.preventDefault();
        const at = all.indexOf(document.activeElement as HTMLElement);
        const to = event.shiftKey ? (at <= 0 ? all.length - 1 : at - 1) : at < 0 || at === all.length - 1 ? 0 : at + 1;
        all[to]?.focus();
      }
    };
    const onFocus = (event: FocusEvent) => {
      if (!(event.target instanceof Node) || !box.current?.contains(event.target)) items()[0]?.focus();
    };
    window.addEventListener('keydown', onKey);
    document.addEventListener('focusin', onFocus);
    return () => {
      window.removeEventListener('keydown', onKey);
      document.removeEventListener('focusin', onFocus);
      const back = before && before !== document.body && before.isConnected ? before : fallback?.();
      back?.focus();
    };
  }, [onClose]);
  return createPortal(
    <div className="pp-dialog">
      <div ref={box} className="pp-dialog-box" role="dialog" aria-modal="true" aria-labelledby={heading}>
        <h2 id={heading}>{title}</h2>
        {children}
      </div>
    </div>,
    document.body,
  );
}

/** One value to type or paste into the other app, with a button that copies it. Nothing about the value leaves this component. */
export function CopyField({ label, value, secret = false, autoFocus = false }: { label: string; value: string; secret?: boolean; autoFocus?: boolean }) {
  const id = useId();
  const [state, setState] = useState<'' | 'copied' | 'failed'>('');
  const text = useRef<HTMLElement>(null);
  const copy = () => {
    const failed = () => {
      // No clipboard: select the text so Ctrl+C or a long press takes it.
      if (text.current) window.getSelection()?.selectAllChildren(text.current);
      setState('failed');
    };
    if (navigator.clipboard) navigator.clipboard.writeText(value).then(() => setState('copied'), failed);
    else failed();
  };
  return (
    <div className={`pp-field${secret ? ' is-secret' : ''}`}>
      <span id={id} className="pp-field-label">
        {label}
      </span>
      <code ref={text} className="pp-field-value" aria-labelledby={id}>
        {value}
      </code>
      <button type="button" className="pp-btn" data-autofocus={autoFocus ? '' : undefined} aria-label={`Copy: ${label}`} onClick={copy}>
        {state === 'copied' && <Icon name="check" size={16} />}
        {state === 'copied' ? 'Copied' : 'Copy'}
      </button>
      <span className="pp-field-status" role="status">
        {state === 'failed' ? 'Could not copy. The text is selected: copy it by hand.' : ''}
      </span>
    </div>
  );
}

/** Shown once, right after a connection is made: the token, and where the other app finds this computer. */
function SecretDialog({ created, lan, onClose, fallback }: { created: CreatedToken; lan: LanInfo; onClose: () => void; fallback: () => HTMLElement | null }) {
  const address = lanTarget(lan);
  // The dev server's own port is not the engine's: nothing to show there unless the engine's address was configured.
  const local = address ? null : localBase(apiBase || (import.meta.env.DEV || isMock ? '' : window.location.origin));
  return (
    <Dialog title={`Connect ${created.label || 'the app'}`} onClose={onClose} fallback={fallback}>
      <p>
        Copy the token into {created.label || 'the app'} now. <b>It is shown only this once.</b> If you lose it, remove this connection
        and make a new one.
      </p>
      <CopyField label="Token" value={created.token} secret autoFocus />
      {address ? (
        <>
          <CopyField label="IP address" value={address.host} />
          <CopyField label="Port" value={address.port} />
        </>
      ) : local ? (
        <>
          <CopyField label="Address" value={local} />
          <p className="pp-fine">
            Network access is off, so this token works only from this computer. Switch network access on to use it from another
            device.
          </p>
        </>
      ) : (
        <p className="pp-fine">Network access is off. Switch it on to see the address the app has to use.</p>
      )}
      <p className="pp-fine">
        Treat the token like a key: do not share it. It is sent over your Wi-Fi without encryption, so use it only on a network you
        trust.
      </p>
      <div className="actions pp-dialog-actions">
        <button type="button" className="pill is-primary pp-tap" onClick={onClose}>
          Done
        </button>
      </div>
    </Dialog>
  );
}

function ScopeBox({ scope, on, onChange }: { scope: TokenScope; on: boolean; onChange: (on: boolean) => void }) {
  return (
    <label className="pp-check">
      <input type="checkbox" checked={on} onChange={(e) => onChange(e.target.checked)} />
      <span>
        <b>{scopeNames[scope].title}</b>
        <small>{scopeNames[scope].note}</small>
      </span>
    </label>
  );
}

function CustomForm({ busy, onCreate, onCancel }: { busy: boolean; onCreate: (label: string, scopes: TokenScope[]) => void; onCancel: () => void }) {
  const [label, setLabel] = useState('');
  // Nothing is ticked to begin with: the owner says what the app may do.
  const [control, setControl] = useState(false);
  const [stream, setStream] = useState(false);
  const [library, setLibrary] = useState(false);
  const name = useRef<HTMLInputElement>(null);
  useEffect(() => name.current?.focus(), []);
  const scopes = pickScopes(control, stream, library);
  const ready = cleanLabel(label) !== '' && scopes.length > 0;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (ready && !busy) onCreate(cleanLabel(label), scopes);
  };
  return (
    <form className="pp-card pp-app-form" onSubmit={submit}>
      <label htmlFor="app-name">Name of the app</label>
      <input
        ref={name}
        id="app-name"
        className="pp-input"
        maxLength={40}
        autoComplete="off"
        placeholder="Kitchen display"
        value={label}
        onChange={(e) => setLabel(e.target.value)}
      />
      <fieldset className="pp-checks">
        <legend>What it may do</legend>
        <ScopeBox scope="control" on={control} onChange={setControl} />
        <ScopeBox scope="stream" on={stream} onChange={setStream} />
        <ScopeBox scope="library" on={library} onChange={setLibrary} />
      </fieldset>
      {scopes.length === 0 && <p className="pp-fine">Pick at least one.</p>}
      <div className="actions">
        <button type="submit" className="pill is-primary pp-tap" disabled={!ready || busy}>
          {busy ? 'Connecting' : 'Create connection'}
        </button>
        <button type="button" className="pill pp-tap" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

function TokenRow({ token, onRevoke }: { token: IntegrationToken; onRevoke: () => void }) {
  const [asking, setAsking] = useState(false);
  const label = token.label || 'Unnamed app';
  const used = when(token.lastSeen);
  return (
    <li className="pp-row pp-token">
      <span className="pp-device" aria-hidden="true">
        <Icon name="home" />
      </span>
      <div className="pp-row-text">
        <b>{label}</b>
        <small>{scopeWords(token.scopes).join(' · ') || 'Nothing allowed'}</small>
        <small>
          Created {when(token.createdAt)} · {used ? `last used ${used}` : 'never used'}
        </small>
      </div>
      {asking ? (
        <span className="pp-row-actions">
          <button
            type="button"
            className="pp-btn is-on"
            aria-label={`Remove ${label} for good`}
            onClick={() => {
              setAsking(false);
              onRevoke();
            }}
          >
            Remove for good
          </button>
          <button type="button" className="pp-btn" onClick={() => setAsking(false)}>
            Cancel
          </button>
        </span>
      ) : (
        <span className="pp-row-actions">
          <button type="button" className="pp-btn" aria-label={`Remove the connection of ${label}`} onClick={() => setAsking(true)}>
            Remove
          </button>
        </span>
      )}
    </li>
  );
}

interface OtherAppsProps {
  lan: LanInfo;
  /**
   * Keep network access on for other apps: while Remote is off, and after a
   * restart. Switching it off also turns access off when nothing else needs it.
   */
  onKeep: (keep: boolean) => Promise<void>;
}

/** What "keep network access on" means right now, in one line. */
function keepLine(lan: LanInfo): string {
  if (lan.keep === true) return 'On. Other apps reach this computer whenever OpenDeezer is running, also while Remote is off and after a restart.';
  if (lan.enabled) return 'Off. Other apps only reach this computer while Remote is on, and not after a restart. Home Assistant needs this on.';
  return 'Off. Only apps on this computer reach it. Home Assistant needs this on.';
}

export function OtherApps({ lan, onKeep }: OtherAppsProps) {
  const [tokens, setTokens] = useState<IntegrationToken[] | null>(null);
  const [error, setError] = useState('');
  /** The engine refused (403): this is not the computer's own window. */
  const [refused, setRefused] = useState(false);
  const [nonce, setNonce] = useState(0);
  const [busy, setBusy] = useState(false);
  const [custom, setCustom] = useState(false);
  const [keeping, setKeeping] = useState(false);
  /** The only place the secret is held, and only while its dialog is open. */
  const [created, setCreated] = useState<CreatedToken | null>(null);
  const reload = useCallback(() => setNonce((n) => n + 1), []);
  const closeSecret = useCallback(() => setCreated(null), []);
  const connect = useRef<HTMLButtonElement>(null);
  const section = useRef<HTMLElement>(null);
  const afterSecret = useCallback(() => connect.current ?? section.current, []);

  useEffect(() => {
    const control = new AbortController();
    remoteHost.tokens(control.signal).then(
      (next) => {
        if (control.signal.aborted) return;
        setTokens(next);
        setError('');
      },
      (failure: unknown) => {
        if (isAbort(failure) || control.signal.aborted) return;
        if (failure instanceof ApiError && failure.status === 403) setRefused(true);
        else setError(explain(failure));
      },
    );
    return () => control.abort();
  }, [nonce]);

  const create = async (label: string, scopes: TokenScope[]) => {
    if (busy) return;
    setBusy(true);
    const made = await attempt(() => remoteHost.createToken(label, scopes));
    setBusy(false);
    // Refused or not, the list may have changed behind this page (the limit was reached elsewhere).
    reload();
    if (!made) return;
    setCustom(false);
    setCreated(made);
  };

  const revoke = async (token: IntegrationToken) => {
    await attempt(() => remoteHost.revokeToken(token.id));
    reload();
  };

  const keep = async (on: boolean) => {
    if (keeping) return;
    setKeeping(true);
    await onKeep(on);
    setKeeping(false);
  };

  const heading = <h2>Other apps</h2>;
  if (refused) {
    return (
      <section aria-label="Other apps">
        {heading}
        <p className="pp-note pp-flat">
          Connections for other apps, such as Home Assistant, are managed on the computer itself.
        </p>
      </section>
    );
  }

  const full = (tokens?.length ?? 0) >= MAX_TOKENS;
  return (
    <section ref={section} aria-label="Other apps" className="pp-apps" tabIndex={-1}>
      {heading}
      <p className="pp-note pp-flat">
        Let an app on your home network, such as Home Assistant, see what is playing and control it. Each app gets a token of its own,
        with only what you allow, and you can remove it here at any time.
      </p>
      <div className="pp-card">
        <div className="pp-line">
          <div>
            <b>Keep network access on</b>
            <small>{keepLine(lan)}</small>
          </div>
          <Toggle label="Keep network access on for other apps" on={lan.keep === true} onChange={(on) => void keep(on)} />
        </div>
      </div>
      {full ? (
        <p className="pp-note">This computer keeps {MAX_TOKENS} connections at most. Remove one you no longer use to add another.</p>
      ) : custom ? (
        <CustomForm busy={busy} onCreate={(label, scopes) => void create(label, scopes)} onCancel={() => setCustom(false)} />
      ) : (
        <div className="actions pp-apps-actions">
          {/* Home Assistant runs on another machine: it is only offered while the network reaches this one. */}
          {lan.enabled && (
            <button
              ref={connect}
              type="button"
              className="pill is-primary pp-tap"
              disabled={busy}
              onClick={() => void create('Home Assistant', ['control', 'stream'])}
            >
              <Icon name="plus" size={16} />
              Connect Home Assistant
            </button>
          )}
          <button ref={lan.enabled ? undefined : connect} type="button" className="pill pp-tap" disabled={busy} onClick={() => setCustom(true)}>
            Another app
          </button>
        </div>
      )}
      {tokens === null ? (
        error ? (
          <ErrorState message={error} onRetry={reload} />
        ) : (
          <Loading label="Loading the connected apps" rows={2} />
        )
      ) : tokens.length === 0 ? (
        <Empty>No other app is connected to this computer.</Empty>
      ) : (
        <ul className="pp-list">
          {tokens.map((token) => (
            <TokenRow key={token.id} token={token} onRevoke={() => void revoke(token)} />
          ))}
        </ul>
      )}
      <p className="pp-warn">
        <b>A token works like a key, and it never expires.</b> It crosses your Wi-Fi without encryption, so anyone on the same network
        could copy it and control the music, or download it if the app may play audio elsewhere. Remove a connection as soon as you
        stop using the app, or if the device it runs on is lost.
      </p>
      {isMock && <p className="pp-note">Demo: these connections and their tokens are made up and open nothing.</p>}
      {created && <SecretDialog created={created} lan={lan} onClose={closeSecret} fallback={afterSecret} />}
    </section>
  );
}
