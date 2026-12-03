import { useState } from 'react';
import type { CSSProperties } from 'react';
import { isMock } from '../api/config';
import { percent } from '../data/format';
import { source, useResource } from '../data/useResource';
import { Link } from '../router';
import { Tabs, Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { OutputList, PresetChips } from '../components/panels';
import { player, useEqPreset, usePlayer } from '../state/player';
import { session, useSession } from '../state/session';

const settingsTabs = [
  { id: 'sound', label: 'Sound' },
  { id: 'downloads', label: 'Downloads' },
  { id: 'account', label: 'Account' },
  { id: 'about', label: 'About' },
] as const;

type SettingsTab = (typeof settingsTabs)[number]['id'];

/** Minutes; 0 is off. "Change" walks through them. */
const sleepSteps = [30, 45, 60, 0];

const qualityLabels = ['128', '320', 'FLAC'];

function Sound() {
  const preset = useEqPreset();
  const eq = usePlayer((s) => s.eq);
  const settings = usePlayer((s) => s.settings);
  const sleep = usePlayer((s) => s.sleep);
  // Position in the cycle is kept here: the engine reports the time left, not the step that was picked.
  const [sleepStep, setSleepStep] = useState(-1);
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

export function Settings() {
  const [tab, setTab] = useState<SettingsTab>('sound');
  return (
    <div className="settings">
      <div className="settings-top">
        <div className="tabs-wrap">
          <Tabs label="Settings" tabs={settingsTabs} value={tab} onChange={setTab} />
        </div>
        {/* Not a setting of this window, but this is where people look for it. */}
        <Link className="settings-party" to="/party">
          <span className="more-icon">
            <Icon name="party" />
          </span>
          <span>
            <b>Phone &amp; party</b>
            <small>Your phone as a remote, friends adding songs, Home Assistant</small>
          </span>
          <Icon name="chevron" />
        </Link>
      </div>
      {tab === 'sound' && <Sound />}
      {tab === 'downloads' && (isMock ? <DemoDownloads /> : <EngineDownloads />)}
      {tab === 'account' && <Account />}
      {tab === 'about' && <About />}
    </div>
  );
}
