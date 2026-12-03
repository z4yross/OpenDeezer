/**
 * Connect in the shell: the owner's other OpenDeezer devices (the PC, the
 * phone app) on the same network.
 *
 * - ConnectDevices: the device list, inside "Play on" (OutputSwitch) and the
 *   top bar chip. A device can be controlled from here, or the music moved
 *   to it or brought here, with its queue and position.
 * - ConnectChip: the top bar chip that opens that list.
 * - ConnectBanner: the strip shown while this window controls another device.
 * - ConnectSetting: the Settings rows (the switch, the name, pairing).
 *
 * The computer's own window only: a phone that joined through the link never
 * sees any of it (the engine refuses those calls to it too).
 */
import { useEffect, useId, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import type { ConnectDevice, ConnectState, ConnectStatus } from '../api/connect';
import { connect, otherDevices, useConnect } from '../state/connect';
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

/** The devices of the group, with what can be done with each. */
export function ConnectDevices({ onDone }: { onDone?: () => void }) {
  const status = useShown();
  const target = useConnect((v) => v.target);
  const busy = useConnect((v) => v.busy);
  const hereLoaded = usePlayer((s) => s.currentId !== '');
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
  const take = async (from: ConnectDevice) => {
    if (await connect.transfer(from.id, self.id)) onDone?.();
  };
  const give = async (to: ConnectDevice) => {
    if (await connect.transfer(self.id, to.id)) {
      connect.control(to.id);
      onDone?.();
    }
  };
  return (
    <div className="connect-list" role="group" aria-label="Your devices">
      <button
        type="button"
        className={`connect-dev${target === '' ? ' is-on' : ''}`}
        aria-pressed={target === ''}
        onClick={() => {
          connect.control('');
          onDone?.();
        }}
      >
        <Icon name={kindIcon(self)} />
        <span>
          <b>{self.name}</b>
          <small>This device</small>
        </span>
        {target === '' && <Icon name="check" className="device-check" />}
      </button>
      {others.map((d) => {
        const playing = d.state?.status === 'playing' || d.state?.status === 'loading';
        const loaded = !!d.state?.track && d.state.status !== 'stopped';
        return (
          <div key={d.id} className={`connect-dev${target === d.id ? ' is-on' : ''}`}>
            <button
              type="button"
              className="connect-dev-main"
              aria-pressed={target === d.id}
              onClick={() => {
                connect.control(d.id);
                onDone?.();
              }}
              title={`Control ${d.name} from here`}
            >
              <Icon name={kindIcon(d)} />
              <span>
                <b>{d.name}</b>
                <small>{playing ? `Playing · ${stateLine(d.state)}` : stateLine(d.state)}</small>
              </span>
            </button>
            {loaded && (
              <button type="button" className="chip" disabled={moving} onClick={() => void take(d)} title={`Continue what ${d.name} plays on this device`}>
                Play here
              </button>
            )}
            {!loaded && hereLoaded && (
              <button type="button" className="chip" disabled={moving} onClick={() => void give(d)} title={`Continue on ${d.name} what plays here`}>
                Move there
              </button>
            )}
          </div>
        );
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
  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (root.current && !root.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);
  const others = otherDevices(status);
  if (!status?.enabled || others.length === 0) return null;
  const controlled = others.find((d) => d.id === target);
  return (
    <div className="chip-pop status-wide" ref={root}>
      <button
        type="button"
        // Icon only until it controls another device: the top bar has no room for one more label.
        className={`chip${controlled ? ' is-on' : ' is-icon'}`}
        aria-haspopup="true"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={controlled ? `Controlling ${controlled.name}. Pick a device` : 'Your devices. Pick a device'}
        title="Your devices: control one, or move the music between them"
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

/** While another device is controlled: what it plays, its transport, and the way back. */
export function ConnectBanner() {
  const status = useShown();
  const target = useConnect((v) => v.target);
  const busy = useConnect((v) => v.busy);
  const d = otherDevices(status).find((x) => x.id === target);
  if (!d || !status) return null;
  const self = status.devices.find((x) => x.self);
  const st = d.state;
  const playing = st?.status === 'playing' || st?.status === 'loading';
  const loaded = !!st?.track && st.status !== 'stopped';
  return (
    <div className="sheet connect-banner" role="region" aria-label={`Controlling ${d.name}`}>
      <Icon name={kindIcon(d)} />
      <span className="connect-banner-text">
        <b>Controlling {d.name}</b>
        <small>{stateLine(st ?? null)}</small>
      </span>
      <span className="connect-banner-actions">
        <button type="button" className="icon-btn" aria-label="Previous" disabled={!loaded} onClick={() => void connect.command(d.id, 'prev')}>
          <Icon name="prev" />
        </button>
        <button type="button" className="icon-btn" aria-label={playing ? 'Pause' : 'Play'} disabled={!loaded} onClick={() => void connect.command(d.id, 'toggle')}>
          <Icon name={playing ? 'pause' : 'play'} />
        </button>
        <button type="button" className="icon-btn" aria-label="Next" disabled={!loaded} onClick={() => void connect.command(d.id, 'next')}>
          <Icon name="next" />
        </button>
        {loaded && self && (
          <button type="button" className="chip" disabled={busy === 'transfer'} onClick={() => void connect.transfer(d.id, self.id)}>
            Play here
          </button>
        )}
        <button type="button" className="chip" onClick={() => connect.control('')}>
          Done
        </button>
      </span>
    </div>
  );
}

/* ---------- Settings ---------- */

function PairBox({ status }: { status: ConnectStatus }) {
  const join = status.join;
  const busy = useConnect((v) => v.busy) === 'pair';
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
    <div className="setting">
      <div>
        <b>Pair with a code</b>
        <small>{note}</small>
      </div>
      <button type="button" className="chip" disabled={busy} onClick={() => void connect.pair()}>
        Pair
      </button>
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

export function ConnectSetting() {
  const status = useShown();
  const [name, setName] = useState<string | null>(null);
  const [leaving, setLeaving] = useState(false);
  if (!status) return null;
  const others = otherDevices(status);
  const current = status.device?.name ?? '';
  const saveName = () => {
    const next = (name ?? current).trim();
    setName(null);
    if (next && next !== current) void connect.rename(next);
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
