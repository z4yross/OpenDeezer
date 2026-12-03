/**
 * "Not for me": what keeps a song, an artist or a genre out of Flow and the
 * mixes.
 *
 * - `NotForMeChip`, on the Flow screen: one control, always there, with the
 *   number of things kept out. It opens a dropdown (a bottom sheet on a
 *   phone): the playing song, its artist and its genres; Deezer's genres as
 *   chips with their pictures; the artists and songs set aside, with their
 *   artwork and a switch each; the way to the whole list.
 * - `NotForMe`, on the playing track elsewhere (the side panel): a short
 *   menu with this song, this artist and its genres.
 * - `TunedOutSetting`, the line in Settings.
 *
 * The whole list lives on its own screen (screens/TunedOut.tsx). All of it is
 * the computer's: a joined device is shown none of it.
 */
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { CSSProperties, RefObject } from 'react';
import { createPortal } from 'react-dom';
import { findArtist } from '../data/catalog';
import { activeSummary, findEntry, genreChoices, newestFirst } from '../data/blocklist';
import type { BlockArt, BlockChoice, BlockEntry, BlockKind, BlockOptions } from '../data/blocklist';
import type { Track } from '../data/types';
import { useViewport } from '../hooks';
import { layoutRect, layoutViewport } from '../scale';
import { Link } from '../router';
import { blocklist, genreImage, useBlockGenres, useBlocklist } from '../state/blocklist';
import { useCurrentTrack } from '../state/player';
import { useIsDevice } from '../state/session';
import { Cover } from './Cover';
import { Icon } from './Icon';
import '../styles/blocklist.css';

/** Where the full list is. */
export const TUNED_OUT_PATH = '/tuned-out';

/** How many artists and songs the dropdown shows before "See all". */
const RECENT = 4;

/** Below this width the dropdown is a bottom sheet. */
const SHEET_BELOW = 600;

type Lookup = { trackId: string; status: 'loading' | 'ready' | 'failed'; data?: BlockOptions };

/** What the engine says can be blocked for the track, asked for while `open`. */
function useOptions(track: Track, open: boolean): Lookup {
  const [lookup, setLookup] = useState<Lookup>({ trackId: '', status: 'loading' });
  // The answer depends on the list too: asked again when it changes.
  const { entries } = useBlocklist();
  useEffect(() => {
    if (!open || !track.id || track.kind === 'episode') return;
    const abort = new AbortController();
    setLookup((prev) => (prev.trackId === track.id ? prev : { trackId: track.id, status: 'loading' }));
    blocklist.options(track.id, abort.signal).then(
      (data) => {
        if (!abort.signal.aborted) setLookup({ trackId: track.id, status: 'ready', data });
      },
      () => {
        if (!abort.signal.aborted) setLookup({ trackId: track.id, status: 'failed' });
      },
    );
    return () => abort.abort();
  }, [open, track.id, track.kind, entries]);
  // An answer for another track (the music moved on) is not this one's.
  return lookup.trackId === track.id ? lookup : { trackId: track.id, status: 'loading' };
}

/** The playing song, its main artist and its genres, as far as known. */
function useTrackChoices(track: Track, lookup: Lookup) {
  const options = lookup.data;
  const song: BlockChoice = options?.track.name ? options.track : { id: track.id, name: track.title, blocked: options?.track.blocked ?? false };
  const artist: BlockChoice | undefined =
    options && options.artists.length > 0
      ? options.artists[0]
      : track.artistId
        ? { id: track.artistId, name: track.artistName, blocked: false }
        : undefined;
  return { song, artist, genres: options?.genres ?? [] };
}

/** Closes on a press outside `inside` and on Escape. */
export function useDismiss(open: boolean, close: () => void, inside: RefObject<HTMLElement | null>[]) {
  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      const at = e.target as Node;
      if (!inside.some((ref) => ref.current?.contains(at))) close();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      // The menu closes; whatever else Escape does (the now-playing panel) waits for the next press.
      e.preventDefault();
      close();
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open, close]);
}

const EDGE = 10;
const GAP = 8;

/**
 * Where a dropdown goes: under the button when there is room, else above it,
 * always inside the window and above the dock. It is drawn on the page itself, not inside the
 * sheet the button is in: a sheet clips what leaves it.
 */
export function placeMenu(button: DOMRect, alignRight: boolean, wantWidth: number, tallest: number): CSSProperties {
  // In layout pixels, the unit the style is written in (they differ when a big screen zooms the UI).
  const { width: vw, height: vh } = layoutViewport();
  const width = Math.min(wantWidth, vw - 2 * EDGE);
  const wanted = alignRight ? button.right - width : button.left;
  const left = Math.min(Math.max(EDGE, wanted), vw - width - EDGE);
  // The dock floats over the bottom of the page: a dropdown stops above it.
  const docked = document.querySelector('.dock');
  const dock = docked && layoutRect(docked.getBoundingClientRect());
  const floor = dock && dock.height > 0 && dock.top > button.bottom ? dock.top : vh;
  const below = floor - button.bottom - GAP - EDGE;
  const above = button.top - GAP - EDGE;
  const down = below >= 340 || below >= above;
  return {
    left,
    width,
    maxHeight: Math.max(180, Math.min(tallest, down ? below : above)),
    ...(down ? { top: button.bottom + GAP } : { bottom: vh - button.top + GAP }),
  };
}

/** Keeps a dropdown placed by its button while it is open. */
export function usePlacement(open: boolean, root: RefObject<HTMLElement | null>, menu: RefObject<HTMLElement | null>, place: (r: DOMRect) => CSSProperties) {
  const [style, setStyle] = useState<CSSProperties | null>(null);
  useLayoutEffect(() => {
    if (!open) {
      setStyle(null);
      return;
    }
    const update = () => {
      const button = root.current?.firstElementChild;
      if (button) setStyle(place(layoutRect(button.getBoundingClientRect())));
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
  }, [open]);
  return style;
}

/* ---------- pieces ---------- */

const artRadius: Record<BlockKind, number | string> = { track: 8, artist: '50%', genre: 10 };

/**
 * The picture of an entry: a round one for an artist, a tile for a song or a
 * genre. Until it is known (it is looked up after the entry is added), the
 * first letter of the name stands in.
 */
export function BlockArtwork({ kind, image, name, size = 40 }: { kind: BlockKind; image?: string; name: string; size?: number }) {
  if (!image) {
    return (
      <span className="nfm-art nfm-art-letter" style={{ width: size, height: size, borderRadius: artRadius[kind] }} aria-hidden="true">
        {name.trim().charAt(0).toUpperCase()}
      </span>
    );
  }
  return <Cover id={image} size={size} radius={artRadius[kind]} className="nfm-art" />;
}

interface SwitchRowProps {
  kind: BlockKind;
  image?: string;
  title: string;
  sub?: string;
  /** The name of the thing itself (its first letter stands in for missing artwork); the title by default. */
  name?: string;
  /** Kept out now. */
  on: boolean;
  onChange: (on: boolean) => void;
}

/** A row that is one switch: the whole row flips it. On = kept out of Flow and mixes. */
function SwitchRow({ kind, image, title, sub, name, on, onChange }: SwitchRowProps) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      aria-label={`${title}${sub ? `, ${sub}` : ''}: ${on ? 'kept out of Flow and mixes' : 'plays in Flow and mixes'}`}
      className={`nfm-row${on ? ' is-on' : ''}`}
      onClick={() => onChange(!on)}
    >
      <BlockArtwork kind={kind} image={image} name={name ?? title} />
      <span className="nfm-row-text">
        <b>{title}</b>
        {sub && <small>{sub}</small>}
      </span>
      <span className={`toggle${on ? ' is-on' : ''}`} aria-hidden="true" />
    </button>
  );
}

/** The entry's switch: on adds it (or switches it back on), off sets it aside. */
const flip = (kind: BlockKind, id: string, name: string, art: BlockArt) => (on: boolean) => void blocklist.toggle(kind, id, name, on, art);

/** The playing song, its artist and its genres, each with a switch. */
function NowRows({ track, lookup, entries }: { track: Track; lookup: Lookup; entries: BlockEntry[] }) {
  const { song, artist, genres } = useTrackChoices(track, lookup);
  const songArt: BlockArt = { subtitle: track.artistName, image: track.cover };
  return (
    <>
      <SwitchRow kind="track" image={track.cover} title="This song" sub={song.name || track.title} name={song.name || track.title} on={song.blocked} onChange={flip('track', song.id, song.name || track.title, songArt)} />
      {artist && <ArtistRow artist={artist} entries={entries} />}
      {genres.map((genre) => {
        const image = genreImage(genre.id) || findEntry(entries, 'genre', genre.id)?.image;
        return (
          <SwitchRow
            key={genre.id}
            kind="genre"
            image={image}
            title={genres.length > 1 ? 'One of its genres' : 'Its genre'}
            sub={genre.name}
            name={genre.name}
            on={genre.blocked}
            onChange={flip('genre', genre.id, genre.name, { image })}
          />
        );
      })}
      {lookup.status === 'loading' && (
        <p className="nfm-note nfm-wait" role="status">
          <i aria-hidden="true" />
          Looking up the genre…
        </p>
      )}
      {lookup.status === 'ready' && genres.length === 0 && (
        <p className="nfm-note">{lookup.data?.genresKnown ? 'No genre is filed for this album.' : 'The genre could not be looked up right now.'}</p>
      )}
      {lookup.status === 'failed' && <p className="nfm-note">The genre could not be looked up right now.</p>}
    </>
  );
}

/** The playing track's artist, with the picture this side knows (the list's, or the artist page's). */
function ArtistRow({ artist, entries }: { artist: BlockChoice; entries: BlockEntry[] }) {
  const image = findEntry(entries, 'artist', artist.id)?.image || findArtist(artist.id)?.cover || undefined;
  return (
    <SwitchRow
      kind="artist"
      image={image}
      title="This artist"
      sub={artist.name}
      name={artist.name}
      on={artist.blocked}
      onChange={flip('artist', artist.id, artist.name, { image })}
    />
  );
}

/** Deezer's genres as chips with their pictures. A lit chip is kept out; a tap flips it. */
function GenreChips({ entries }: { entries: BlockEntry[] }) {
  const { genres, status } = useBlockGenres();
  const choices = genreChoices(genres, entries);
  if (status === 'error' && choices.length === 0) {
    return <p className="nfm-note">Deezer's genres could not be loaded right now.</p>;
  }
  if (choices.length === 0) {
    return (
      <p className="nfm-note nfm-wait" role="status">
        <i aria-hidden="true" />
        Loading genres…
      </p>
    );
  }
  return (
    <div className="nfm-genres" role="group" aria-label="Genres">
      {choices.map((genre) => (
        <button
          key={genre.id}
          type="button"
          className={`nfm-genre${genre.on ? ' is-on' : ''}`}
          aria-pressed={genre.on}
          title={genre.on ? `${genre.name} is kept out. Tap to bring it back` : `Keep ${genre.name} out of Flow and mixes`}
          onClick={() => void blocklist.toggle('genre', genre.id, genre.name, !genre.on, { image: genre.image })}
        >
          <Cover id={genre.image} size={26} radius={7} className="nfm-genre-art" />
          <span>{genre.name}</span>
          {genre.on && <Icon name="block" size={14} />}
        </button>
      ))}
    </div>
  );
}

/** The newest artists and songs on the list, each with its switch. */
function RecentRows({ entries }: { entries: BlockEntry[] }) {
  const recent = newestFirst(entries, ['artist', 'track']).slice(0, RECENT);
  if (recent.length === 0) {
    return <p className="nfm-note">Nothing yet. Switch on "This song" or "This artist" while something plays.</p>;
  }
  return (
    <>
      {recent.map((entry) => (
        <SwitchRow
          key={`${entry.kind}:${entry.id}`}
          kind={entry.kind}
          image={entry.image}
          title={entry.name}
          sub={entry.kind === 'artist' ? 'Artist' : entry.subtitle || 'Song'}
          on={entry.enabled}
          onChange={(on) => void blocklist.setEnabled(entry.kind, entry.id, on)}
        />
      ))}
    </>
  );
}

/* ---------- the Flow chip and its dropdown ---------- */

const PANEL_WIDTH = 384;

/**
 * The one "Not for me" control of the Flow screen, there whether or not
 * anything plays or is listed. Not on a joined device.
 */
/**
 * "chip": a labelled chip (desktop, next to the moods). "compact": the same
 * chip with the icon and the count only, for the narrow header of a phone.
 */
type ChipLook = 'chip' | 'compact';

export function NotForMeChip({ look = 'chip' }: { look?: ChipLook }) {
  return useIsDevice() ? null : <NotForMeChipControl look={look} />;
}

function NotForMeChipControl({ look }: { look: ChipLook }) {
  const track = useCurrentTrack();
  const { entries } = useBlocklist();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const { width } = useViewport();
  const asSheet = width < SHEET_BELOW;
  const close = useRef(() => setOpen(false)).current;
  const playing = track.id !== '' && track.kind !== 'episode';
  const lookup = useOptions(track, open && playing);
  useDismiss(open, close, [root, menu]);
  const place = usePlacement(open && !asSheet, root, menu, (r) => placeMenu(r, true, PANEL_WIDTH, 620));
  const active = entries.filter((e) => e.enabled).length;
  const summary = activeSummary(entries);

  return (
    <div className="chip-pop nfm-chip" ref={root}>
      <button
        type="button"
        className={`chip${look === 'compact' ? ' nfm-compact' : ''}${open ? ' is-open' : ''}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        title="Not for me"
        aria-label={summary ? `Not for me: ${summary} kept out of Flow and mixes` : 'Not for me: keep songs, artists or genres out of Flow and mixes'}
        onClick={() => setOpen((v) => !v)}
      >
        <Icon name="block" />
        {look === 'chip' && 'Not for me'}
        {active > 0 && <span className="nfm-count">{active}</span>}
      </button>
      {open &&
        (asSheet || place) &&
        createPortal(
          <>
            {asSheet && <div className="nfm-scrim" aria-hidden="true" />}
            <div
              className={`sheet nfm-panel${asSheet ? ' is-sheet' : ''}`}
              id={menuId}
              ref={menu}
              style={asSheet ? undefined : (place ?? undefined)}
              role="dialog"
              aria-label="Not for me"
            >
              <div className="nfm-panel-head">
                <div>
                  <b>Not for me</b>
                  <small>Kept out of Flow and mixes. Albums and what you pick still play.</small>
                </div>
                <Link className="nfm-all" to={TUNED_OUT_PATH} onClick={close}>
                  See all
                  <Icon name="chevron" size={15} />
                </Link>
                <button type="button" className="icon-btn" aria-label="Close" onClick={close}>
                  <Icon name="close" size={18} />
                </button>
              </div>
              {playing && (
                <section className="nfm-section" aria-label="Playing now">
                  <h3>Playing now</h3>
                  <NowRows track={track} lookup={lookup} entries={entries} />
                </section>
              )}
              <section className="nfm-section" aria-label="Genres">
                <h3>Genres</h3>
                <GenreChips entries={entries} />
              </section>
              <section className="nfm-section" aria-label="Artists and songs">
                <h3>Artists and songs</h3>
                <RecentRows entries={entries} />
              </section>
            </div>
          </>,
          document.body,
        )}
    </div>
  );
}

/* ---------- the short menu on the playing track ---------- */

interface NotForMeProps {
  /** "pill": a labelled button among the track's actions. "icon": a quiet round button. */
  variant: 'pill' | 'icon';
}

/**
 * Shown for any playing song; a podcast episode has nothing to tune out.
 * Not on a joined device: the list is the owner's, the engine refuses it there.
 */
export function NotForMe(props: NotForMeProps) {
  return useIsDevice() ? null : <NotForMeControl {...props} />;
}

function NotForMeControl({ variant }: NotForMeProps) {
  const track = useCurrentTrack();
  const { entries } = useBlocklist();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const close = useRef(() => setOpen(false)).current;
  const lookup = useOptions(track, open);
  useDismiss(open, close, [root, menu]);
  const place = usePlacement(open, root, menu, (r) => placeMenu(r, variant === 'icon', 300, 440));

  // The menu is about one track: when the music moves on, it closes.
  useEffect(() => setOpen(false), [track.id]);

  if (!track.id || track.kind === 'episode') return null;

  return (
    <div className={`chip-pop nfm nfm-${variant}`} ref={root}>
      <button
        type="button"
        className={variant === 'pill' ? 'pill' : `icon-btn nfm-quiet${open ? ' is-open' : ''}`}
        aria-haspopup="dialog"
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
          <div className="sheet nfm-panel nfm-menu" id={menuId} ref={menu} style={place} role="dialog" aria-label="Keep out of Flow and mixes">
            <p className="nfm-note nfm-head">Keep out of Flow and mixes</p>
            <NowRows track={track} lookup={lookup} entries={entries} />
          </div>,
          document.body,
        )}
    </div>
  );
}

/* ---------- Settings ---------- */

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
