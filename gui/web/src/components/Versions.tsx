/**
 * "Versions": which recording of the playing song Flow and the mixes send.
 *
 * - `VersionsPill`, among the playing track's actions: shown only when the
 *   engine detects the track as another version (a cover, a live take, a
 *   remaster) or a preference is set for its song.
 * - `TrackMenu`, the track's "more" button: its menu always offers
 *   "Versions of this song", for any track, detected or not.
 *
 * Both open the same dropdown (a bottom sheet on a phone): prefer this
 * version, prefer the original (picked from a list of recordings with their
 * artwork), no covers of this song, any version. The whole list is on the
 * "Not for me" screen. All of it is the computer's: a joined device is shown
 * none of it.
 *
 * The menu is about the playing track: picking another recording, or "no
 * covers" on a cover, also swaps the playing track for the recording the
 * preference plays (state/versions.ts); the rest of the queue stays.
 */
import { useEffect, useId, useRef, useState } from 'react';
import type { RefObject } from 'react';
import { createPortal } from 'react-dom';
import { coversKnowable, labelText, noCoversLine, relationTag, versionsBadge, versionsLead } from '../data/versions';
import type { TrackVersions, VersionEntry, VersionTrack } from '../data/versions';
import type { Track } from '../data/types';
import { useViewport } from '../hooks';
import { Link } from '../router';
import { useCurrentTrack } from '../state/player';
import { useIsDevice } from '../state/session';
import { useTrackVersions, useVersions, versions } from '../state/versions';
import { Icon } from './Icon';
import { BlockArtwork, TUNED_OUT_PATH, placeMenu, useDismiss, usePlacement } from './NotForMe';
import '../styles/blocklist.css';
import '../styles/versions.css';

const PANEL_WIDTH = 360;
const SHEET_BELOW = 600;

/** A song is playing (not an episode, not nothing). */
const isSong = (track: Track): boolean => track.id !== '' && track.kind !== 'episode';

/* ---------- the dropdown ---------- */

interface PanelProps {
  track: Track;
  root: RefObject<HTMLElement | null>;
  alignRight: boolean;
  onClose: () => void;
}

function VersionsPanel({ track, root, alignRight, onClose }: PanelProps) {
  const menu = useRef<HTMLDivElement>(null);
  const id = useId();
  const [view, setView] = useState<'main' | 'pick'>('main');
  const { width } = useViewport();
  const asSheet = width < SHEET_BELOW;
  // The list is loaded so that "Undo" knows what was there before.
  useVersions();
  const light = useTrackVersions(track.id, false, true);
  const full = useTrackVersions(track.id, true, view === 'pick');
  useDismiss(true, onClose, [root, menu]);
  const place = usePlacement(!asSheet, root, menu, (r) => placeMenu(r, alignRight, PANEL_WIDTH, 560));
  if (!asSheet && !place) return null;

  const report = full.data ?? light.data;
  return createPortal(
    <>
      {asSheet && <div className="nfm-scrim" aria-hidden="true" />}
      <div
        className={`sheet nfm-panel ver-panel${asSheet ? ' is-sheet' : ''}`}
        id={id}
        ref={menu}
        style={asSheet ? undefined : (place ?? undefined)}
        role="dialog"
        aria-label={`Versions of ${track.title}`}
      >
        {view === 'main' ? (
          <MainView track={track} report={report} failed={light.status === 'failed' && !report} onPick={() => setView('pick')} onClose={onClose} />
        ) : (
          <PickView track={track} report={full.data} status={full.status} onBack={() => setView('main')} onClose={onClose} />
        )}
      </div>
    </>,
    document.body,
  );
}

function Head({ title, line, onClose, onBack }: { title: string; line: string; onClose: () => void; onBack?: () => void }) {
  return (
    <div className="nfm-panel-head">
      {onBack && (
        <button type="button" className="icon-btn ver-back" aria-label="Back" onClick={onBack}>
          <Icon name="chevron" size={18} />
        </button>
      )}
      <div>
        <b>{title}</b>
        <small>{line}</small>
      </div>
      <button type="button" className="icon-btn" aria-label="Close" onClick={onClose}>
        <Icon name="close" size={18} />
      </button>
    </div>
  );
}

interface OptionProps {
  title: string;
  sub: string;
  on?: boolean;
  disabled?: boolean;
  more?: boolean;
  onClick: () => void;
}

/** One choice: a row that reads as a radio button, lit when it is the song's preference. */
function Option({ title, sub, on = false, disabled = false, more = false, onClick }: OptionProps) {
  return (
    <button type="button" role="menuitemradio" aria-checked={on} className={`ver-option${on ? ' is-on' : ''}`} disabled={disabled} onClick={onClick}>
      <span>
        <b>{title}</b>
        <small>{sub}</small>
      </span>
      {more && <Icon name="chevron" size={16} />}
      {on && !more && <Icon name="check" size={16} />}
    </button>
  );
}

function MainView({ track, report, failed, onPick, onClose }: { track: Track; report?: TrackVersions; failed: boolean; onPick: () => void; onClose: () => void }) {
  const rule: VersionEntry | null = report?.rule?.enabled ? report.rule : null;
  const label = labelText(report?.track.version ?? '');
  const knowable = report ? coversKnowable(report) : false;
  const preferThis = rule?.mode === 'prefer' && rule.preferId === track.id;
  const preferOther = rule?.mode === 'prefer' && rule.preferId !== track.id;
  const lead = report ? versionsLead(report) : failed ? 'What Deezer files for this track could not be read right now.' : 'Looking at this recording…';
  const set = (mode: 'prefer' | 'noCovers') => {
    // "Prefer this version" keeps what plays; "no covers" on a cover swaps it for the original.
    void versions.set(track.id, track.title, mode, undefined, report?.rule, mode === 'noCovers');
    onClose();
  };
  return (
    <>
      <Head title="Versions" line={lead} onClose={onClose} />
      <div className="nfm-section ver-options" role="menu" aria-label={`Which recording of ${track.title} to play`}>
        <Option
          title="Prefer this version"
          sub={`Flow and mixes play ${track.artistName}${label ? ` · ${label}` : ''} when this song comes up.`}
          on={preferThis}
          onClick={() => set('prefer')}
        />
        <Option
          title="Prefer the original"
          sub={preferOther && rule?.subtitle ? `Now: ${rule.subtitle}` : 'Pick the recording from a list.'}
          on={preferOther}
          more
          onClick={onPick}
        />
        <Option
          title="No covers of this song"
          sub={
            !report
              ? failed
                ? 'Songwriters could not be checked right now.'
                : 'Checking the songwriters…'
              : knowable
                ? noCoversLine(report, track.artistName)
                : 'Deezer lists no songwriter for this song, so covers cannot be told apart.'
          }
          on={rule?.mode === 'noCovers'}
          disabled={!knowable}
          onClick={() => set('noCovers')}
        />
        <Option
          title="Any version"
          sub="Flow and mixes send whichever recording they pick."
          on={!rule}
          onClick={() => {
            if (report?.rule) void versions.clear(report.rule);
            onClose();
          }}
        />
      </div>
      <Link className="nfm-all ver-all" to={`${TUNED_OUT_PATH}?show=versions`} onClick={onClose}>
        All your versions
        <Icon name="chevron" size={15} />
      </Link>
    </>
  );
}

function PickView({
  track,
  report,
  status,
  onBack,
  onClose,
}: {
  track: Track;
  report?: TrackVersions;
  status: string;
  onBack: () => void;
  onClose: () => void;
}) {
  const candidates = report?.candidates ?? [];
  const chosen = report?.rule?.enabled && report.rule.mode === 'prefer' ? report.rule.preferId : undefined;
  const pick = (c: VersionTrack) => {
    // The picked recording also takes the playing track's place.
    void versions.set(track.id, track.title, 'prefer', c.id, report?.rule, true);
    onClose();
  };
  return (
    <>
      <Head title="Pick the version" line={`Recordings of ${track.title} on Deezer`} onBack={onBack} onClose={onClose} />
      <div className="nfm-section" role="menu" aria-label="Recordings">
        {status === 'loading' && !report && (
          <p className="nfm-note nfm-wait" role="status">
            <i aria-hidden="true" />
            Looking for other recordings…
          </p>
        )}
        {status === 'failed' && !report && <p className="nfm-note">The search did not go through right now.</p>}
        {report && candidates.length === 0 && <p className="nfm-note">No other recording of this song was found.</p>}
        {candidates.map((c) => (
          <button
            key={c.id}
            type="button"
            role="menuitemradio"
            aria-checked={chosen === c.id}
            className={`nfm-row ver-row${chosen === c.id ? ' is-on' : ''}`}
            onClick={() => pick(c)}
          >
            <BlockArtwork kind="track" image={c.image || undefined} name={c.title} />
            <span className="nfm-row-text">
              <b>{c.title}</b>
              <small>
                {c.artist}
                {c.album ? ` · ${c.album}` : ''}
              </small>
            </span>
            <span className={`ver-tag ver-tag-${c.original ? 'original' : c.relation || 'title'}`}>{relationTag(c)}</span>
          </button>
        ))}
        {report && !coversKnowable(report) && candidates.length > 0 && (
          <p className="nfm-note">Deezer lists no songwriter here, so only the title matches. Check the artist before you pick.</p>
        )}
      </div>
    </>
  );
}

/* ---------- the prominent control ---------- */

/** Not on a joined device; nothing while no song plays or the track is not detected as a version. */
export function VersionsPill() {
  return useIsDevice() ? null : <VersionsPillControl />;
}

function VersionsPillControl() {
  const track = useCurrentTrack();
  const song = isSong(track);
  const light = useTrackVersions(track.id, false, song);
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const close = useRef(() => setOpen(false)).current;
  // The menu is about one track: when the music moves on, it closes.
  useEffect(() => setOpen(false), [track.id]);
  const badge = versionsBadge(light.data);
  if (!song || !badge) return null;
  return (
    <div className="chip-pop ver-pop" ref={root}>
      <button type="button" className={`pill ver-pill${open ? ' is-open' : ''}`} aria-haspopup="dialog" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span className="ver-tag">{badge}</span>
        Versions
      </button>
      {open && <VersionsPanel track={track} root={root} alignRight={false} onClose={close} />}
    </div>
  );
}

/* ---------- the track menu ---------- */

/**
 * The track's "more" button. "pill": among the actions of the Flow screen;
 * "icon": a quiet round button (a phone's header). On a joined device, or
 * without a song, it stays the plain button it was.
 */
export function TrackMenu({ look }: { look: 'pill' | 'icon' }) {
  const track = useCurrentTrack();
  const device = useIsDevice();
  const [menuOpen, setMenuOpen] = useState(false);
  const [panel, setPanel] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const closeMenu = useRef(() => setMenuOpen(false)).current;
  const closePanel = useRef(() => setPanel(false)).current;
  useDismiss(menuOpen, closeMenu, [root]);
  useEffect(() => {
    setMenuOpen(false);
    setPanel(false);
  }, [track.id]);
  const className = look === 'pill' ? 'pill is-icon' : 'icon-btn';
  const label = `More options for ${track.title}`;
  if (device || !isSong(track)) {
    return (
      <button type="button" className={className} aria-label={label}>
        <Icon name="more" />
      </button>
    );
  }
  return (
    <div className="chip-pop ver-pop" ref={root}>
      <button
        type="button"
        className={className}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        aria-controls={menuOpen ? menuId : undefined}
        onClick={() => {
          setPanel(false);
          setMenuOpen((v) => !v);
        }}
      >
        <Icon name="more" />
      </button>
      {menuOpen && (
        <div className="sheet chip-menu ver-track-menu" id={menuId} role="menu" aria-label={label}>
          <button
            type="button"
            role="menuitem"
            onClick={() => {
              setMenuOpen(false);
              setPanel(true);
            }}
          >
            <b>Versions of this song</b>
            <small>Prefer a recording, or no covers</small>
          </button>
        </div>
      )}
      {panel && <VersionsPanel track={track} root={root} alignRight onClose={closePanel} />}
    </div>
  );
}
