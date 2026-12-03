/**
 * "Not for me": the control on the playing track that keeps a song, an artist
 * or a genre out of Flow and the mixes, and the short "Tuned out" strip on
 * the Flow screen where a genre is switched back on with one tap. The whole
 * list lives on its own screen (screens/TunedOut.tsx).
 */
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { CSSProperties } from 'react';
import { createPortal } from 'react-dom';
import { activeSummary, countOf, entriesOf } from '../data/blocklist';
import type { BlockChoice, BlockKind, BlockOptions } from '../data/blocklist';
import type { Track } from '../data/types';
import { Link } from '../router';
import { blocklist, useBlocklist } from '../state/blocklist';
import { notify } from '../state/notice';
import { player, useCurrentTrack } from '../state/player';
import { useIsDevice } from '../state/session';
import { Icon } from './Icon';
import '../styles/blocklist.css';

/** Where the full list is. */
export const TUNED_OUT_PATH = '/tuned-out';

type Lookup = { trackId: string; status: 'loading' | 'ready' | 'failed'; data?: BlockOptions };

/** What the engine says can be blocked for the track, asked for while the menu is open. */
function useOptions(track: Track, open: boolean): Lookup {
  const [lookup, setLookup] = useState<Lookup>({ trackId: '', status: 'loading' });
  useEffect(() => {
    if (!open || !track.id) return;
    const abort = new AbortController();
    setLookup({ trackId: track.id, status: 'loading' });
    blocklist.options(track.id, abort.signal).then(
      (data) => {
        if (!abort.signal.aborted) setLookup({ trackId: track.id, status: 'ready', data });
      },
      () => {
        if (!abort.signal.aborted) setLookup({ trackId: track.id, status: 'failed' });
      },
    );
    return () => abort.abort();
  }, [open, track.id]);
  // An answer for another track (the music moved on while the menu was open) is not this one's.
  return lookup.trackId === track.id ? lookup : { trackId: track.id, status: 'loading' };
}

interface RowProps {
  kind: BlockKind;
  choice: BlockChoice;
  /** First line; the name by default. */
  title?: string;
  /** Second line. */
  note: string;
  onDone: () => void;
}

/** One thing to tune out. Something already tuned out is marked, and choosing it brings it back. */
function ChoiceRow({ kind, choice, title, note, onDone }: RowProps) {
  return (
    <button
      type="button"
      role="menuitemcheckbox"
      aria-checked={choice.blocked}
      className={choice.blocked ? 'is-on' : undefined}
      onClick={() => {
        onDone();
        if (choice.blocked) {
          void blocklist.setEnabled(kind, choice.id, false).then(() => notify(`${choice.name} is back in Flow and mixes.`));
        } else {
          void blocklist.add(kind, choice.id, choice.name);
        }
      }}
    >
      <b>{title ?? choice.name}</b>
      <small>{choice.blocked ? `${note} · tuned out, choose to bring back` : note}</small>
    </button>
  );
}

interface NotForMeProps {
  /** "pill": a labelled button among the track's actions. "icon": a quiet round button. */
  variant: 'pill' | 'icon';
  /** Offer "Skip just this once" as the first row (where this control stands in for a skip button). */
  withSkip?: boolean;
}

const MENU_WIDTH = 280;
const EDGE = 10;
const GAP = 8;

/**
 * Where the menu goes: under the button when there is room, else above it,
 * always inside the window. It is drawn on the page itself, not inside the
 * sheet the button is in: a sheet clips what leaves it.
 */
function placeMenu(button: DOMRect, alignRight: boolean): CSSProperties {
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const width = Math.min(MENU_WIDTH, vw - 2 * EDGE);
  const wanted = alignRight ? button.right - width : button.left;
  const left = Math.min(Math.max(EDGE, wanted), vw - width - EDGE);
  const below = vh - button.bottom - GAP - EDGE;
  const above = button.top - GAP - EDGE;
  const down = below >= 300 || below >= above;
  return {
    left,
    width,
    maxHeight: Math.max(160, Math.min(440, down ? below : above)),
    ...(down ? { top: button.bottom + GAP } : { bottom: vh - button.top + GAP }),
  };
}

/**
 * Shown for any playing song; a podcast episode has nothing to tune out.
 * Not on a joined device: the list is the owner's, the engine refuses it there.
 */
export function NotForMe(props: NotForMeProps) {
  return useIsDevice() ? null : <NotForMeControl {...props} />;
}

function NotForMeControl({ variant, withSkip = false }: NotForMeProps) {
  const track = useCurrentTrack();
  const [open, setOpen] = useState(false);
  const [place, setPlace] = useState<CSSProperties | null>(null);
  const root = useRef<HTMLDivElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const lookup = useOptions(track, open);

  // Placed before paint, and again when the window changes or something under it scrolls.
  useLayoutEffect(() => {
    if (!open) return;
    const update = () => {
      const button = root.current?.firstElementChild;
      if (button) setPlace(placeMenu(button.getBoundingClientRect(), variant === 'icon'));
    };
    update();
    const onScroll = (e: Event) => {
      // Scrolling inside the menu itself moves nothing.
      if (!(e.target instanceof Node) || !menu.current?.contains(e.target)) update();
    };
    window.addEventListener('resize', update);
    window.addEventListener('scroll', onScroll, true);
    return () => {
      window.removeEventListener('resize', update);
      window.removeEventListener('scroll', onScroll, true);
    };
  }, [open, variant]);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      const at = e.target as Node;
      if (!root.current?.contains(at) && !menu.current?.contains(at)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      // The menu closes; whatever else Escape does (the now-playing panel) waits for the next press.
      e.preventDefault();
      setOpen(false);
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);

  // The menu is about one track: when the music moves on, it closes.
  useEffect(() => setOpen(false), [track.id]);

  if (!track.id || track.kind === 'episode') return null;

  const close = () => setOpen(false);
  const options = lookup.data;
  // Until the engine answers, what this side knows already: the song and its main artist.
  const song: BlockChoice = options?.track ?? { id: track.id, name: track.title, blocked: false };
  const artists: BlockChoice[] =
    options && options.artists.length > 0
      ? options.artists
      : track.artistId
        ? [{ id: track.artistId, name: track.artistName, blocked: false }]
        : [];

  return (
    <div className={`chip-pop nfm nfm-${variant}`} ref={root}>
      <button
        type="button"
        className={variant === 'pill' ? 'pill' : `icon-btn nfm-quiet${open ? ' is-open' : ''}`}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={variant === 'icon' ? `Not for me: keep ${track.title}, its artist or its genre out of Flow` : undefined}
        title={variant === 'icon' ? 'Not for me' : undefined}
        onClick={() => setOpen((v) => !v)}
      >
        {variant === 'pill' ? 'Not for me' : <Icon name="block" />}
      </button>
      {open &&
        place &&
        createPortal(
          <div className="sheet chip-menu nfm-menu" id={menuId} ref={menu} style={place} role="menu" aria-label="Keep out of Flow and mixes">
            {withSkip && (
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  close();
                  player.next();
                }}
              >
                <b>Skip just this once</b>
                <small>Nothing is remembered</small>
              </button>
            )}
            <p className="chip-menu-note nfm-head">Keep out of Flow and mixes</p>
            <ChoiceRow kind="track" choice={{ ...song, name: song.name || track.title }} title="This song" note={track.title} onDone={close} />
            {artists.map((artist) => (
              <ChoiceRow key={artist.id} kind="artist" choice={artist} note="Artist" onDone={close} />
            ))}
            {lookup.status === 'loading' && (
              <p className="chip-menu-note nfm-wait" role="status">
                <i aria-hidden="true" />
                Looking up the genre…
              </p>
            )}
            {options?.genres.map((genre) => <ChoiceRow key={genre.id} kind="genre" choice={genre} note="Genre" onDone={close} />)}
            {lookup.status === 'ready' && options && options.genres.length === 0 && (
              <p className="chip-menu-note">
                {options.genresKnown ? 'No genre is filed for this album.' : 'The genre could not be looked up right now.'}
              </p>
            )}
            {lookup.status === 'failed' && <p className="chip-menu-note">The genre could not be looked up right now.</p>}
          </div>,
          document.body,
        )}
    </div>
  );
}

/**
 * The strip on the Flow screen: genres as chips (lit = tuned out now, a tap
 * brings the genre back, another tunes it out again) and the way to the whole
 * list. Absent until there is something on the list.
 */
export function TunedOutStrip() {
  const { entries } = useBlocklist();
  if (entries.length === 0) return null;
  const genres = entriesOf(entries, 'genre', true);
  const artists = countOf(entries, 'artist');
  const songs = countOf(entries, 'track');
  const rest = activeSummary(entries.filter((e) => e.kind !== 'genre'));
  const others = artists.total + songs.total;
  return (
    <section className="tuned" aria-label="Tuned out of Flow and mixes">
      <h2>Tuned out</h2>
      <div className="tuned-chips">
        {genres.map((genre) => (
          <button
            key={genre.id}
            type="button"
            className={`chip tuned-chip${genre.enabled ? ' is-out' : ''}`}
            aria-pressed={genre.enabled}
            aria-label={genre.enabled ? `${genre.name}: tuned out. Bring it back` : `${genre.name}: set aside. Tune it out again`}
            title={genre.enabled ? 'Tuned out. Tap to bring it back' : 'Back in Flow. Tap to tune it out again'}
            onClick={() => void blocklist.setEnabled('genre', genre.id, !genre.enabled)}
          >
            <Icon name={genre.enabled ? 'block' : 'plus'} size={15} />
            {genre.name}
          </button>
        ))}
        <Link className="chip is-label tuned-more quiet-link" to={TUNED_OUT_PATH}>
          {others === 0 ? 'The whole list' : rest || 'Artists and songs set aside'}
          <Icon name="chevron" size={15} />
        </Link>
      </div>
    </section>
  );
}

/** The line in Settings: how much is on the list, and the way to it. */
export function TunedOutSetting() {
  return useIsDevice() ? null : <TunedOutLine />;
}

function TunedOutLine() {
  const { entries } = useBlocklist();
  const active = activeSummary(entries);
  const line =
    entries.length === 0
      ? 'Songs, artists and genres you keep out of Flow and mixes'
      : active
        ? `${active} kept out of Flow and mixes`
        : 'Everything on the list is set aside';
  return (
    <div className="setting">
      <div>
        <b>Not for me</b>
        <small>{line}</small>
      </div>
      <Link className="chip" to={TUNED_OUT_PATH}>
        <Icon name="block" />
        Manage
      </Link>
    </div>
  );
}
