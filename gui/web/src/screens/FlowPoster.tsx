/**
 * Flow on a computer or a TV, as a poster: the cover sharp at the size it is drawn, and the space under the
 * controls set like the lower half of a print: the artist (portrait, name, a few of their tracks) with the
 * record's label beside it, as on a museum wall. The lyrics keep their own sheet. The phone has its own poster
 * (FlowMobile); the compact window keeps the plain strip.
 */
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { CSSProperties, ReactNode, RefObject } from 'react';
import type { CoverRef, Track } from '../data/types';
import { albumFacts } from '../data/albumFacts';
import { albumOf } from '../data/catalog';
import { formatClock, formatDay, formatMinutes, plural } from '../data/format';
import { source, useResource } from '../data/useResource';
import { Link } from '../router';
import { Cover, coverReady } from '../components/Cover';
import { Icon } from '../components/Icon';
import { artworkAt } from '../cover/size';
import { player, useCurrentTrack, usePlayer } from '../state/player';
import { useLyricsOnScreen } from '../state/lyricsOnScreen';
import { stagePlan } from './stagePlan';

/** Artwork sizes asked for, so a window being resized does not fetch a new picture on every step. */
const ART_STEPS = [500, 1000];

/** The artwork size, in device pixels, that draws sharp in a box `cssWidth` window pixels wide. */
function artPx(cssWidth: number): number {
  const want = cssWidth * (window.devicePixelRatio || 1);
  return ART_STEPS.find((s) => s >= want) ?? ART_STEPS[ART_STEPS.length - 1];
}

/**
 * The cover as large as `box` draws it: the engine's 250×250 artwork is asked for again at 500 or 1000, by the
 * box's size on screen (zoom included) times the device pixel ratio. The smaller picture stays until the larger
 * one can be drawn, so a sharper cover never flashes an empty frame.
 */
export function useSharpCover(cover: CoverRef, box: RefObject<HTMLElement | null>): CoverRef {
  const [px, setPx] = useState(0);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    // getBoundingClientRect is in window pixels, so the big-screen zoom (scale.ts) is already in it.
    const measure = () => setPx(artPx(el.getBoundingClientRect().width));
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    window.addEventListener('resize', measure);
    return () => {
      ro.disconnect();
      window.removeEventListener('resize', measure);
    };
  }, [box]);
  const wanted = px > 0 ? artworkAt(cover, px) : cover;
  const [shown, setShown] = useState<CoverRef>(cover);
  useEffect(() => {
    let alive = true;
    void coverReady(wanted).then(() => {
      if (alive) setShown(wanted);
    });
    return () => {
      alive = false;
    };
  }, [wanted]);
  return shown;
}

/* ---------- the album label ---------- */

/** Sizes of the label's type for a spread `h` px tall; the stylesheet sets the same (poster.css, --spread-h). */
const labelTitleSize = (h: number) => Math.min(24, Math.max(16, h * 0.09));
const labelRowSize = (h: number) => Math.min(17, Math.max(13, h * 0.06));

/**
 * The record, as a museum label lists a work: its title in bold, then one fact per row, most telling first. Rows
 * that do not fit the spread's height are left out whole.
 */
function useRecordLabel(height: number) {
  const track = useCurrentTrack();
  const album = albumOf(track);
  const format = usePlayer((s) => s.format);
  const facts = useResource(track.id ? `albumfacts:${track.id}` : null, (signal) => albumFacts(track, signal)).data;
  // A single is named after its track, which is already the title above.
  const single = !album.title || same(album.title, track.title);
  const year = facts?.year ?? album.year;
  const rows: string[] = [];
  // The genres sit beside the cover (AlbumNotes); the label keeps to the record itself.
  const day = facts?.released ? formatDay(facts.released) : '';
  if (day) rows.push(`Released ${day}`);
  else if (year !== undefined) rows.push(String(year));
  if (facts?.label) rows.push(facts.label);
  if (!single && facts?.place && facts.tracks && facts.tracks > 1) rows.push(`Track ${facts.place} of ${facts.tracks}`);
  if (!single && facts?.tracks && facts.length) rows.push(`${plural(facts.tracks, 'track')} · ${formatMinutes(facts.length)}`);
  const here = [track.duration > 0 ? formatClock(track.duration) : '', format].filter(Boolean).join(' · ');
  if (here) rows.push(here);
  if (track.plays) rows.push(`Played ${plural(track.plays, 'time')}`);
  // Padding, the kicker and two lines of title; then whole rows.
  const room = height - 16 - 22 - 2 * 1.15 * labelTitleSize(height) - 4;
  const fit = Math.max(0, Math.floor(room / (labelRowSize(height) * 1.35)));
  const id = facts?.id ?? album.id;
  return {
    kind: single ? 'Single' : 'Album',
    title: single ? track.title : album.title,
    to: id ? `/album/${id}` : undefined,
    rows: rows.slice(0, fit),
  };
}

const same = (a: string, b: string): boolean => a.trim().toLowerCase() === b.trim().toLowerCase();

function RecordLabel({ height }: { height: number }) {
  const label = useRecordLabel(height);
  const body = (
    <>
      <span className="flow-kicker">
        {label.kind}
        {label.to && <Icon name="chevron" size={13} />}
      </span>
      <span className="flow-spread-label-title">{label.title}</span>
      {label.rows.map((row) => (
        <span key={row} className="flow-spread-label-row">
          {row}
        </span>
      ))}
    </>
  );
  // The whole label opens the album, when the album can be found.
  return label.to ? (
    <Link className="flow-spread-label is-link" to={label.to} aria-label={`Open ${label.kind.toLowerCase()} ${label.title}`}>
      {body}
    </Link>
  ) : (
    <div className="flow-spread-label">{body}</div>
  );
}

/* ---------- the album notes, beside the cover ---------- */

/**
 * The space the title and the actions leave beside the cover (under the buttons on a wide card, right of the
 * cover on a tall one): the album's genres and a line from Wikipedia worth telling. Its blocks are listed most
 * telling first and each shows whole or not at all (poster.css: a block that does not fit wraps out of sight), so
 * the line from Wikipedia goes first when the space is short. Its contents take no height of their own: the
 * notes never push the card into scrolling.
 */
export function AlbumNotes() {
  const track = useCurrentTrack();
  const facts = useResource(track.id && track.kind !== 'episode' ? `albumfacts:${track.id}` : null, (signal) =>
    albumFacts(track, signal),
  ).data;
  const genres = facts?.genres.slice(0, 4) ?? [];
  const fact = facts?.funFact;
  return (
    <div className="flow-notes" aria-label="About the album">
      <div className="flow-notes-in">
        {genres.length > 0 && (
          <div className="flow-notes-block">
            <span className="flow-kicker">{genres.length === 1 ? 'Genre' : 'Genres'}</span>
            <ul className="flow-notes-genres">
              {genres.map((g) => (
                <li key={g}>{g}</li>
              ))}
            </ul>
          </div>
        )}
        {fact && (
          <figure className="flow-notes-block flow-notes-fact">
            <span className="flow-kicker">Did you know</span>
            <blockquote>{fact}</blockquote>
            <figcaption>From Wikipedia</figcaption>
          </figure>
        )}
      </div>
    </div>
  );
}

/* ---------- the artist ---------- */

/** The playing track's artist: picture, the listener's own line about them, and a few tracks to play next. */
function useArtistSpot() {
  const track = useCurrentTrack();
  const id = track.artistId;
  const view = useResource(id ? `artist:${id}` : null, (signal) => source.artist(id, signal));
  // The playing track is already on the poster.
  const top: Track[] = (view.data?.top ?? []).filter((t) => t.id !== track.id).slice(0, 3);
  const near = view.data?.related.slice(0, 3).map((r) => r.name) ?? [];
  return {
    id,
    name: track.artistName,
    picture: view.data?.artist.cover ?? '',
    line: view.data?.facts ?? (near.length ? `Close to ${near.join(', ')}` : ''),
    top,
  };
}

function Portrait({ id, picture, name }: { id: string; picture: CoverRef; name: string }) {
  const box = useRef<HTMLSpanElement>(null);
  const sharp = useSharpCover(picture, box);
  return (
    <Link className="flow-portrait" to={`/artist/${id}`} aria-label={`Open ${name}`} tabIndex={-1}>
      <span ref={box}>
        <Cover id={sharp} radius="50%" />
      </span>
    </Link>
  );
}

/** Narrowest a track card may be: its title gets two whole lines. Fewer cards rather than cut names. */
const CARD_MIN = 200;

/** How many cards fit across `width` px. */
function useCardCount(box: RefObject<HTMLElement | null>, most: number): number {
  const [count, setCount] = useState(most);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => setCount(Math.max(1, Math.min(most, Math.floor((el.clientWidth + 8) / (CARD_MIN + 8)))));
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [box, most]);
  return count;
}

/* ---------- the spread ---------- */

/** Portrait, then the artist with their tracks as small cards, then a hairline and the record's label. */
function Spread({ height }: { height: number }) {
  const artist = useArtistSpot();
  const column = useRef<HTMLDivElement>(null);
  const cards = useCardCount(column, artist.top.length || 3);
  const style = { '--spread-h': `${height}px`, height } as CSSProperties;
  return (
    <div className="flow-stage-box flow-spread" style={style}>
      <Portrait id={artist.id} picture={artist.picture} name={artist.name} />
      <div className="flow-spread-artist" ref={column}>
        <Link className="flow-spread-who" to={`/artist/${artist.id}`}>
          <span className="flow-kicker">
            The artist
            <Icon name="chevron" size={13} />
          </span>
          <span className="flow-spread-name">{artist.name}</span>
        </Link>
        {artist.line && height >= 190 && <p className="flow-spread-line">{artist.line}</p>}
        {artist.top.length > 0 && (
          <ul className="flow-spread-cards" aria-label={`More by ${artist.name}`} style={{ gridTemplateColumns: `repeat(${cards}, minmax(0, 1fr))` }}>
            {artist.top.slice(0, cards).map((t) => (
              <li key={t.id}>
                <button type="button" onClick={() => player.playTrack(t.id)} aria-label={`Play ${t.title} next`}>
                  <Cover id={t.cover} size={36} radius={7} />
                  <span>
                    <b>{t.title}</b>
                    <small>{t.plays ? plural(t.plays, 'play') : formatClock(t.duration)}</small>
                  </span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
      <RecordLabel height={height} />
    </div>
  );
}

/* ---------- the stage ---------- */

/**
 * A Flow card much taller than wide (a portrait window) puts the cover above the title, as large as the height
 * allows, so the height goes to the poster instead of an empty stage. The card's own shape decides it, never what
 * is in it, so the choice cannot flip back and forth.
 */
function useCardShape(stage: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    const flow = stage.current?.closest<HTMLElement>('.flow');
    const sheet = flow?.closest<HTMLElement>('.main-sheet');
    if (!flow || !sheet) return;
    const measure = () => {
      const tall = sheet.clientHeight > sheet.clientWidth * 1.15;
      if (tall) flow.dataset.shape = 'tall';
      else delete flow.dataset.shape;
      flow.style.setProperty('--sheet-h', `${sheet.clientHeight}px`);
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(sheet);
    return () => {
      ro.disconnect();
      delete flow.dataset.shape;
    };
  }, [stage]);
}

/**
 * The space under the controls. It takes whatever height the card has left and never more, so the card does not
 * scroll; what shows in it is decided by that height (stagePlan.ts): the spread, the lyric strip, both, or nothing.
 */
export function PosterStage({ strip }: { strip: ReactNode }) {
  const track = useCurrentTrack();
  const ref = useRef<HTMLDivElement>(null);
  const [height, setHeight] = useState(0);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => setHeight(el.clientHeight);
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  useCardShape(ref);
  const playing = track.id !== '' && track.kind !== 'episode';
  // The lyrics already on screen in their own sheet or panel: the strip would only repeat them.
  const lyricsElsewhere = useLyricsOnScreen();
  const plan = stagePlan(height, playing, !lyricsElsewhere);
  return (
    <div className="flow-stage" ref={ref}>
      {plan.spread > 0 && <Spread height={plan.spread} />}
      {plan.strip > 0 && (
        <div className="flow-stage-strip" style={{ height: plan.strip }}>
          {strip}
        </div>
      )}
    </div>
  );
}
