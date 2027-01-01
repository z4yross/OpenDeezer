/** App chrome: top bar, dock, mobile bar and the mini now-playing bar. */
import { createContext, useContext, useEffect } from 'react';
import type { CSSProperties } from 'react';
import { artistOf } from '../data/catalog';
import { useControlled } from '../state/connect';
import { AmbientChip } from './AmbientChip';
import { ConnectChip, HolderNote } from './Connect';
import { PrivateBadge } from './PrivateChip';
import { ProfileChip } from './ProfileSwitch';
import { QualityChip } from './QualityChip';
import { SleepChip } from './SleepChip';
import { percent } from '../data/format';
import { titleParts, withNotes } from '../data/titleParts';
import { source } from '../data/useResource';
import { Link, goBack, navigate, useCanGoBack } from '../router';
import type { Route } from '../router';
import { mixes, useMixes } from '../state/mixes';
import { useIsDevice } from '../state/session';
import { player, useCurrentTrack, useDuration, useEqPreset, useIsEpisode, useOutput, usePlayer } from '../state/player';
import { KeepToggle } from './bits';
import { Cover } from './Cover';
import { Icon } from './Icon';
import { Logo } from './Logo';
import type { IconName } from './Icon';
import type { PanelTab } from './panels';
import { SkipButton, VolumeSlider } from './Transport';
import { WindowControls } from './WindowChrome';

/** Lets a screen open the now-playing panel (queue, lyrics...) where it is not always visible. */
export const ShellContext = createContext<{ openPanel: (tab: PanelTab) => void }>({ openPanel: () => {} });
export const useShell = () => useContext(ShellContext);

export const SEARCH_INPUT_ID = 'search-input';

/** Start Flow, a Flow mood or a mix by id, and show Flow. */
export function startStation(id: string, label: string): void {
  player.play({ kind: id === 'flow' ? 'flow' : 'station', id, label });
  navigate('/');
}

/* ---------- sections ---------- */

interface Section {
  id: string;
  label: string;
  icon: IconName;
  to: string;
}

export const sections: Section[] = [
  { id: 'flow', label: 'Flow', icon: 'flow', to: '/' },
  { id: 'home', label: 'Home', icon: 'home', to: '/home' },
  { id: 'kept', label: 'Kept', icon: 'heart', to: '/kept' },
  { id: 'charts', label: 'Charts', icon: 'chart', to: '/charts' },
  { id: 'podcasts', label: 'Podcasts', icon: 'mic', to: '/podcasts' },
  { id: 'history', label: 'History', icon: 'history', to: '/history' },
  { id: 'downloads', label: 'Downloads', icon: 'download', to: '/downloads' },
  { id: 'settings', label: 'Settings', icon: 'eq', to: '/settings' },
];

/**
 * Which dock item a route belongs to. Album pages sit under Kept, as in the sketches. Search results,
 * artists and lyrics are reached from the field or from a track, so they belong to no item ('').
 */
export function sectionOf(route: Route): string {
  const head = route.segments[0] ?? 'flow';
  if (head === 'album' || head === 'playlist') return 'kept';
  // The mixes are Flow's.
  if (head === 'mixes') return 'flow';
  return sections.some((s) => s.id === head) ? head : '';
}

/* ---------- back ---------- */

/** Reached from the More list on a phone, so that is where "back" lands when there is no history. */
const underMore = ['charts', 'podcasts', 'history', 'downloads', 'settings', 'remote', 'tuned-out'];

/** Where "back" goes when the app was opened straight on this route. */
export function parentOf(route: Route, mobile: boolean): string {
  const head = route.segments[0] ?? '';
  if (head === 'lyrics') return '/';
  // The mixes are reached from Flow; an open editor goes back to the list.
  if (head === 'mixes') return route.segments.length > 1 ? '/mixes' : '/';
  if (head === 'album' || head === 'playlist') return '/kept';
  if (mobile && underMore.includes(head)) return '/more';
  if (head === 'podcasts' && route.segments.length > 1) return '/podcasts';
  return '/home';
}

/** True for a screen that is not itself an item of the dock (or of the phone's bar). */
export function isSubRoute(route: Route, mobile: boolean): boolean {
  const head = route.segments[0] ?? '';
  if (head === '') return false;
  if (mobile) return !['home', 'kept', 'more'].includes(head);
  if (head === 'podcasts') return route.segments.length > 1;
  return !sections.some((s) => s.id === head);
}

/**
 * The way out of a screen the dock does not list (lyrics, an album, search results...). The desktop
 * window has no browser button, so this is the only visible one there. Alt+Left, the mouse's back
 * button and Escape on Lyrics do the same (see App.tsx).
 */
export function BackButton({ route, mobile = false }: { route: Route; mobile?: boolean }) {
  const canGoBack = useCanGoBack();
  const sub = isSubRoute(route, mobile);
  return (
    <button
      type="button"
      className={mobile ? 'icon-btn back-btn' : 'chip is-icon back-btn'}
      aria-label="Back"
      title="Back (Alt+Left)"
      disabled={!sub && !canGoBack}
      onClick={() => goBack(parentOf(route, mobile))}
    >
      <Icon name="chevron" />
    </button>
  );
}

/* ---------- top bar ---------- */

export function SearchField({ route, autoFocus = false, short = false }: { route: Route; autoFocus?: boolean; short?: boolean }) {
  const onSearch = route.segments[0] === 'search';
  const value = onSearch ? (route.query.get('q') ?? '') : '';
  return (
    <label className="find">
      <Icon name="search" />
      <input
        id={SEARCH_INPUT_ID}
        type="search"
        placeholder={short ? 'Search' : 'Search tracks, albums, artists'}
        enterKeyHint="search"
        aria-label="Search tracks, albums, artists"
        autoComplete="off"
        spellCheck={false}
        autoFocus={autoFocus}
        value={value}
        onChange={(e) => {
          const q = e.target.value;
          navigate(q ? `/search?q=${encodeURIComponent(q)}` : '/search', { replace: onSearch });
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && !onSearch) navigate('/search');
          // On a phone, "search" on the keyboard puts the keyboard away so the results show.
          else if (e.key === 'Enter' && short) e.currentTarget.blur();
          if (e.key === 'Escape') e.currentTarget.blur();
        }}
      />
      <kbd aria-hidden="true">/</kbd>
    </label>
  );
}

/** A saved varied Flow: its lanes interleaved, played by the engine. */
export function startMix(id: string, name: string): void {
  player.play({ kind: 'mix', id, label: name });
  navigate('/');
}

/**
 * Flow, its moods and the listener's saved mixes. Lives at the top of the Flow screen; the top bar is the search
 * field's. A joined device starts the saved mixes too; making and editing them is the computer's.
 */
export function MoodChips() {
  const playingFrom = usePlayer((s) => s.source);
  const device = useIsDevice();
  const saved = useMixes((s) => s.data.mixes);
  useEffect(() => {
    mixes.ensure();
  }, []);
  const moods = source.flowMoods();
  const moodChip = (mood: { id: string; label: string }) => {
    const on = playingFrom === mood.label;
    return (
      <button key={mood.id} type="button" className={`chip${on ? ' is-on' : ''}`} aria-pressed={on} onClick={() => startStation(mood.id, mood.label)}>
        {mood.id === 'flow' && <Icon name="flow" />}
        {mood.label}
      </button>
    );
  };
  return (
    <div className="moods" role="group" aria-label="What Flow sends">
      {/* Flow first, then the way to the mixes: a long row is clipped at its end, never there. */}
      {moods.slice(0, 1).map(moodChip)}
      {device ? (
        <Link className="chip" to="/mixes" aria-label="Mixes: the Flow mixes saved on the computer" title="Mixes">
          <Icon name="flow" />
          Mixes
        </Link>
      ) : (
        <Link className="chip" to="/mixes" aria-label="Mixes: make and edit your own Flow mixes" title="Your mixes">
          <Icon name="plus" />
          Mixes
        </Link>
      )}
      {(saved ?? []).map((mix) => {
        const on = playingFrom === mix.name;
        return (
          <button key={mix.id} type="button" className={`chip${on ? ' is-on' : ''}`} aria-pressed={on} onClick={() => startMix(mix.id, mix.name)}>
            {mix.name}
          </button>
        );
      })}
      {moods.slice(1).map(moodChip)}
    </div>
  );
}

export function TopBar({ route }: { route: Route }) {
  const output = useOutput();
  const preset = useEqPreset();
  // The output device, the equalizer and Remote are the computer's: a joined device is not offered them.
  // Nor is this window while it controls another device: they belong to the device that plays.
  const device = useIsDevice();
  const remote = useControlled() !== null;
  return (
    <header className="topbar">
      <Link to="/" className="wordmark">
        <Logo size={34} bare />
        <span className="wordmark-name">OpenDeezer</span>
      </Link>
      <BackButton route={route} />
      <SearchField route={route} />
      <span className="spacer" />
      <div className="status">
        <span className="status-volume">
          <Icon name="volume" />
          <VolumeSlider />
        </span>
        {!device && !remote && (
          <button type="button" className="chip has-label" onClick={player.cycleOutput} aria-label={`Output: ${output.name}. Switch output`}>
            <Icon name="device" />
            <span className="chip-label">{output.short}</span>
          </button>
        )}
        <PrivateBadge />
        <ConnectChip />
        <SleepChip />
        {!device && !remote && <AmbientChip />}
        {!device && !remote && (
          <Link className="chip has-label" to="/settings" aria-label={`Equalizer: ${preset.name}`}>
            <Icon name="eq" />
            <span className="chip-label">{preset.name}</span>
          </Link>
        )}
        <QualityChip />
        {!device && (
          <Link
            className={`chip is-icon${route.segments[0] === 'remote' ? ' is-on' : ''}`}
            to="/remote"
            aria-label="Remote"
            title="Remote: your phone as a remote for this computer, other apps"
          >
            <Icon name="phone" />
            <span className="chip-text">Remote</span>
          </Link>
        )}
        <ProfileChip />
      </div>
      <WindowControls />
    </header>
  );
}

/* ---------- dock (desktop) ---------- */

/** Sections that only exist in the computer's own window: what they show is not handed to a joined device. */
const computerSections = ['history', 'downloads'];

export function Dock({ route }: { route: Route }) {
  const active = sectionOf(route);
  const device = useIsDevice();
  const shown = device ? sections.filter((s) => !computerSections.includes(s.id)) : sections;
  return (
    <nav className="sheet dock" aria-label="Sections">
      {shown.map((s) => (
        <Link key={s.id} to={s.to} className={s.id === active ? 'is-on' : undefined} aria-current={s.id === active ? 'page' : undefined}>
          <span>
            <Icon name={s.icon} size={22} />
          </span>
          {s.label}
        </Link>
      ))}
    </nav>
  );
}

/* ---------- bar (mobile) ---------- */

const mobileIds = ['flow', 'home', 'kept'];

export function MobileBar({ route }: { route: Route }) {
  const section = sectionOf(route);
  // Search results, an artist or lyrics belong to no item; everything else outside the bar is under More.
  const active = mobileIds.includes(section) ? section : section === '' ? '' : 'more';
  const items: Section[] = [
    ...sections.filter((s) => mobileIds.includes(s.id)),
    { id: 'more', label: 'More', icon: 'more', to: '/more' },
  ];
  return (
    <nav className="sheet mobile-bar" aria-label="Sections">
      {items.map((s) => (
        <Link key={s.id} to={s.to} className={s.id === active ? 'is-on' : undefined} aria-current={s.id === active ? 'page' : undefined}>
          <span>
            <Icon name={s.icon} />
          </span>
          {s.label}
        </Link>
      ))}
    </nav>
  );
}

/** The phone's header: back (or the logo), the search field, settings. Search has no item in the bar. */
export function MobileHeader({ route }: { route: Route }) {
  // Arriving on an empty search (the magnifier on Flow) means "I want to type".
  const wantsToType = route.segments[0] === 'search' && !route.query.get('q');
  return (
    <div className="mobile-header has-find">
      {isSubRoute(route, true) ? (
        <BackButton route={route} mobile />
      ) : (
        <Link to="/home" className="mobile-wordmark" aria-label="OpenDeezer, home">
          <Logo size={28} />
        </Link>
      )}
      <SearchField route={route} short autoFocus={wantsToType} />
      <Link to="/settings" className="icon-btn" aria-label="Sound settings">
        <Icon name="eq" />
      </Link>
    </div>
  );
}

/* ---------- mini now-playing bar ---------- */

export function MiniPlayer({ withQueue, queueOpen, onQueue }: { withQueue: boolean; queueOpen: boolean; onQueue: () => void }) {
  const track = useCurrentTrack();
  const parts = titleParts(track.title);
  const playing = usePlayer((s) => s.playing);
  const duration = useDuration();
  const pct = usePlayer((s) => percent(Math.floor(s.position), duration));
  const episode = useIsEpisode();
  return (
    <section className="sheet mini-player" aria-label="Now playing" style={{ '--pct': pct } as CSSProperties}>
      <Cover id={track.cover} size={48} radius={12} />
      <Link
        to="/"
        className="mini-player-text"
        aria-label={track.id ? `Now playing: ${track.title} by ${artistOf(track).name}. Open Flow` : 'Nothing playing. Open Flow'}
      >
        <b title={parts.main !== track.title ? track.title : undefined}>{parts.main}</b>
        {/* Another device holds the session: the second line says where, before the artist (no extra row). */}
        <small>
          <HolderNote />
          {withNotes(artistOf(track).name, parts)}
        </small>
      </Link>
      {/* An episode is not kept like a song, and moves by seconds rather than by track. */}
      {episode ? (
        <>
          <SkipButton forward={false} />
          <SkipButton forward />
        </>
      ) : (
        <KeepToggle track={track} />
      )}
      {withQueue && (
        <>
          {!episode && (
            <button type="button" className="icon-btn" aria-label="Next track" onClick={player.next}>
              <Icon name="next" size={24} />
            </button>
          )}
          <button type="button" className={`icon-btn mode${queueOpen ? ' is-on' : ''}`} aria-pressed={queueOpen} aria-label="Queue, lyrics and sound" onClick={onQueue}>
            <Icon name="queue" />
          </button>
        </>
      )}
      <button type="button" className="play-btn" style={{ width: 40, height: 40 }} aria-label={playing ? 'Pause' : 'Play'} onClick={player.toggle}>
        <Icon name={playing ? 'pause' : 'play'} size={20} />
      </button>
    </section>
  );
}
