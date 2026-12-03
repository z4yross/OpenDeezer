import { useEffect, useState } from 'react';
import type { CSSProperties } from 'react';
import { api, errorText, isAbort } from '../api/client';
import { isMock } from '../api/config';
import { ambientLine } from '../data/ambient';
import { discordLine, discordSwitchable } from '../data/discord';
import type { DiscordView } from '../data/discord';
import { percent } from '../data/format';
import { source, useResource } from '../data/useResource';
import { setAmbient, useAmbient } from '../state/ambient';
import { notify } from '../state/notice';
import { Link } from '../router';
import { Tabs, Toggle } from '../components/bits';
import { ConnectSetting } from '../components/Connect';
import { Icon } from '../components/Icon';
import { TunedOutSetting } from '../components/NotForMe';
import { OutputList, PresetChips } from '../components/panels';
import { ProfileSetting } from '../components/ProfileSwitch';
import { useSeeThrough } from '../desktop/shell';
import { seeThroughAvailable, setSeeThrough } from '../desktop/seeThrough';
import { player, useEqPreset, usePlayer } from '../state/player';
import { session, useSession } from '../state/session';

const settingsTabs = [
  { id: 'sound', label: 'Sound' },
  { id: 'downloads', label: 'Downloads' },
  { id: 'account', label: 'Account' },
  { id: 'window', label: 'Window' },
  { id: 'about', label: 'About' },
] as const;

type SettingsTab = (typeof settingsTabs)[number]['id'];

/** The tabs this page offers: Window only in a desktop window that can show through. */
const shownTabs = () => settingsTabs.filter((t) => t.id !== 'window' || seeThroughAvailable());

/** Minutes; 0 is off. "Change" walks through them. */
const sleepSteps = [30, 45, 60, 0];

const qualityLabels = ['128', '320', 'FLAC'];

function SleepSetting() {
  const sleep = usePlayer((s) => s.sleep);
  // Position in the cycle is kept here: the engine reports the time left, not the step that was picked.
  const [sleepStep, setSleepStep] = useState(-1);
  return (
    <div className="setting">
      <div>
        <b>Sleep timer</b>
        <small>{sleep === 'Off' ? 'Off' : `Stops in ${sleep}`}</small>
      </div>
      <button
        type="button"
        className="chip"
        onClick={() => {
          // From "off" the first press arms 30 minutes; after that it walks 45, 60, off.
          const from = sleepStep >= 0 ? sleepStep : sleep === 'Off' ? sleepSteps.length - 1 : 0;
          const next = (from + 1) % sleepSteps.length;
          setSleepStep(next);
          player.setSleep(sleepSteps[next]);
        }}
      >
        Change
      </button>
    </div>
  );
}

function Sound() {
  const preset = useEqPreset();
  const eq = usePlayer((s) => s.eq);
  const settings = usePlayer((s) => s.settings);
  const flat = !eq.enabled;
  const preamp = eq.preampDb;

  return (
    <div className="sound-cols">
      <div>
        <h2>Equalizer</h2>
        <PresetChips />
        <div className="bands" role="img" aria-label={`Equalizer curve: ${flat ? 'Flat' : preset.name}`}>
          {eq.bands.map((band, i) => (
            <div key={band} style={{ '--gain': flat ? 0 : (eq.gains[i] ?? 0) } as CSSProperties}>
              <i />
              <u />
              <span>{band}</span>
            </div>
          ))}
        </div>
        <div className="sound-foot">
          <span>Preamp {preamp > 0 ? '+' : preamp < 0 ? '−' : ''}{Math.abs(preamp).toFixed(1)} dB</span>
          <button type="button" className="text-btn" onClick={() => player.setEqPreset('flat')}>
            Reset
          </button>
          <button type="button" className="text-btn" aria-pressed={flat} onClick={() => player.setEqEnabled(flat)}>
            {flat ? 'Back to preset' : 'Compare with flat'}
          </button>
        </div>
      </div>
      <div>
        <h2>Output</h2>
        <OutputList />
        <h2 className="sound-playback">Playback</h2>
        <div className="setting">
          <div>
            <b>Quality</b>
            <small>What Deezer sends when available</small>
          </div>
          <Tabs
            label="Quality"
            tabs={settings.qualities.map((q) => ({ id: String(q), label: qualityLabels[q] ?? String(q) }))}
            value={String(settings.quality)}
            onChange={(id) => player.updateSettings({ quality: Number(id) })}
          />
        </div>
        <div className="setting">
          <div>
            <b>Gapless</b>
            <small>No silence between album tracks</small>
          </div>
          <Toggle label="Gapless" on={settings.gapless} onChange={(gapless) => player.updateSettings({ gapless })} />
        </div>
        <div className="setting">
          <div>
            <b>Crossfade</b>
            <small>{settings.crossfade === 0 ? 'Off' : `${settings.crossfade} seconds`}</small>
          </div>
          <input
            className="range range-thin setting-range"
            type="range"
            min={0}
            max={settings.crossfadeMax}
            value={settings.crossfade}
            aria-label="Crossfade seconds"
            style={{ '--pct': percent(settings.crossfade, settings.crossfadeMax) } as CSSProperties}
            onChange={(e) => player.updateSettings({ crossfade: Number(e.target.value) })}
          />
        </div>
        <div className="setting">
          <div>
            <b>ReplayGain</b>
            <small>Even out loudness between tracks</small>
          </div>
          <Toggle label="ReplayGain" on={settings.replayGain} onChange={(replayGain) => player.updateSettings({ replayGain })} />
        </div>
        <SleepSetting />
        <TunedOutSetting />
      </div>
    </div>
  );
}

function DemoDownloads() {
  const [keepDownloads, setKeepDownloads] = useState(true);
  const folder = usePlayer((s) => s.settings.downloadDir);
  return (
    <div className="settings-narrow">
      <h2>Downloads</h2>
      <div className="setting">
        <div>
          <b>Folder</b>
          <small>{folder}</small>
        </div>
        <button type="button" className="chip">
          Change
        </button>
      </div>
      <div className="setting">
        <div>
          <b>Download what I keep</b>
          <small>Kept albums and playlists go to disk on their own</small>
        </div>
        <Toggle label="Download what I keep" on={keepDownloads} onChange={setKeepDownloads} />
      </div>
      <div className="setting">
        <div>
          <b>On disk</b>
          <small>14.6 GB of 47 GB free on D:</small>
        </div>
        <Link className="chip" to="/downloads">
          <Icon name="download" />
          Manage
        </Link>
      </div>
    </div>
  );
}

/**
 * With the engine: the folder it reports and the way to this session's
 * downloads. Automatic downloads and disk usage do not exist there, and a
 * browser has no folder picker to change the folder with.
 */
function EngineDownloads() {
  const folder = usePlayer((s) => s.settings.downloadDir);
  return (
    <div className="settings-narrow">
      <h2>Downloads</h2>
      <div className="setting">
        <div>
          <b>Folder</b>
          <small>{folder || 'The default folder'}</small>
        </div>
      </div>
      <div className="setting">
        <div>
          <b>This session</b>
          <small>What was downloaded from this window</small>
        </div>
        <Link className="chip" to="/downloads">
          <Icon name="download" />
          Manage
        </Link>
      </div>
    </div>
  );
}

/**
 * Discord Rich Presence. The switch lives in the engine (discord.json), so it
 * holds for every window and survives a restart. The demo data keeps it here.
 */
function DiscordSetting() {
  const [view, setView] = useState<DiscordView>(() =>
    isMock ? { state: 'ready', status: { enabled: true, configured: true } } : { state: 'loading' },
  );
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    if (isMock) return;
    const control = new AbortController();
    api.discord(control.signal).then(
      (status) => setView({ state: 'ready', status }),
      (error: unknown) => {
        if (!isAbort(error)) setView({ state: 'error', error: errorText(error) });
      },
    );
    return () => control.abort();
  }, []);
  const on = view.state === 'ready' && view.status.enabled;
  const change = (enabled: boolean) => {
    if (view.state !== 'ready' || saving) return;
    const before = view.status;
    // Shown at once; the engine's answer settles it.
    setView({ state: 'ready', status: { ...before, enabled } });
    if (isMock) return;
    setSaving(true);
    api
      .setDiscord(enabled)
      .then(
        (status) => setView({ state: 'ready', status }),
        (error: unknown) => {
          setView({ state: 'ready', status: before });
          notify(`Discord: ${errorText(error)}`);
        },
      )
      .finally(() => setSaving(false));
  };
  return (
    <div className="setting">
      <div>
        <b>Show on Discord</b>
        <small>{discordLine(view)}</small>
      </div>
      {discordSwitchable(view) && <Toggle label="Show on Discord" on={on} onChange={change} />}
    </div>
  );
}

/**
 * Ambient lights: the colours of the playing cover on the owner's Home
 * Assistant lights. The switch lives in the engine (ambient.json); Home
 * Assistant mirrors it and picks the lights.
 */
function AmbientSetting() {
  const status = useAmbient((v) => v.status);
  const connected = useAmbient((v) => v.connected);
  return (
    <div className="setting">
      <div>
        <b>Ambient lights</b>
        <small>{ambientLine({ status, connected })}</small>
      </div>
      {status && <Toggle label="Ambient lights" on={status.enabled} onChange={setAmbient} />}
    </div>
  );
}

function Account() {
  const account = useSession((s) => s.auth?.account ?? null);
  const [leaving, setLeaving] = useState(false);
  if (isMock) {
    return (
      <div className="settings-narrow">
        <h2>Account</h2>
        <div className="setting">
          <div>
            <b>Deezer</b>
            <small>Signed in on this computer. The session is kept by the engine, in its own config folder.</small>
          </div>
          <Link className="chip" to="/login">
            Sign out
          </Link>
        </div>
        <ProfileSetting />
        <ConnectSetting />
        <DiscordSetting />
        <AmbientSetting />
      </div>
    );
  }
  const plan = account?.offer || (account?.canHifi ? 'HiFi' : account?.premium ? 'Premium' : 'Free');
  return (
    <div className="settings-narrow">
      <h2>Account</h2>
      <div className="setting">
        <div>
          <b>{account?.name || 'Deezer'}</b>
          <small>{plan} · signed in on this computer. The session is kept by the engine, in its own config folder.</small>
        </div>
        <button
          type="button"
          className="chip"
          disabled={leaving}
          onClick={() => {
            setLeaving(true);
            void session.logout().finally(() => setLeaving(false));
          }}
        >
          {leaving ? 'Signing out' : 'Sign out'}
        </button>
      </div>
      <ProfileSetting />
      <ConnectSetting />
      <DiscordSetting />
      <AmbientSetting />
    </div>
  );
}

/** The desktop window's own look (desktop/seeThrough.ts). Offered only where the window can show through. */
function WindowSettings() {
  const { on, opacity } = useSeeThrough();
  return (
    <div className="settings-narrow">
      <h2>Window</h2>
      <div className="setting">
        <div>
          <b>Transparent</b>
          <small>The solid background goes and what is behind the window shows through the big letters and the cover's colours. Text, covers and controls stay.</small>
        </div>
        <Toggle label="Transparent" on={on} onChange={(next) => setSeeThrough({ on: next })} />
      </div>
      <div className="setting">
        <div>
          <b>Background</b>
          <small>{!on ? 'With the window transparent' : opacity === 0 ? 'Fully clear' : `${opacity}% tint behind the letters`}</small>
        </div>
        <input
          className="range range-thin setting-range"
          type="range"
          min={0}
          max={100}
          step={5}
          value={opacity}
          disabled={!on}
          aria-label="Background opacity, percent"
          style={{ '--pct': `${opacity}%` } as CSSProperties}
          onChange={(e) => setSeeThrough({ opacity: Number(e.target.value) })}
        />
      </div>
    </div>
  );
}

function About() {
  const about = useResource('about', (signal) => source.about(signal));
  return (
    <div className="settings-narrow">
      <h2>About</h2>
      <p className="about">
        OpenDeezer is an open-source player for a Deezer account you already have. Nothing is sold or promoted here.{' '}
        {about.status === 'ready' ? about.data : about.status === 'error' ? about.error : ''}
      </p>
    </div>
  );
}

/**
 * Settings on a device that joined through the link. The sound settings, the
 * downloads and the Deezer account are the computer's: the engine does not
 * let a device change them, so they are shown as they are, not offered. What
 * is the device's own is the sleep timer and its connection.
 */
function DeviceSettings() {
  const settings = usePlayer((s) => s.settings);
  const label = useSession((s) => s.label);
  const [leaving, setLeaving] = useState(false);
  const sound = [
    `Quality ${qualityLabels[settings.quality] ?? settings.quality}`,
    settings.gapless ? 'gapless' : 'not gapless',
    settings.crossfade === 0 ? 'no crossfade' : `crossfade ${settings.crossfade} s`,
    settings.replayGain ? 'ReplayGain on' : 'ReplayGain off',
  ].join(' · ');
  return (
    <div className="settings">
      <div className="settings-narrow">
        <h2>Playback</h2>
        <SleepSetting />
        <TunedOutSetting />
        <div className="setting">
          <div>
            <b>Sound on the computer</b>
            <small>{sound}. The sound settings, the equalizer and the output device are changed on the computer.</small>
          </div>
        </div>
        <h2 className="sound-playback">This phone</h2>
        <div className="setting">
          <div>
            <b>{label || 'Connected to the computer'}</b>
            <small>Controls the music on the computer. The account, the settings and the downloads stay there.</small>
          </div>
          <button
            type="button"
            className="chip"
            disabled={leaving}
            onClick={() => {
              setLeaving(true);
              void session.leave().finally(() => setLeaving(false));
            }}
          >
            {leaving ? 'Disconnecting' : 'Disconnect this phone'}
          </button>
        </div>
      </div>
      <About />
    </div>
  );
}

export function Settings() {
  const [tab, setTab] = useState<SettingsTab>('sound');
  const device = useSession((s) => s.device);
  if (device) return <DeviceSettings />;
  return (
    <div className="settings">
      <div className="settings-top">
        <div className="tabs-wrap">
          <Tabs label="Settings" tabs={shownTabs()} value={tab} onChange={setTab} />
        </div>
        {/* Not a setting of this window, but this is where people look for it. */}
        <Link className="settings-remote" to="/remote">
          <span className="more-icon">
            <Icon name="phone" />
          </span>
          <span>
            <b>Remote</b>
            <small>Your phone as a remote for this computer, Home Assistant</small>
          </span>
          <Icon name="chevron" />
        </Link>
      </div>
      {tab === 'sound' && <Sound />}
      {tab === 'downloads' && (isMock ? <DemoDownloads /> : <EngineDownloads />)}
      {tab === 'account' && <Account />}
      {tab === 'window' && seeThroughAvailable() && <WindowSettings />}
      {tab === 'about' && <About />}
    </div>
  );
}
