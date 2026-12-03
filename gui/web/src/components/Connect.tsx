/**
 * Connect in the shell: the owner's other OpenDeezer devices (the PC, the
 * phone app) on the same network.
 *
 * - ConnectDevices: the device list, inside "Play on" (OutputSwitch) and the
 *   top bar chip. The group has one session: picking a device moves it there,
 *   with its queue and position, and the old device stops.
 * - ConnectChip: the top bar chip that opens that list.
 * - ConnectStrip: "Playing on <device>" at the bottom while another device holds the session; the player
 *   on screen is then that session.
 * - ConnectSetting: the Settings rows (the switch, the name, pairing).
 *
 * The computer's own window only: a phone that joined through the link never
 * sees any of it (the engine refuses those calls to it too).
 */
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import type { ConnectDevice, ConnectState, ConnectStatus } from '../api/connect';
import { connect, otherDevices, useConnect, useControlled } from '../state/connect';
import { isPlaying, pickDevice } from '../state/oneplayer';
import { usePlayer } from '../state/player';
import { useSession } from '../state/session';
import { Toggle } from './bits';
import { Icon } from './Icon';
import '../styles/connect.css';

function useShown(): ConnectStatus | null {
  const device = useSession((s) => s.device);
  const status = useConnect((v) => v.status);
  if (device || !status?.available) return null;
  return status;
}

function stateLine(state: ConnectState | null): string {
  if (!state || !state.track || state.status === 'stopped') return 'Nothing playing';
  const what = [state.track.name, state.track.artistLine].filter(Boolean).join(' · ');
  if (state.status === 'playing' || state.status === 'loading') return what;
  return `Paused · ${what}`;
}

const kindIcon = (d: { kind: string }) => (d.kind === 'phone' ? 'phone' : 'device') as 'phone' | 'device';

/**
 * The devices of the group. The group has one session (state/oneplayer.ts): the device that holds it is
 * ticked, and picking another moves the session there, queue and position with it; the old device stops.
 */
export function ConnectDevices({ onDone }: { onDone?: () => void }) {
  const status = useShown();
  const busy = useConnect((v) => v.busy);
  const target = useConnect((v) => v.target);
  const hereLoaded = usePlayer((s) => s.currentId !== '');
  const herePlaying = usePlayer((s) => s.playing);
  if (!status?.enabled) return null;
  const self = status.devices.find((d) => d.self);
  const others = otherDevices(status);
  if (!status.running) {
    return (
      <p className="panel-note">
        {status.error === 'signed_out'
          ? 'Your other devices show up here once you are signed in.'
          : 'Your other devices cannot be reached right now: this device is not on a network.'}
      </p>
    );
  }
  if (!self || others.length === 0) {
    return <p className="panel-note">No other device of yours is around. Open OpenDeezer on it, signed in to the same Deezer account and on the same Wi-Fi: it shows up here by itself.</p>;
  }
  const moving = busy === 'transfer';
  // The device that holds the session; this one when none does.
  const holder = target || self.id;
  const pick = async (d: ConnectDevice) => {
    const p = pickDevice(status, d.id, target === '' && hereLoaded);
    if (p.kind === 'none') return void onDone?.();
    if (await connect.transfer(p.from, p.to)) onDone?.();
  };
  const row = (d: ConnectDevice, line: string, title: string) => {
    const on = d.id === holder;
    return (
      <button
        key={d.id}
        type="button"
        className={`connect-dev${on ? ' is-on' : ''}`}
        aria-pressed={on}
        disabled={moving && !on}
        title={title}
        onClick={() => void pick(d)}
      >
        <Icon name={kindIcon(d)} />
        <span>
          <b>{d.name}</b>
          <small>{line}</small>
        </span>
        {on && <Icon name="check" className="device-check" />}
      </button>
    );
  };
  const selfLine = holder === self.id ? (herePlaying ? 'This device · playing' : 'This device') : 'This device';
  return (
    <div className="connect-list" role="group" aria-label="Your devices">
      {row(self, selfLine, holder === self.id ? 'The music is here' : 'Continue the music here')}
      {others.map((d) => {
        const playing = isPlaying(d.state);
        const line = d.online === false ? 'Reconnecting…' : playing ? `Playing · ${stateLine(d.state)}` : d.id === holder ? stateLine(d.state) : 'Ready';
        return row(d, line, d.id === holder ? `The music is on ${d.name}` : `Continue the music on ${d.name}`);
      })}
      {moving && (
        <p className="panel-note" role="status">
          Moving the music…
        </p>
      )}
    </div>
  );
}


/** Top bar chip: which device the controls act on, and the list. Hidden while Connect is off or alone. */
export function ConnectChip() {
  const status = useShown();
  const target = useConnect((v) => v.target);
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const close = useCallback(() => setOpen(false), []);
  useDismiss(open, close, root);
  const others = otherDevices(status);
  if (!status?.enabled || others.length === 0) return null;
  const controlled = others.find((d) => d.id === target);
  return (
    <div className="chip-pop status-wide" ref={root}>
      <button
        type="button"
        // Icon only while the music is here: the top bar has no room for one more label.
        className={`chip${controlled ? ' is-on' : ' is-icon'}`}
        aria-haspopup="true"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={controlled ? `Music on ${controlled.name}. Pick a device` : 'Your devices. Pick a device'}
        title="Your devices: move the music between them"
        onClick={() => setOpen((v) => !v)}
      >
        <Icon name={controlled ? kindIcon(controlled) : 'device'} />
        {controlled && <span className="chip-text">{controlled.name}</span>}
      </button>
      {open && (
        <div className="sheet chip-menu connect-menu" id={menuId}>
          <p className="chip-menu-note">Play on</p>
          <ConnectDevices onDone={() => setOpen(false)} />
        </div>
      )}
    </div>
  );
}

/** Close a popover on a press outside it or on Escape. */
function useDismiss(open: boolean, close: () => void, root: React.RefObject<HTMLElement | null>): void {
  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (root.current && !root.current.contains(e.target as Node)) close();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') close();
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open, close, root]);
}

/**
 * While another device holds the group's session, the player on screen is that session (state/playerRemote.ts);
 * this strip at the bottom says where it is, in the accent colour, and opens the device list.
 */
export function ConnectStrip() {
  const status = useShown();
  const d = useControlled();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const close = useCallback(() => setOpen(false), []);
  useDismiss(open, close, root);
  if (!d || !status) return null;
  const offline = d.online === false;
  const line = offline ? `Reconnecting to ${d.name}…` : isPlaying(d.state) ? `Playing on ${d.name}` : `Paused on ${d.name}`;
  return (
    <div className={`connect-strip${offline ? ' is-offline' : ''}`} ref={root}>
      <button
        type="button"
        className="connect-strip-btn"
        aria-haspopup="true"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={`${line}. Pick a device`}
        onClick={() => setOpen((v) => !v)}
      >
        <Icon name={kindIcon(d)} />
        <span>{line}</span>
      </button>
      {open && (
        <div className="sheet chip-menu connect-menu connect-strip-menu" id={menuId}>
          <p className="chip-menu-note">Play on</p>
          <ConnectDevices onDone={close} />
        </div>
      )}
    </div>
  );
}

/* ---------- Settings ---------- */

/**
 * Pairing. Devices on the same Deezer account pair by themselves, so pairing with a code sits behind a small
 * "Pair manually" disclosure, closed by default; an automatic pairing under way and a code pairing started here
 * show without it. (Requests from other devices are RequestRows, always shown.)
 */
function PairBox({ status }: { status: ConnectStatus }) {
  const join = status.join;
  const busy = useConnect((v) => v.busy) === 'pair';
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const underWay = join.state === 'searching' || join.state === 'code';
  if (!open && !underWay && !(join.state === 'failed' && !join.auto)) {
    const joined = join.state === 'joined' ? (join.auto ? `Paired with ${join.peerName || 'your other device'} through your Deezer account. ` : `Paired with ${join.peerName || 'your other device'}. `) : '';
    return (
      <p className="panel-note connect-pair-more">
        {joined}
        <button type="button" className="text-btn" aria-expanded={false} aria-controls={panelId} onClick={() => setOpen(true)}>
          Pair manually
        </button>
      </p>
    );
  }
  if (join.auto && (join.state === 'searching' || join.state === 'code')) {
    return (
      <div className="setting" role="status">
        <div>
          <b>Pairing with {join.peerName || 'your other device'}…</b>
          <small>Both devices check through your Deezer account that they are yours. No code needed.</small>
        </div>
      </div>
    );
  }
  if (join.state === 'searching') {
    return (
      <div className="setting" role="status">
        <div>
          <b>Looking for your other devices…</b>
          <small>Open OpenDeezer on a device that is already set up, on the same Wi-Fi.</small>
        </div>
        <button type="button" className="chip" disabled={busy} onClick={() => void connect.cancelPair()}>
          Cancel
        </button>
      </div>
    );
  }
  if (join.state === 'code') {
    return (
      <div className="setting" role="status">
        <div>
          <b className="connect-code" aria-label={`Code ${join.code?.split('').join(' ')}`}>
            {join.code?.slice(0, 3)} {join.code?.slice(3)}
          </b>
          <small>Type this code on {join.peerName || 'your other device'} to pair this device with it.</small>
        </div>
        <button type="button" className="chip" disabled={busy} onClick={() => void connect.cancelPair()}>
          Cancel
        </button>
      </div>
    );
  }
  const note =
    join.state === 'joined'
      ? join.auto
        ? `Paired with ${join.peerName || 'your other device'} through your Deezer account.`
        : `Paired with ${join.peerName || 'your other device'}.`
      : join.state === 'failed'
        ? join.reason === 'denied'
          ? 'The pairing was refused on the other device.'
          : join.reason === 'timeout'
            ? 'No device answered in time. Is the other one open, on the same Wi-Fi?'
            : 'The pairing could not be saved.'
        : 'Your devices signed in to this Deezer account pair by themselves. If one does not show up, pair it with a 6-digit code.';
  return (
    <div className="setting" id={panelId}>
      <div>
        <b>Pair with a code</b>
        <small>{note}</small>
      </div>
      <button type="button" className="chip" disabled={busy} onClick={() => void connect.pair()}>
        Pair
      </button>
      {open && (
        <button type="button" className="chip" onClick={() => setOpen(false)} aria-expanded aria-controls={panelId}>
          Close
        </button>
      )}
    </div>
  );
}

function RequestRow({ id, name }: { id: string; name: string }) {
  const [code, setCode] = useState('');
  const busy = useConnect((v) => v.busy) === 'approve';
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (code.length === 6) void connect.approve(id, code);
  };
  return (
    <form className="setting connect-request" onSubmit={submit}>
      <div>
        <b>{name} wants to pair</b>
        <small>Type the code {name} shows. A wrong code refuses it.</small>
      </div>
      <input
        className="connect-code-input"
        inputMode="numeric"
        autoComplete="one-time-code"
        maxLength={6}
        pattern="[0-9]{6}"
        placeholder="000000"
        aria-label={`Code shown on ${name}`}
        value={code}
        onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
      />
      <button type="submit" className="chip is-on" disabled={busy || code.length !== 6}>
        Pair
      </button>
      <button type="button" className="chip" disabled={busy} onClick={() => void connect.reject(id)}>
        Refuse
      </button>
    </form>
  );
}

/** How the relay connection is doing, in plain words. */
export function relayLine(status: ConnectStatus): string {
  if (!status.relay || !status.running) return '';
  switch (status.relayState) {
    case 'connected': {
      const n = status.relayPeers ?? 0;
      return n === 0 ? 'Connected; no other device on it right now.' : `Connected; ${n} other ${n === 1 ? 'device' : 'devices'} on it.`;
    }
    case 'connecting':
      return 'Connecting…';
    case 'error':
      if (status.relayError === 'url') return 'That address does not look right.';
      if (status.relayError === 'auth') return 'The relay refused this device.';
      if (status.relayError === 'denied') return 'The relay does not admit this group of devices yet.';
      if (status.relayError === 'full') return 'The relay is full right now.';
      return 'Cannot reach the relay; trying again.';
    default:
      return '';
  }
}

export function ConnectSetting() {
  const status = useShown();
  const [name, setName] = useState<string | null>(null);
  const [leaving, setLeaving] = useState(false);
  const [relay, setRelay] = useState<string | null>(null);
  if (!status) return null;
  const others = otherDevices(status);
  const current = status.device?.name ?? '';
  const saveName = () => {
    const next = (name ?? current).trim();
    setName(null);
    if (next && next !== current) void connect.rename(next);
  };
  const savedRelay = status.relay ?? '';
  const saveRelay = () => {
    const next = (relay ?? savedRelay).trim();
    setRelay(null);
    if (next !== savedRelay) void connect.setRelay(next);
  };
  return (
    <>
      <h2 className="sound-playback">Your devices</h2>
      <div className="setting">
        <div>
          <b>Connect to my other devices</b>
          <small>
            On by default: your OpenDeezer devices on the same Wi-Fi find each other, so you can control one from another, or move the music between
            them with its queue and position. Off, this device opens nothing on the network.
          </small>
        </div>
        <Toggle label="Connect to my other devices" on={status.enabled} onChange={(on) => void connect.setEnabled(on)} />
      </div>
      {status.enabled && (
        <>
          <div className="setting">
            <div>
              <b>This device</b>
              <small>The name your other devices show.</small>
            </div>
            <input
              className="connect-name"
              maxLength={40}
              aria-label="Name of this device"
              value={name ?? current}
              onChange={(e) => setName(e.target.value)}
              onBlur={saveName}
              onKeyDown={(e) => {
                if (e.key === 'Enter') (e.target as HTMLInputElement).blur();
              }}
            />
          </div>
          {status.requests.map((r) => (
            <RequestRow key={r.id} id={r.id} name={r.name} />
          ))}
          {status.running && status.autoPaused && (
            <p className="panel-note" role="status">
              Automatic pairing paused for a while; pair with a code meanwhile.
            </p>
          )}
          {status.running && <PairBox status={status} />}
          {others.length > 0 && (
            <div className="setting">
              <div>
                <b>Paired and around</b>
                <small>{others.map((d) => d.name).join(', ')}</small>
              </div>
            </div>
          )}
          {status.relay !== undefined && (
            <div className="setting">
              <div>
                <b>Relay for other networks</b>
                <small>
                  Optional. With a relay address, your paired devices also reach each other away from home, for example the phone on mobile data. The
                  relay only passes along messages it cannot read. {relayLine(status)}
                </small>
              </div>
              <input
                className="connect-name"
                maxLength={300}
                placeholder="connect.example.com"
                aria-label="Relay address"
                spellCheck={false}
                value={relay ?? savedRelay}
                onChange={(e) => setRelay(e.target.value)}
                onBlur={saveRelay}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') (e.target as HTMLInputElement).blur();
                }}
              />
            </div>
          )}
          {status.running && (
            <div className="setting">
              <div>
                <b>Reset pairing</b>
                <small>
                  This device starts a new group. It is not removed from your account: your devices on this Deezer account pair with it again by
                  themselves. To keep a device from connecting, turn Connect off on that device.
                </small>
              </div>
              <button
                type="button"
                className="chip"
                disabled={leaving}
                onClick={() => {
                  setLeaving(true);
                  void connect.reset().finally(() => setLeaving(false));
                }}
              >
                Reset
              </button>
            </div>
          )}
        </>
      )}
    </>
  );
}
