/**
 * "Remote", inside the shell: what the computer that plays the music offers
 * to other devices on the same network.
 *
 * One link, shown as a QR code. A phone that scans it joins at once and gets
 * the app itself, minus what belongs to the computer (the account, the
 * settings, downloads). One phone or many; each can be removed here.
 *
 * Under it, "Other apps": programs such as Home Assistant, each with a token
 * of its own (remote/apps.tsx).
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import { isAbort } from '../api/client';
import { isMock } from '../api/config';
import type { LanInfo, RemoteInfo, RemoteSession } from '../api/types';
import { Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { Empty, ErrorState, Loading } from '../components/states';
import { InviteCard } from '../components/Invite';
import { CopyField, OtherApps } from '../remote/apps';
import { remoteHost } from '../remote/backend';
import { deviceText, lanTarget, restoreText } from '../remote/tokens';
import { BigCode, QrCode, attempt, explain, when } from '../remote/ui';
import { useConnect } from '../state/connect';
import { hereWord } from '../state/inviteTarget';
import { notify } from '../state/notice';

/** While the link is on, how often to look for devices that joined or left. */
const WATCH_MS = 3000;
/** While the engine is still bringing network access back after a restart. */
const RESTORE_MS = 5000;

/**
 * Network access was set to stay on, and after a restart it is not back.
 * Said calmly: nothing is broken, the computer is somewhere else.
 */
function RestoreNotice({ lan, device, onSwitch }: { lan: LanInfo; device: string; onSwitch: () => Promise<void> }) {
  const [busy, setBusy] = useState(false);
  const text = restoreText(lan.restore, lan.keepAddr);
  if (!text || lan.enabled) return null;
  const here = (lan.candidates ?? [])[0] ?? '';
  return (
    <div className="pp-card pp-hint pp-restore" role="status">
      <div>
        <b>{text.title}</b>
        <p>{text.body}</p>
        <p>Other apps cannot reach {device} until it is back on.</p>
      </div>
      {here ? (
        <button
          type="button"
          className="pill is-primary pp-tap"
          disabled={busy}
          onClick={async () => {
            setBusy(true);
            await onSwitch();
            setBusy(false);
          }}
        >
          Switch network access on here
        </button>
      ) : (
        <p className="pp-fine">{cap(device)} has no network address right now. Connect it to Wi-Fi or a cable first.</p>
      )}
      {here && (
        <p className="pp-fine pp-restore-fine">
          That turns it on at {here}, the address {device} has now, and keeps it on there. Other apps need the new address.
        </p>
      )}
    </div>
  );
}

/** "This phone" from "this phone". */
const cap = (text: string): string => text.charAt(0).toUpperCase() + text.slice(1);

/** The link while it is on: the code to scan, the link to copy, and the way to replace it. */
function LinkCard({ remote, onNewLink }: { remote: RemoteInfo; onNewLink: () => Promise<void> }) {
  const [big, setBig] = useState(false);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const closeBig = useCallback(() => setBig(false), []);
  const replace = async () => {
    setBusy(true);
    await onNewLink();
    setBusy(false);
    setAsking(false);
  };
  return (
    <div className="pp-card pp-share">
      <button type="button" className="pp-qr-btn" onClick={() => setBig(true)} aria-label="Show the code full screen">
        <QrCode qr={remote.sync.qr} size={176} label="" />
      </button>
      <div className="pp-share-text">
        <b>Scan with the phone’s camera</b>
        <small>
          The phone joins at once, with nothing to type. Anyone who scans this can control the music: play, skip, search, queue, volume.
          They cannot touch the Deezer account, the settings or the downloads. It only works on this Wi-Fi.
        </small>
        <CopyField label="Or open this link on the phone" value={remote.sync.url} secret />
        {asking ? (
          <div className="pp-confirm" role="group" aria-label="New link">
            <small>The current code and link stop working, and every connected device is disconnected. They join again with the new code.</small>
            <div className="actions">
              <button type="button" className="pill is-primary pp-tap" disabled={busy} onClick={() => void replace()}>
                {busy ? 'Making a new link' : 'Disconnect everyone and make a new link'}
              </button>
              <button type="button" className="pill pp-tap" disabled={busy} onClick={() => setAsking(false)}>
                Cancel
              </button>
            </div>
          </div>
        ) : (
          <div className="actions">
            <button type="button" className="pill pp-tap" onClick={() => setBig(true)}>
              Show full screen
            </button>
            <button type="button" className="pill pp-tap" onClick={() => setAsking(true)}>
              New link
            </button>
          </div>
        )}
      </div>
      {big && (
        <BigCode
          qr={remote.sync.qr}
          title="Scan to join"
          text="Point your phone’s camera at the code. You need to be on the same Wi-Fi."
          label="Code to join"
          onClose={closeBig}
        />
      )}
    </div>
  );
}

function Devices({ devices, on, onRemove, onRemoveAll }: { devices: RemoteSession[]; on: boolean; onRemove: (id: string) => void; onRemoveAll: () => void }) {
  if (devices.length === 0) {
    return <Empty>{on ? 'No device has joined yet. Scan the code with a phone.' : 'No device is connected.'}</Empty>;
  }
  return (
    <>
      <ul className="pp-list">
        {devices.map((device) => {
          const text = deviceText(device);
          const seen = when(device.lastSeen);
          return (
            <li key={device.id} className="pp-row">
              <span className="pp-device" aria-hidden="true">
                <Icon name="phone" />
              </span>
              <div className="pp-row-text">
                <b>{text.title}</b>
                <small>
                  {text.note && `${text.note} · `}
                  {seen ? `last seen ${seen}` : `joined ${when(device.createdAt)}`}
                </small>
              </div>
              <span className="pp-row-actions">
                <button type="button" className="pp-btn" aria-label={`Remove ${text.title}`} onClick={() => onRemove(device.id)}>
                  Remove
                </button>
              </span>
            </li>
          );
        })}
      </ul>
      {devices.length > 1 && (
        <button type="button" className="text-btn pp-more" onClick={onRemoveAll}>
          Remove all
        </button>
      )}
    </>
  );
}

export function Remote() {
  const [remote, setRemote] = useState<RemoteInfo | null>(null);
  const [devices, setDevices] = useState<RemoteSession[]>([]);
  const [error, setError] = useState('');
  const [nonce, setNonce] = useState(0);
  const [busy, setBusy] = useState(false);
  const [picked, setPicked] = useState('');
  const reload = useCallback(() => setNonce((n) => n + 1), []);
  /** The device this runs on, in words: the Remote screen is the phone app's too. */
  const here = useConnect((v) => hereWord(v.status));
  /** The devices of the last look, to say so when one joins. Null before the first look. */
  const known = useRef<Set<string> | null>(null);

  // Devices join without anyone approving them here, so the list is watched while the link is on.
  const watching = remote?.sync.enabled === true;
  const restoring = remote?.lan.restore === 'pending';
  useEffect(() => {
    if (!watching && !restoring) return;
    const timer = window.setInterval(reload, watching ? WATCH_MS : RESTORE_MS);
    return () => window.clearInterval(timer);
  }, [watching, restoring, reload]);

  useEffect(() => {
    const control = new AbortController();
    Promise.all([remoteHost.remote(control.signal), remoteHost.devices(control.signal)]).then(
      ([nextRemote, nextDevices]) => {
        if (control.signal.aborted) return;
        const before = known.current;
        known.current = new Set(nextDevices.map((d) => d.id));
        const joined = before ? nextDevices.filter((d) => !before.has(d.id)) : [];
        if (joined.length === 1) notify(`${deviceText(joined[0]).title} joined.`);
        else if (joined.length > 1) notify(`${joined.length} devices joined.`);
        setRemote(nextRemote);
        setDevices(nextDevices);
        setError('');
      },
      (failure: unknown) => {
        if (!isAbort(failure) && !control.signal.aborted) setError(explain(failure));
      },
    );
    return () => control.abort();
  }, [nonce]);

  if (!remote) return error ? <ErrorState message={error} onRetry={reload} /> : <Loading label="Loading Remote" rows={4} />;

  const { lan, sync } = remote;
  const candidates = lan.candidates ?? [];
  /** The bare address in use; "" while network access is off. */
  const inUse = lanTarget(lan)?.host ?? '';
  const addr = sync.enabled ? inUse : picked || inUse || candidates[0] || '';

  /** Run one change, take the answer, then look again (the device list changes with most of them). */
  const change = async (call: () => Promise<unknown>) => {
    if (busy) return;
    setBusy(true);
    const next = await attempt(call);
    setBusy(false);
    if (next && typeof next === 'object' && 'sync' in next) setRemote(next as RemoteInfo);
    reload();
  };
  const setSync = (enabled: boolean, at?: string) => change(() => remoteHost.setSync(enabled, enabled ? at || undefined : undefined));
  /** After a restart that did not bring access back: on again where this computer is now, and kept on there. */
  const onRestore = () => change(() => remoteHost.setLan(true, undefined, true));
  /**
   * "Keep network access on" for other apps, sent with the address in use so the setting remembers that one.
   * Switched off, access only stays on for as long as the link needs it.
   */
  const onKeep = (keep: boolean) =>
    change(() => remoteHost.setLan(keep || sync.enabled, candidates.includes(addr) ? addr : undefined, keep));

  return (
    <div className="pp pp-remote">
      <div className="pp-head">
        <div>
          <h1>Remote</h1>
          <p>
            Scan a code with your phone and it becomes a remote for the music playing on {here}. One phone or several, yours or a
            friend’s. Nothing to install, no code to type.
          </p>
        </div>
      </div>
      <InviteCard />
      <RestoreNotice lan={lan} device={here} onSwitch={onRestore} />
      <div className="pp-card">
        <div className="pp-line">
          <div>
            <b>Let phones join</b>
            <small>
              {sync.enabled
                ? `On. Phones reach ${here} at ${lan.url}. Switching it off disconnects every device.`
                : 'Off. Nobody can join, and no device is connected.'}
            </small>
          </div>
          <Toggle label="Let phones join" on={sync.enabled} onChange={(on) => void setSync(on, addr)} />
        </div>
        {candidates.length > 1 && (
          <div className="pp-line">
            <div>
              <b>Address</b>
              <small>
                {cap(here)} is on more than one network. Pick the one your phones are on.
                {sync.enabled && ' Changing it disconnects every device.'}
              </small>
            </div>
            <div className="chip-row" role="group" aria-label="Network address">
              {candidates.map((candidate) => (
                <button
                  key={candidate}
                  type="button"
                  className={`chip pp-tap${candidate === addr ? ' is-on' : ''}`}
                  aria-pressed={candidate === addr}
                  disabled={busy}
                  onClick={() => (sync.enabled ? candidate !== addr && void setSync(true, candidate) : setPicked(candidate))}
                >
                  {candidate}
                </button>
              ))}
            </div>
          </div>
        )}
        {candidates.length === 0 && !lan.enabled && (
          <p className="pp-error">{cap(here)} has no network address. Connect it to Wi-Fi or a cable first.</p>
        )}
        {lan.error && !lan.restore && (
          <p className="pp-error" role="alert">
            Network access could not be switched on: {lan.error}
          </p>
        )}
        <p className="pp-warn">
          <b>Only on a network you trust.</b> Nothing sent over your Wi-Fi is encrypted: anyone on the same network could read the link
          and join. Use it at home, never on public or shared Wi-Fi.
        </p>
      </div>
      {sync.enabled && sync.url && <LinkCard remote={remote} onNewLink={() => change(() => remoteHost.newLink())} />}
      <section aria-label="Connected devices">
        <h2>Connected devices{devices.length > 0 ? ` · ${devices.length}` : ''}</h2>
        <Devices
          devices={devices}
          on={sync.enabled}
          onRemove={(id) => void change(() => remoteHost.revoke(id))}
          onRemoveAll={() => void change(() => remoteHost.revokeAll())}
        />
      </section>
      <OtherApps lan={lan} onKeep={onKeep} />
      {isMock && <p className="pp-note">Demo: the address, the link and the devices here are made up.</p>}
    </div>
  );
}
