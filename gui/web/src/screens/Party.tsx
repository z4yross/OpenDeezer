/**
 * "Phone & party", inside the shell. What the computer that plays the music
 * offers to other devices on the same network:
 *
 * - Party: friends join by QR code or party code and add songs. They need no
 *   account; the audio stays on this computer.
 * - Phone & home: pair your own phone as a remote control with full access,
 *   and connect other apps (Home Assistant) with a token of their own.
 *
 * All of it needs network access, which is off until it is switched on here.
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { isAbort } from '../api/client';
import { isMock } from '../api/config';
import type { LanInfo, PartyEntry, PartyInfo, PartyRules, PartySnapshot, RemoteInfo, RemoteSession } from '../api/types';
import { Tabs, Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { Empty, ErrorState, Loading } from '../components/states';
import { plural } from '../data/format';
import { hostParty } from '../party/backend';
import { OtherApps } from '../party/apps';
import { banText, deviceText, moveTarget, newerSnapshot } from '../party/merge';
import { lanTarget, restoreText } from '../party/tokens';
import { PartyCover, QrCode, attempt, explain, useCountdown, when } from '../party/ui';
import { navigate } from '../router';
import { notify } from '../state/notice';
import { session, useSession } from '../state/session';

const tabs = [
  { id: 'party', label: 'Party' },
  { id: 'phone', label: 'Phone & home' },
] as const;

function copy(text: string, what: string): void {
  const done = () => notify(`${what} copied.`);
  const failed = () => notify(`Could not copy. ${what}: ${text}`);
  if (navigator.clipboard) navigator.clipboard.writeText(text).then(done, failed);
  else failed();
}

/* ---------- network access ---------- */

function LanWarning() {
  return (
    <p className="pp-warn">
      <b>Only on a network you trust.</b> Nothing sent over your Wi-Fi is encrypted: anyone on the same network could read the codes
      and take over. Use it at home, never on public or shared Wi-Fi.
    </p>
  );
}

interface LanControlProps {
  lan: LanInfo;
  onChange: (enabled: boolean, addr?: string) => Promise<void>;
  note: string;
  /** Given where "keep it on after a restart" can be changed: the phone tab, on the computer itself. */
  onKeep?: (keep: boolean) => Promise<void>;
}

/** The switch that opens this computer to the local network, the choice of address, and whether it survives a restart. */
function LanControl({ lan, onChange, note, onKeep }: LanControlProps) {
  const [busy, setBusy] = useState(false);
  const candidates = lan.candidates ?? [];
  const [picked, setPicked] = useState('');
  // `lan.addr` is what the listener is bound to (address and port); the choice is among bare addresses.
  const addr = lan.enabled ? (lanTarget(lan)?.host ?? lan.addr) : picked || candidates[0] || '';
  const change = async (enabled: boolean, next?: string) => {
    setBusy(true);
    await onChange(enabled, next);
    setBusy(false);
  };
  const keep = async (on: boolean) => {
    if (busy || !onKeep) return;
    setBusy(true);
    await onKeep(on);
    setBusy(false);
  };
  return (
    <div className="pp-card">
      <div className="pp-line">
        <div>
          <b>Network access</b>
          <small>{lan.enabled ? `On. Phones reach this computer at ${lan.url}` : note}</small>
        </div>
        <Toggle label="Network access" on={lan.enabled} onChange={(on) => !busy && void change(on, on ? addr : undefined)} />
      </div>
      {candidates.length > 1 && (
        <div className="pp-line">
          <div>
            <b>Address</b>
            <small>This computer is on more than one network. Pick the one your phones are on.</small>
          </div>
          <div className="chip-row" role="group" aria-label="Network address">
            {candidates.map((candidate) => (
              <button
                key={candidate}
                type="button"
                className={`chip pp-tap${candidate === addr ? ' is-on' : ''}`}
                aria-pressed={candidate === addr}
                disabled={busy}
                onClick={() => (lan.enabled ? candidate !== addr && void change(true, candidate) : setPicked(candidate))}
              >
                {candidate}
              </button>
            ))}
          </div>
        </div>
      )}
      {lan.enabled && onKeep && (
        <div className="pp-line">
          <div>
            <b>Keep it on after a restart</b>
            <small>
              Network access comes back on every time the app starts, so this computer stays reachable on your home network. Home
              Assistant needs this to find the player again.
            </small>
          </div>
          <Toggle label="Keep network access on after a restart" on={lan.keep === true} onChange={(on) => void keep(on)} />
        </div>
      )}
      {lan.enabled && !onKeep && lan.keep === true && (
        <div className="pp-line">
          <div>
            <b>Stays on after a restart</b>
            <small>Network access comes back on every time the app starts. This is changed on the computer itself.</small>
          </div>
        </div>
      )}
      {candidates.length === 0 && !lan.enabled && (
        <p className="pp-error">This computer has no network address. Connect it to Wi-Fi or a cable first.</p>
      )}
      {lan.error && !lan.restore && (
        <p className="pp-error" role="alert">
          Network access could not be switched on: {lan.error}
        </p>
      )}
      <LanWarning />
    </div>
  );
}

/**
 * Network access was set to stay on, and after a restart it is not back.
 * Said calmly: nothing is broken, the computer is somewhere else.
 */
function RestoreNotice({ lan, onSwitch }: { lan: LanInfo; onSwitch: () => Promise<void> }) {
  const [busy, setBusy] = useState(false);
  const text = restoreText(lan.restore, lan.keepAddr);
  if (!text || lan.enabled) return null;
  const here = (lan.candidates ?? [])[0] ?? '';
  return (
    <div className="pp-card pp-hint pp-restore" role="status">
      <div>
        <b>{text.title}</b>
        <p>{text.body}</p>
        <p>Home Assistant and paired phones cannot reach this computer until it is back on.</p>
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
        <p className="pp-fine">This computer has no network address right now. Connect it to Wi-Fi or a cable first.</p>
      )}
      {here && (
        <p className="pp-fine pp-restore-fine">
          That turns it on at {here}, the address this computer has now, and keeps it on there. Other apps need the new address.
        </p>
      )}
    </div>
  );
}

/* ---------- party: rules ---------- */

function Stepper({ label, value, min, max, zero, onChange }: { label: string; value: number; min: number; max: number; zero?: string; onChange: (value: number) => void }) {
  return (
    <span className="pp-stepper" role="group" aria-label={label}>
      <button type="button" aria-label={`Less: ${label}`} disabled={value <= min} onClick={() => onChange(value - 1)}>
        −
      </button>
      <output aria-live="polite">{value === 0 && zero ? zero : value}</output>
      <button type="button" aria-label={`More: ${label}`} disabled={value >= max} onClick={() => onChange(value + 1)}>
        +
      </button>
    </span>
  );
}

const thresholds = [
  { id: '0.25', label: 'A quarter' },
  { id: '0.5', label: 'Half' },
  { id: '0.75', label: 'Most' },
  { id: '1', label: 'Everyone' },
] as const;

function nearestThreshold(value: number): (typeof thresholds)[number]['id'] {
  return thresholds.reduce((best, t) => (Math.abs(Number(t.id) - value) < Math.abs(Number(best.id) - value) ? t : best)).id;
}

function Rule({ title, note, children }: { title: string; note: string; children: ReactNode }) {
  return (
    <div className="pp-line">
      <div>
        <b>{title}</b>
        <small>{note}</small>
      </div>
      {children}
    </div>
  );
}

function RulesEditor({ rules, onChange }: { rules: PartyRules; onChange: (patch: Partial<PartyRules>) => void }) {
  const toggle = (key: keyof PartyRules, title: string, note: string) => (
    <Rule title={title} note={note}>
      <Toggle label={title} on={rules[key] as boolean} onChange={(on) => onChange({ [key]: on })} />
    </Rule>
  );
  return (
    <div className="pp-rules">
      {toggle('takeTurns', 'Take turns', 'Everyone gets a song before anyone gets a second one')}
      {toggle('votes', 'Votes order the list', 'Songs with more votes play sooner')}
      {toggle('voteSkip', 'Guests can vote to skip', 'Enough skip votes move on to the next song')}
      {rules.voteSkip && (
        <>
          <Rule title="Skip needs" note="Share of the people present who must vote to skip">
            <Tabs
              kind="radio"
              label="Share of people needed to skip"
              tabs={thresholds}
              value={nearestThreshold(rules.voteSkipThreshold)}
              onChange={(id) => onChange({ voteSkipThreshold: Number(id) })}
            />
          </Rule>
          <Rule title="At least this many skip votes" note="With 1, a single guest can skip a song alone">
            <Stepper label="Least skip votes" value={rules.voteSkipMinVotes} min={1} max={20} onChange={(v) => onChange({ voteSkipMinVotes: v })} />
          </Rule>
        </>
      )}
      <Rule title="Songs waiting per guest" note="How many songs one guest can have in the list at once">
        <Stepper label="Songs waiting per guest" value={rules.maxPendingPerGuest} min={0} max={20} zero="No limit" onChange={(v) => onChange({ maxPendingPerGuest: v })} />
      </Rule>
      {toggle('noDuplicateInPool', 'No doubles', 'A song that is waiting or playing cannot be added again')}
      <Rule title="No repeats within" note="Songs played this recently cannot be added again">
        <Stepper label="No repeats within this many songs" value={rules.noRepeatWithin} min={0} max={50} zero="Off" onChange={(v) => onChange({ noRepeatWithin: v })} />
      </Rule>
      {toggle('flowFill', 'Flow fills the gaps', 'When nobody has a song waiting, your Flow keeps the music going')}
      {toggle('keepProposalsOnLeave', 'Keep songs of guests who leave', 'Otherwise their waiting songs leave with them')}
    </div>
  );
}

const startRules: PartyRules = {
  takeTurns: true,
  votes: true,
  voteSkip: true,
  voteSkipThreshold: 0.5,
  voteSkipMinVotes: 2,
  flowFill: true,
  maxPendingPerGuest: 3,
  noDuplicateInPool: true,
  noRepeatWithin: 10,
  keepProposalsOnLeave: false,
};

/* ---------- party: not started ---------- */

function StartParty({ info, onInfo, onLan }: { info: PartyInfo; onInfo: (info: PartyInfo) => void; onLan: (enabled: boolean, addr?: string) => Promise<void> }) {
  const [name, setName] = useState('');
  const [rules, setRules] = useState<PartyRules | null>(null);
  const [busy, setBusy] = useState(false);
  const [showRules, setShowRules] = useState(false);

  const start = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    setBusy(true);
    // Rules nobody touched are left to the engine's own defaults.
    const created = await attempt(() => hostParty.create(name.trim(), rules ?? {}));
    setBusy(false);
    if (created) onInfo(created);
  };

  return (
    <div className="pp">
      <div className="pp-head">
        <div>
          <h1>Start a party</h1>
          <p>
            Friends scan a code with their phone and add songs to what plays here. They need no account and install nothing. The music
            keeps playing on this computer, and you stay in charge of the list.
          </p>
        </div>
      </div>
      <form className="pp-card pp-start" onSubmit={start}>
        <label htmlFor="party-name">Name of the party</label>
        <div className="pp-start-row">
          <input
            id="party-name"
            className="pp-input"
            maxLength={60}
            autoComplete="off"
            placeholder="Saturday night"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <button type="submit" className="pill is-primary pp-tap" disabled={busy}>
            {busy ? 'Starting' : 'Start party'}
          </button>
        </div>
        <button type="button" className="text-btn pp-more" aria-expanded={showRules} onClick={() => setShowRules(!showRules)}>
          {showRules ? 'Hide the house rules' : 'Set the house rules first'}
        </button>
        {showRules && <RulesEditor rules={rules ?? startRules} onChange={(patch) => setRules({ ...(rules ?? startRules), ...patch })} />}
      </form>
      {!info.lan.enabled && (
        <LanControl lan={info.lan} onChange={onLan} note="Off. Friends can only join once this is on. You can switch it on now or after starting." />
      )}
    </div>
  );
}

/* ---------- party: running ---------- */

function BigCode({ info, onClose }: { info: PartyInfo; onClose: () => void }) {
  const close = useRef<HTMLButtonElement>(null);
  // A modal dialog: focus goes in, stays in (the close button is its only control) and
  // returns to where it was when the dialog goes away.
  useEffect(() => {
    const before = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    close.current?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        onClose();
      } else if (event.key === 'Tab') {
        event.preventDefault();
        close.current?.focus();
      }
    };
    const onFocus = (event: FocusEvent) => {
      if (event.target !== close.current) close.current?.focus();
    };
    window.addEventListener('keydown', onKey);
    document.addEventListener('focusin', onFocus);
    return () => {
      window.removeEventListener('keydown', onKey);
      document.removeEventListener('focusin', onFocus);
      if (before?.isConnected) before.focus();
    };
  }, [onClose]);
  const join = info.join;
  if (!join) return null;
  return (
    <div className="pp-big" role="dialog" aria-modal="true" aria-label="Join code">
      <button ref={close} type="button" className="pp-btn pp-big-close" onClick={onClose}>
        <Icon name="close" size={18} />
        Close
      </button>
      <h2>{info.party?.name || 'Party'}</h2>
      <p>Scan with your phone camera to add songs</p>
      <QrCode qr={join.qr} size={360} label="QR code to join the party" />
      <div className="pp-big-code">{join.code}</div>
      {join.url && <small>{join.url.replace(/#.*$/, '')} · code {join.code}</small>}
    </div>
  );
}

function JoinCard({ info, onLan, onBig }: { info: PartyInfo; onLan: (enabled: boolean, addr?: string) => Promise<void>; onBig: () => void }) {
  const join = info.join;
  if (!info.lan.enabled || !join?.url) {
    return (
      <div className="pp-join is-off">
        <b>Friends cannot join yet</b>
        <small>Network access is off, so phones cannot reach this computer.</small>
        <button type="button" className="pill is-primary pp-tap" onClick={() => void onLan(true)}>
          Switch it on
        </button>
        <small>Only on a network you trust: nothing sent over the Wi-Fi is encrypted.</small>
      </div>
    );
  }
  return (
    <div className="pp-join">
      <button type="button" className="pp-qr-btn" onClick={onBig} aria-label="Show the join code full screen">
        <QrCode qr={join.qr} size={168} label="" />
      </button>
      <div className="pp-code">{join.code}</div>
      <small className="pp-url">{join.url.replace(/#.*$/, '')}</small>
    </div>
  );
}

function GuestList({ party, act }: { party: PartySnapshot; act: (call: () => Promise<PartySnapshot>, reload?: boolean) => Promise<void> }) {
  const guests = party.guests ?? [];
  const [asking, setAsking] = useState('');
  if (guests.length === 0) {
    return <Empty>Nobody has joined yet. Show the code and let friends scan it.</Empty>;
  }
  return (
    <ul className="pp-list">
      {guests.map((guest) => (
        <li key={guest.id} className="pp-row">
          <i className={`pp-dot${guest.present ? ' is-here' : ''}`} aria-hidden="true" />
          <div className="pp-row-text">
            <b>{guest.nick}</b>
            <small>
              {guest.present ? 'Here' : 'Away'} · {plural(guest.pending, 'song')} waiting
            </small>
          </div>
          {asking === guest.id ? (
            <span className="pp-row-actions">
              <button
                type="button"
                className="pp-btn is-on"
                onClick={() => {
                  setAsking('');
                  void act(() => hostParty.ban(guest.id), true);
                }}
              >
                Block this device
              </button>
              <button type="button" className="pp-btn" onClick={() => setAsking('')}>
                Cancel
              </button>
            </span>
          ) : (
            <span className="pp-row-actions">
              <button type="button" className="pp-btn" aria-label={`Remove ${guest.nick} from the party`} onClick={() => void act(() => hostParty.kick(guest.id))}>
                Remove
              </button>
              <button type="button" className="pp-btn" aria-label={`Block ${guest.nick}`} onClick={() => setAsking(guest.id)}>
                Block
              </button>
            </span>
          )}
        </li>
      ))}
    </ul>
  );
}

function EntryList({ entries, votes, act }: { entries: PartyEntry[]; votes: boolean; act: (call: () => Promise<PartySnapshot>) => Promise<void> }) {
  if (entries.length === 0) {
    return <Empty>No songs from friends are waiting. Your own queue keeps playing until someone adds one.</Empty>;
  }
  return (
    <ol className="pp-list">
      {entries.map((entry, i) => (
        <li key={entry.id} className={`pp-row pp-entry-row${entry.pinned ? ' is-next' : ''}`}>
          <PartyCover track={entry.track} size={44} />
          <div className="pp-row-text">
            <b>{entry.track.title}</b>
            <small>
              {entry.pinned && <span className="gp-tag">Next</span>}
              {entry.track.artist} · added by {entry.proposerNick || 'the host'}
              {votes && entry.score !== 0 && ` · ${entry.score > 0 ? '+' : ''}${entry.score}`}
            </small>
          </div>
          <span className="pp-row-actions">
            {!entry.pinned && (
              <>
                <button type="button" className="pp-btn" aria-label={`Play ${entry.track.title} next`} onClick={() => void act(() => hostParty.promote(entry.id))}>
                  Play next
                </button>
                <button
                  type="button"
                  className="pp-icon pp-up"
                  disabled={moveTarget(entries, i, -1) === null}
                  aria-label={`Move ${entry.track.title} up`}
                  onClick={() => void act(() => hostParty.moveEntry(entry.id, i - 1))}
                >
                  <Icon name="chevron" />
                </button>
                <button
                  type="button"
                  className="pp-icon pp-down"
                  disabled={moveTarget(entries, i, 1) === null}
                  aria-label={`Move ${entry.track.title} down`}
                  onClick={() => void act(() => hostParty.moveEntry(entry.id, i + 1))}
                >
                  <Icon name="chevron" />
                </button>
              </>
            )}
            <button type="button" className="pp-icon" aria-label={`Remove ${entry.track.title} from the list`} onClick={() => void act(() => hostParty.removeEntry(entry.id))}>
              <Icon name="close" />
            </button>
          </span>
        </li>
      ))}
    </ol>
  );
}

interface RunningProps {
  info: PartyInfo;
  /** A whole new PartyInfo (ended, a ban lifted). */
  onInfo: (info: PartyInfo) => void;
  /** A snapshot an action answered with; it is taken only when it is not older than what is on screen. */
  onSnapshot: (snapshot: PartySnapshot) => void;
  reload: () => void;
  onLan: (enabled: boolean, addr?: string) => Promise<void>;
}

function RunningParty({ info, onInfo, onSnapshot, reload, onLan }: RunningProps) {
  const party = info.party as PartySnapshot;
  const [big, setBig] = useState(false);
  const [ending, setEnding] = useState(false);
  const [rules, setRules] = useState(party.rules);
  const closeBig = useCallback(() => setBig(false), []);
  // The stream is the truth for the rules as well (another paired device may change them).
  useEffect(() => setRules(party.rules), [party.rules]);

  const act = async (call: () => Promise<PartySnapshot>, andReload = false) => {
    const snapshot = await attempt(call);
    if (snapshot) onSnapshot(snapshot);
    if (andReload) reload();
  };

  const patchRules = async (patch: Partial<PartyRules>) => {
    setRules({ ...rules, ...patch });
    const saved = await attempt(() => hostParty.patchRules(patch));
    setRules(saved ?? party.rules);
  };

  const now = party.nowPlaying;
  const failed = party.failed ?? [];
  const banned = info.banned ?? [];
  const entries = party.entries ?? [];

  return (
    <div className="pp">
      <div className="pp-head">
        <div>
          <h1>{party.name || 'Party'}</h1>
          <p>
            The party is on. Friends scan the code, pick a name and add songs from their phone. The music plays here; you decide what
            stays in the list.
          </p>
          <div className="actions">
            {info.join?.url && (
              <>
                <button type="button" className="pill is-primary pp-tap" onClick={() => setBig(true)}>
                  Show code full screen
                </button>
                <button type="button" className="pill pp-tap" onClick={() => copy(info.join?.url ?? '', 'Join link')}>
                  Copy link
                </button>
              </>
            )}
            {ending ? (
              <>
                <button
                  type="button"
                  className="pill is-primary pp-tap"
                  onClick={async () => {
                    const ended = await attempt(() => hostParty.end());
                    if (ended) onInfo(ended);
                    setEnding(false);
                  }}
                >
                  End it for everyone
                </button>
                <button type="button" className="pill pp-tap" onClick={() => setEnding(false)}>
                  Keep going
                </button>
              </>
            ) : (
              <button type="button" className="pill pp-tap" onClick={() => setEnding(true)}>
                End party
              </button>
            )}
          </div>
        </div>
        <JoinCard info={info} onLan={onLan} onBig={() => setBig(true)} />
      </div>

      <div className="pp-now">
        <PartyCover track={now?.track ?? null} size={56} />
        <div className="pp-row-text">
          <small>Playing now</small>
          <b>{now ? now.track.title : 'Nothing from the party yet'}</b>
          <small>
            {now
              ? `${now.track.artist}${now.fromFlow ? ' · from Flow' : now.proposerNick ? ` · added by ${now.proposerNick}` : ''}`
              : 'The first song a friend adds starts playing.'}
          </small>
        </div>
        {party.skip.enabled && now && (
          <small className="pp-skip">
            Skip votes {party.skip.votes} of {party.skip.needed}
          </small>
        )}
      </div>

      <div className="pp-cols">
        <div>
          <section aria-label="Coming up">
            <h2>Coming up</h2>
            <EntryList entries={entries} votes={party.rules.votes} act={act} />
          </section>
          <section aria-label="Friends">
            <h2>Friends · {(party.guests ?? []).length}</h2>
            <GuestList party={party} act={act} />
          </section>
          {failed.length > 0 && (
            <section aria-label="Could not be played">
              <h2>Could not be played</h2>
              <ul className="pp-list">
                {failed.map((item) => (
                  <li key={item.entryId} className="pp-row">
                    <PartyCover track={item.track} size={36} />
                    <div className="pp-row-text">
                      <b>{item.track.title}</b>
                      <small>
                        {item.track.artist} · added by {item.proposerNick || 'the host'} · dropped {when(item.at)}
                      </small>
                    </div>
                  </li>
                ))}
              </ul>
            </section>
          )}
          {banned.length > 0 && (
            <section aria-label="Blocked devices">
              <h2>Blocked devices</h2>
              <ul className="pp-list">
                {banned.map((ban) => {
                  const text = banText(ban);
                  return (
                    <li key={ban.id} className="pp-row">
                      <i className="pp-dot" aria-hidden="true" />
                      <div className="pp-row-text">
                        <b>{text.title}</b>
                        <small>{text.note ? `${text.note} · ` : ''}cannot join until unblocked or the party ends</small>
                      </div>
                      <span className="pp-row-actions">
                        <button
                          type="button"
                          className="pp-btn"
                          aria-label={`Unblock ${text.title}`}
                          onClick={async () => {
                            const next = await attempt(() => hostParty.unban(ban.id));
                            if (next) onInfo(next);
                            else reload();
                          }}
                        >
                          Unblock
                        </button>
                      </span>
                    </li>
                  );
                })}
              </ul>
            </section>
          )}
        </div>
        <section aria-label="House rules">
          <h2>House rules</h2>
          <RulesEditor rules={rules} onChange={(patch) => void patchRules(patch)} />
        </section>
      </div>
      {isMock && <p className="pp-note">Demo party: the friends, votes and codes are made up and nothing leaves this page.</p>}
      {big && <BigCode info={info} onClose={closeBig} />}
    </div>
  );
}

function PartyTab() {
  const [info, setInfo] = useState<PartyInfo | null>(null);
  const [error, setError] = useState('');
  const [nonce, setNonce] = useState(0);
  const reload = useCallback(() => setNonce((n) => n + 1), []);

  /** A whole PartyInfo from the engine. Its snapshot does not replace a newer one the stream already delivered. */
  const takeInfo = useCallback((next: PartyInfo) => {
    setInfo((current) => (next.party && current?.party ? { ...next, party: newerSnapshot(current.party, next.party) } : next));
  }, []);
  /** A snapshot alone: `lan`, `join` and `banned` stay as they are. */
  const takeSnapshot = useCallback((snapshot: PartySnapshot) => {
    setInfo((current) => (current?.active ? { ...current, party: newerSnapshot(current.party, snapshot) } : current));
  }, []);

  useEffect(() => {
    const control = new AbortController();
    hostParty.info(control.signal).then(
      (next) => {
        if (control.signal.aborted) return;
        takeInfo(next);
        setError('');
      },
      (failure: unknown) => {
        if (!isAbort(failure) && !control.signal.aborted) setError(explain(failure));
      },
    );
    return () => control.abort();
  }, [nonce]);

  // Live snapshots while a party runs. When the stream says it is over, ask again what there is.
  const active = info?.active ?? false;
  useEffect(() => {
    if (!active) return;
    return hostParty.follow({
      onParty: takeSnapshot,
      onEnd: reload,
    });
  }, [active, reload, takeSnapshot]);

  const onLan = async (enabled: boolean, addr?: string) => {
    await attempt(() => hostParty.setLan(enabled, addr));
    reload();
  };

  if (!info) return error ? <ErrorState message={error} onRetry={reload} /> : <Loading label="Loading the party" rows={5} />;
  if (!info.active || !info.party) return <StartParty info={info} onInfo={setInfo} onLan={onLan} />;
  return <RunningParty info={info} onInfo={takeInfo} onSnapshot={takeSnapshot} reload={reload} onLan={onLan} />;
}

/* ---------- phone remote ---------- */

function Pairing({ remote, onRemote, onPaired }: { remote: RemoteInfo; onRemote: (remote: RemoteInfo) => void; onPaired: () => void }) {
  const { pairing } = remote;
  const left = useCountdown(pairing.active ? new Date(pairing.expiresAt).getTime() : 0);
  const devices = useRef(remote.devices);

  // While a code is out: notice when a phone used it, or when it ran out.
  useEffect(() => {
    devices.current = remote.devices;
    if (!pairing.active) return;
    const control = new AbortController();
    const timer = window.setInterval(() => {
      hostParty.remote(control.signal).then(
        (next) => {
          if (control.signal.aborted) return;
          if (next.devices > devices.current) {
            notify('Phone paired.');
            onPaired();
          }
          if (next.pairing.active !== pairing.active || next.devices !== devices.current) onRemote(next);
        },
        () => {},
      );
    }, 2500);
    return () => {
      window.clearInterval(timer);
      control.abort();
    };
  }, [pairing.active, pairing.code, remote.devices]);

  if (!pairing.active) {
    return (
      <div className="pp-card pp-pair">
        <div className="pp-line">
          <div>
            <b>Pair a phone</b>
            <small>Shows a code for five minutes. Scan it or type it on the phone; it works once.</small>
          </div>
          <button
            type="button"
            className="pill is-primary pp-tap"
            onClick={async () => {
              const next = await attempt(() => hostParty.startPairing());
              if (next) onRemote(next);
            }}
          >
            Pair a phone
          </button>
        </div>
      </div>
    );
  }
  return (
    <div className="pp-card pp-pair is-active">
      <QrCode qr={pairing.qr} size={176} label="QR code to pair a phone" />
      <div className="pp-pair-text">
        <b>Scan with the phone’s camera</b>
        <small>
          Or open <span className="pp-mono">{remote.lan.url}/remote</span> on the phone and type this code:
        </small>
        <div className="pp-code" aria-label={`Pairing code ${pairing.code.split('').join(' ')}`}>
          {pairing.code}
        </div>
        <small aria-live="off">{left > 0 ? `Works once, for ${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')} more.` : 'This code has run out.'}</small>
        <div className="actions">
          <button
            type="button"
            className="pill pp-tap"
            onClick={async () => {
              const next = await attempt(() => hostParty.cancelPairing());
              if (next) onRemote(next);
            }}
          >
            Stop pairing
          </button>
          <button
            type="button"
            className="pill pp-tap"
            onClick={async () => {
              const next = await attempt(() => hostParty.startPairing());
              if (next) onRemote(next);
            }}
          >
            New code
          </button>
        </div>
      </div>
    </div>
  );
}

function Devices({ devices, reload }: { devices: RemoteSession[]; reload: () => void }) {
  const paired = devices.filter((d) => d.role === 'host');
  if (paired.length === 0) return <Empty>No phone is paired with this computer.</Empty>;
  return (
    <>
      <ul className="pp-list">
        {paired.map((device) => {
          const text = deviceText(device);
          return (
          <li key={device.id} className="pp-row">
            <span className="pp-device" aria-hidden="true">
              <Icon name="device" />
            </span>
            <div className="pp-row-text">
              <b>{text.title}</b>
              <small>
                {text.note && `${text.note} · `}
                {device.lastSeen ? `last seen ${when(device.lastSeen)}` : `paired ${when(device.createdAt)}`}
              </small>
            </div>
            <span className="pp-row-actions">
              {device.current ? (
                <button type="button" className="pp-btn" onClick={() => void session.unpair()}>
                  Disconnect
                </button>
              ) : (
                <button
                  type="button"
                  className="pp-btn"
                  aria-label={`Unpair ${text.title}`}
                  onClick={async () => {
                    await attempt(() => hostParty.revoke(device.id));
                    reload();
                  }}
                >
                  Unpair
                </button>
              )}
            </span>
          </li>
          );
        })}
      </ul>
      {paired.length > 1 && (
        <button
          type="button"
          className="text-btn pp-more"
          onClick={async () => {
            await attempt(() => hostParty.revokeAll());
            reload();
          }}
        >
          Unpair every device
        </button>
      )}
    </>
  );
}

function PhoneTab() {
  const [remote, setRemote] = useState<RemoteInfo | null>(null);
  const [devices, setDevices] = useState<RemoteSession[]>([]);
  const [error, setError] = useState('');
  const [nonce, setNonce] = useState(0);
  const reload = useCallback(() => setNonce((n) => n + 1), []);
  const paired = useSession((s) => s.paired);

  // While the engine is still trying to bring access back, look again now and then.
  const pending = remote?.lan.restore === 'pending';
  useEffect(() => {
    if (!pending) return;
    const timer = window.setInterval(reload, 5000);
    return () => window.clearInterval(timer);
  }, [pending, reload]);

  useEffect(() => {
    const control = new AbortController();
    Promise.all([hostParty.remote(control.signal), hostParty.devices(control.signal)]).then(
      ([nextRemote, nextDevices]) => {
        if (control.signal.aborted) return;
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

  if (!remote) return error ? <ErrorState message={error} onRetry={reload} /> : <Loading label="Loading paired devices" rows={4} />;

  const onLan = async (enabled: boolean, addr?: string) => {
    // Switched on by hand after a restart that did not bring it back: "keep it on" still stands, at the new address.
    const keep = enabled && !paired && remote.lan.restore ? true : undefined;
    const next = await attempt(() => hostParty.setLan(enabled, addr, keep));
    if (next) setRemote(next);
    reload();
  };
  /** After a restart that did not bring access back: on again where this computer is now, and kept on there. */
  const onRestore = async () => {
    const next = await attempt(() => hostParty.setLan(true, undefined, true));
    if (next) setRemote(next);
    reload();
  };
  /** "Keep it on" is sent with the address in use, so the setting remembers that one. */
  const onKeep = async (keep: boolean) => {
    const host = lanTarget(remote.lan)?.host ?? '';
    const addr = (remote.lan.candidates ?? []).includes(host) ? host : undefined;
    const next = await attempt(() => hostParty.setLan(true, addr, keep));
    if (next) setRemote(next);
    else reload();
  };

  return (
    <div className="pp pp-phone">
      <div className="pp-head">
        <div>
          <h1>Phone &amp; home</h1>
          <p>
            Control the music playing on this computer from your phone, or from another app on your home network such as Home
            Assistant. Everything here stays on your Wi-Fi.
          </p>
        </div>
      </div>
      {!paired && <RestoreNotice lan={remote.lan} onSwitch={onRestore} />}
      <p className="pp-warn">
        <b>A paired phone can do everything this app can.</b> It controls playback, changes settings, signs the Deezer account in or out
        and can pair more devices. Pair only your own devices and unpair one that is lost.
      </p>
      <LanControl
        lan={remote.lan}
        onChange={onLan}
        note={paired ? 'Off.' : 'Off. Nothing outside this computer can reach the app.'}
        onKeep={paired ? undefined : onKeep}
      />
      {remote.lan.enabled ? (
        <Pairing remote={remote} onRemote={setRemote} onPaired={reload} />
      ) : (
        <p className="pp-note">Switch network access on to pair a phone. Switching it off again unpairs every phone.</p>
      )}
      <section aria-label="Paired devices">
        <h2>Paired devices</h2>
        <Devices devices={devices} reload={reload} />
      </section>
      <OtherApps lan={remote.lan} local={!paired} onLan={onLan} onKeep={onKeep} />
      {isMock && <p className="pp-note">Demo: the addresses, codes and devices here are made up.</p>}
    </div>
  );
}

/* ---------- screen ---------- */

export function Party({ tab }: { tab?: string }) {
  const active = tab === 'phone' ? 'phone' : 'party';
  return (
    <div className="party-screen">
      <div className="tabs-wrap">
        <Tabs label="Phone & party" tabs={tabs} value={active} onChange={(id) => navigate(id === 'phone' ? '/party/phone' : '/party', { replace: true })} />
      </div>
      {active === 'party' ? <PartyTab /> : <PhoneTab />}
    </div>
  );
}
