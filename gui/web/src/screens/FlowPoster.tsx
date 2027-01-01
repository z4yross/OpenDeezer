/**
 * Flow on a computer or a TV, as a poster: the cover sharp at the size it is drawn, and the space under the
 * controls set like the lower half of a print: the artist (portrait, name, a few of their tracks) with the
 * record's label beside it, as on a museum wall. The lyrics keep their own sheet. The phone has its own poster
 * (FlowMobile); the compact window keeps the plain strip.
 */
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';
import type { CSSProperties, ReactNode, RefObject } from 'react';
import type { CoverRef, Track } from '../data/types';
import { albumFacts } from '../data/albumFacts';
import { albumOf, getTrack } from '../data/catalog';
import { formatClock, formatDay, formatMinutes, plural } from '../data/format';
import { source, useResource } from '../data/useResource';
import { Link } from '../router';
import { Cover, coverReady } from '../components/Cover';
import { Icon } from '../components/Icon';
import { artworkAt } from '../cover/size';
import { playNow, player, useCurrentTrack, usePlayer } from '../state/player';
import { useLyricsOnScreen } from '../state/lyricsOnScreen';
import { LISTS_MIN, stagePlanWithNotes } from './stagePlan';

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

/* ---------- the album notes, beside the cover or under the spread ---------- */

/** The fun fact is cut at an ellipsis rather than dropped, but never to fewer lines than this. */
const FACT_MIN_LINES = 2;
/** Nor drawn longer than this: past it the extra sentences and the track list say more. */
const FACT_MAX_LINES = 6;

/*
 * Whether the notes beside the cover show the fun fact. When they cannot, the stage gives the notes the room the
 * spread and the lyric strip leave (stagePlan.ts), so the fun fact has a second home before it is dropped.
 */
/** A yes or no the notes beside the cover report after each layout, for the stage to read. */
function besideFlag(): { set: (on: boolean) => void; use: () => boolean } {
  let value = false;
  const listeners = new Set<() => void>();
  return {
    set(on) {
      if (on === value) return;
      value = on;
      listeners.forEach((fn) => fn());
    },
    use: () =>
      useSyncExternalStore(
        (fn) => {
          listeners.add(fn);
          return () => listeners.delete(fn);
        },
        () => value,
        () => false,
      ),
  };
}

const besideFact = besideFlag();
const setBesideFact = besideFact.set;
const useBesideFact = besideFact.use;

/*
 * Whether the notes beside the cover show the album's tracks. When they cannot, a narrow tall card lists them in
 * the stage, in the height the rest of the stage leaves (PosterStage, `fill`).
 */
const besideTracks = besideFlag();

/** Whether `block` sits in the visible first column of `inner` (poster.css wraps what does not fit out of sight). */
const inFirstColumn = (inner: HTMLElement, block: HTMLElement | null): boolean =>
  !!block && block.offsetLeft < inner.clientWidth && block.offsetHeight > 0 && block.offsetTop + block.offsetHeight <= inner.clientHeight + 1;

/**
 * How many lines the first fun fact gets: what the notes' height leaves under the genres, so it shows cut at an
 * ellipsis rather than not at all where the title and the actions take most of the cover's height. `report` is
 * told, after each layout, whether the fun fact shows.
 */
function useFactLines(inner: RefObject<HTMLElement | null>, key: string, report?: (on: boolean) => void): { lines: number; factFirst: boolean } {
  const [fit, setFit] = useState({ lines: FACT_MAX_LINES, factFirst: false });
  const shows = () => {
    const el = inner.current;
    if (el && report) report(el.clientHeight > 0 && inFirstColumn(el, el.querySelector<HTMLElement>('.flow-notes-fact')));
  };
  useLayoutEffect(() => {
    const el = inner.current;
    if (!el) return;
    const measure = () => {
      const fact = el.querySelector<HTMLElement>('.flow-notes-fact');
      const quote = fact?.querySelector<HTMLElement>('blockquote');
      if (fact && quote) {
        const genres = el.querySelector<HTMLElement>('.flow-notes-genre');
        // The genres' height, wherever they sit: measured the same before or after the fact, so the order chosen
        // below cannot flip back and forth.
        const genreH = genres ? genres.offsetHeight + parseFloat(getComputedStyle(genres).marginTop) : 0;
        const lead = genres && genres.dataset.lead === 'true' ? genreH : 0;
        const css = getComputedStyle(quote);
        const lh = parseFloat(css.lineHeight) || 22;
        // The fact's kicker and margins: everything in its block but the quote's lines.
        const chrome = fact.offsetHeight - quote.offsetHeight + parseFloat(getComputedStyle(fact).marginTop) + parseFloat(css.marginTop);
        const room = el.clientHeight - chrome - 1;
        const withGenres = Math.floor((room - lead) / lh);
        // Too short for the genres and two lines of the fact: the fact goes first, the genres after it (or not at all).
        const factFirst = lead > 0 && withGenres < FACT_MIN_LINES && Math.floor(room / lh) >= FACT_MIN_LINES;
        const lines = factFirst ? Math.floor(room / lh) : withGenres;
        // Under the minimum it is left at the minimum: the block then does not fit and wraps out of sight whole.
        setFit({ lines: Math.max(FACT_MIN_LINES, Math.min(FACT_MAX_LINES, lines)), factFirst });
      }
      shows();
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [key]);
  // After the clamp is applied: does the fact show now?
  useLayoutEffect(shows);
  return fit;
}

/** How many rows of the album's track list fit the list's box (it takes what the notes leave). */
function useRowsThatFit(list: RefObject<HTMLElement | null>, count: number): number {
  const [rows, setRows] = useState(0);
  useLayoutEffect(() => {
    const el = list.current;
    if (!el) return;
    const measure = () => {
      const row = el.querySelector<HTMLElement>('li');
      const h = row?.offsetHeight || 30;
      setRows(Math.max(0, Math.floor((el.clientHeight + 1) / h)));
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [list, count]);
  return rows;
}

interface ListRow {
  id: string;
  title: string;
  /** Shown after the title, dimmed: the artist, on Up next. */
  by?: string;
  /** Seconds. */
  duration: number;
}

/**
 * A titled list of tracks as the notes draw them: as many whole rows as the box has room for; the row
 * at `at` is the playing one. A tap plays a row.
 */
function TrackRows({ kicker, rows, at = -1, queued = false }: { kicker: string; rows: ListRow[]; at?: number; queued?: boolean }) {
  // Rows of the queue itself jump to their row, for a guest too (as in the queue panel); a row of the album is
  // a song to play, which for a guest is a request.
  const play = queued ? playNow : player.playTrack;
  const listBox = useRef<HTMLOListElement>(null);
  const fit = useRowsThatFit(listBox, rows.length);
  // A window of the list around the playing row: the one before it, then what comes after.
  const shown = Math.min(fit, rows.length);
  const start = Math.max(0, Math.min(at - 1, rows.length - shown));
  return (
    <div className="flow-notes-block flow-notes-tracks">
      <span className="flow-kicker">{kicker}</span>
      <ol ref={listBox}>
        {rows.slice(start, start + Math.max(shown, 1)).map((t, i) => {
          const n = start + i;
          const playing = n === at;
          return (
            <li key={`${t.id}-${n}`} className={playing ? 'is-now' : undefined} aria-current={playing ? 'true' : undefined}>
              <button type="button" disabled={playing} onClick={() => play(t.id)} aria-label={playing ? `${t.title}, playing` : `Play ${t.title}`}>
                <span className="flow-notes-n">{playing ? <Icon name="volume" size={14} /> : n + 1}</span>
                <span className="flow-notes-t">
                  {t.title}
                  {t.by && <small> · {t.by}</small>}
                </span>
                <span className="flow-notes-d">{t.duration > 0 ? formatClock(t.duration) : ''}</span>
              </button>
            </li>
          );
        })}
      </ol>
    </div>
  );
}

/** The album's tracks, the playing one marked. */
function AlbumTrackList() {
  const { track, facts } = useNotesFacts();
  const list = facts?.list && facts.list.length > 1 ? facts.list : [];
  if (list.length === 0) return null;
  const now = list.findIndex((t) => t.id === track.id);
  const at = now >= 0 ? now : facts?.place ? facts.place - 1 : -1;
  return <TrackRows kicker="On the album" rows={list} at={at} />;
}

/** How many tracks the Up next list looks at, at most. */
const UP_NEXT_MOST = 20;

/** What plays after this track, in order. */
function useUpNext(): ListRow[] {
  const queue = usePlayer((s) => s.queue);
  const index = usePlayer((s) => s.index);
  return queue.slice(index + 1, index + 1 + UP_NEXT_MOST).map((id) => {
    const t = getTrack(id);
    return { id: t.id, title: t.title, by: t.artistName, duration: t.duration };
  });
}

/** The queue after this track, for a card with no side sheet to show it in. */
function UpNextList() {
  const rows = useUpNext();
  if (rows.length === 0) return null;
  return <TrackRows kicker="Up next" rows={rows} queued />;
}

/** The playing track's album facts, for the notes; nothing for an episode. */
function useNotesFacts() {
  const track = useCurrentTrack();
  const facts = useResource(track.id && track.kind !== 'episode' ? `albumfacts:${track.id}` : null, (signal) =>
    albumFacts(track, signal),
  ).data;
  const told = facts?.funFacts.length ? facts.funFacts : facts?.funFact ? [facts.funFact] : [];
  return { track, facts, told };
}

/**
 * What can be told about the album, most telling first: its genres, a line from Wikipedia worth telling, more of
 * the article, then its tracks with the playing one marked. The line from Wikipedia is cut at an ellipsis to the
 * lines the space has (two at the least); every other block shows whole or not at all (poster.css: a block that
 * does not fit wraps out of sight). Its contents take no height of their own: the notes never push the card into
 * scrolling.
 *
 * `beside`: in what the title and the actions leave beside the cover (under the buttons on a wide card, right of
 * the cover on a tall one). Otherwise in the stage, under the spread, where a wide box puts the words left and the
 * track list right.
 */
export function AlbumNotes({ beside = false, split = false }: { beside?: boolean; split?: boolean }) {
  const { facts, told } = useNotesFacts();
  const genres = facts?.genres.slice(0, 4) ?? [];
  const list = facts?.list && facts.list.length > 1 ? facts.list : [];
  const inner = useRef<HTMLDivElement>(null);
  const { lines, factFirst } = useFactLines(inner, `${told[0] ?? ''}|${genres.join('|')}|${split}`, beside ? setBesideFact : undefined);
  useEffect(() => (beside ? () => setBesideFact(false) : undefined), [beside]);
  const style = { '--fact-lines': lines } as CSSProperties;
  const genreBlock = genres.length > 0 && (
    <div className="flow-notes-block flow-notes-genre" data-lead={beside} style={beside && factFirst ? { order: 1 } : undefined}>
      <span className="flow-kicker">{genres.length === 1 ? 'Genre' : 'Genres'}</span>
      <ul className="flow-notes-genres">
        {genres.map((g) => (
          <li key={g}>{g}</li>
        ))}
      </ul>
    </div>
  );
  // Beside the cover the genres lead; in the stage the notes are there for the fun fact, so it leads.
  const words = (
    <>
      {beside && genreBlock}
      {told[0] && (
        <figure className="flow-notes-block flow-notes-fact">
          <figcaption>
            <span className="flow-kicker">Did you know</span>
            <small>Wikipedia</small>
          </figcaption>
          <blockquote>{told[0]}</blockquote>
        </figure>
      )}
      {told.slice(1).map((line) => (
        <blockquote key={line} className="flow-notes-block flow-notes-more">
          {line}
        </blockquote>
      ))}
      {!beside && genreBlock}
    </>
  );
  const tracks = list.length > 0 && <AlbumTrackList />;
  // Beside the cover: say whether the track list shows, so a narrow tall card can list it in the stage instead.
  useLayoutEffect(() => {
    const el = inner.current;
    if (!beside || !el) return;
    const report = () => besideTracks.set(el.clientHeight > 0 && inFirstColumn(el, el.querySelector<HTMLElement>('.flow-notes-tracks')));
    report();
    const ro = new ResizeObserver(report);
    ro.observe(el);
    return () => {
      ro.disconnect();
      besideTracks.set(false);
    };
  }, [beside, list.length, lines, factFirst, told[0]]);
  const place = beside ? '' : ' is-stage';
  if (split && tracks) {
    return (
      <div className={`flow-notes${place} is-split`} aria-label="About the album">
        <div className="flow-notes-col">
          <div className="flow-notes-in" ref={inner} style={style}>
            {words}
          </div>
        </div>
        <div className="flow-notes-col">
          <div className="flow-notes-in">{tracks}</div>
        </div>
      </div>
    );
  }
  return (
    <div className={`flow-notes${place}`} aria-label="About the album">
      <div className="flow-notes-in" ref={inner} style={style}>
        {words}
        {tracks}
      </div>
    </div>
  );
}

/** Whether the stage should give the notes room: there is a fun fact and the notes beside the cover cannot show it. */
function useNotesWanted(): boolean {
  const { told } = useNotesFacts();
  const beside = useBesideFact();
  return told.length > 0 && !beside;
}

/** While the stage shows the notes, the card says so: poster.css hides the ones beside the cover. */
function useNotesMoved(stage: RefObject<HTMLElement | null>, moved: boolean): void {
  useLayoutEffect(() => {
    const flow = stage.current?.closest<HTMLElement>('.flow');
    if (!flow) return;
    if (moved) flow.dataset.notes = 'stage';
    else delete flow.dataset.notes;
    return () => {
      delete flow.dataset.notes;
    };
  }, [stage, moved]);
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
/**
 * The fun fact as a column of the spread, before the record's label: its home on a wide card whose title and
 * actions leave no height beside the cover and whose stage has none to spare under the spread. Cut at an ellipsis
 * to the lines the spread's height has.
 */
function SpreadFact() {
  const { told } = useNotesFacts();
  const column = useRef<HTMLDivElement>(null);
  const { lines } = useFactLines(column, told[0] ?? '');
  if (!told[0]) return null;
  return (
    <div className="flow-spread-fact" ref={column} style={{ '--fact-lines': lines } as CSSProperties}>
      <figure className="flow-notes-fact">
        <figcaption>
          <span className="flow-kicker">Did you know</span>
          <small>Wikipedia</small>
        </figcaption>
        <blockquote>{told[0]}</blockquote>
      </figure>
    </div>
  );
}

function Spread({ height, fact = false }: { height: number; fact?: boolean }) {
  const artist = useArtistSpot();
  const column = useRef<HTMLDivElement>(null);
  const cards = useCardCount(column, artist.top.length || 3);
  const style = { '--spread-h': `${height}px`, height } as CSSProperties;
  return (
    <div className={`flow-stage-box flow-spread${fact ? ' has-fact' : ''}`} style={style}>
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
      {fact && <SpreadFact />}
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

/** Width from which the notes in the stage put the words left and the album's tracks right. */
const NOTES_SPLIT = 640;
/** Width from which the spread has room for a column with the fun fact (the artist keeps one track card at least). */
const SPREAD_FACT_WIDTH = 820;

/**
 * The space under the controls. It takes whatever height the card has left and never more, so the card does not
 * scroll; what shows in it is decided by that height (stagePlan.ts): the spread, the lyric strip, both, or nothing,
 * and the album notes under them when the notes beside the cover cannot show the fun fact.
 *
 * `timed`: the lyrics have timed lines (or are still loading). Untimed lyrics get no strip: its room goes to the
 * rest of the poster, and Lyrics stays a tap away (the side sheet's tab, or the card's own button).
 *
 * `fill`: a card with no side sheet (a narrow tall window). The height the plan leaves lists the album's tracks,
 * when the notes beside the cover could not, and what plays next: whole rows, or nothing.
 */
export function PosterStage({ strip, timed = true, fill = false }: { strip: ReactNode; timed?: boolean; fill?: boolean }) {
  const track = useCurrentTrack();
  const ref = useRef<HTMLDivElement>(null);
  const [box, setBox] = useState({ height: 0, width: 0 });
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => setBox({ height: el.clientHeight, width: el.clientWidth });
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  useCardShape(ref);
  const playing = track.id !== '' && track.kind !== 'episode';
  // The lyrics already on screen in their own sheet or panel: the strip would only repeat them.
  const lyricsElsewhere = useLyricsOnScreen();
  const wanted = useNotesWanted() && playing;
  const lyricsHere = timed && !lyricsElsewhere;
  const notesPlan = stagePlanWithNotes(box.height, playing, lyricsHere, wanted);
  useNotesMoved(ref, notesPlan.notes > 0);
  // No height for the notes anywhere: on a wide stage the spread gives the fun fact a column of its own.
  const factInSpread = wanted && notesPlan.notes === 0 && notesPlan.spread > 0 && box.width >= SPREAD_FACT_WIDTH;
  // A card with no side sheet: the lists take the height left after that, as the notes would (the spread gives up
  // some of its height for them, never the strip).
  const { facts } = useNotesFacts();
  const tracksBeside = besideTracks.use();
  const upNext = useUpNext().length > 0;
  const albumTracks = !tracksBeside && (facts?.list?.length ?? 0) > 1;
  const listsWanted = fill && playing && notesPlan.notes === 0 && (albumTracks || upNext);
  const listsPlan = listsWanted ? stagePlanWithNotes(box.height, playing, lyricsHere, true, LISTS_MIN) : notesPlan;
  const lists = listsWanted ? listsPlan.notes : 0;
  const plan = lists > 0 ? listsPlan : notesPlan;
  return (
    <div className="flow-stage" ref={ref}>
      {plan.spread > 0 && <Spread height={plan.spread} fact={factInSpread} />}
      {plan.strip > 0 && (
        <div className="flow-stage-strip" style={{ height: plan.strip }}>
          {strip}
        </div>
      )}
      {notesPlan.notes > 0 && (
        <div className="flow-stage-box flow-stage-notes" style={{ height: notesPlan.notes }}>
          <AlbumNotes split={box.width >= NOTES_SPLIT} />
        </div>
      )}
      {lists > 0 && (
        <div className="flow-stage-box flow-stage-notes" style={{ height: lists }}>
          <StageLists album={albumTracks} upNext={upNext} split={box.width >= NOTES_SPLIT} />
        </div>
      )}
    </div>
  );
}

/** The album's tracks and Up next under the rest of the stage: side by side on a wide stage, else the album first. */
function StageLists({ album, upNext, split }: { album: boolean; upNext: boolean; split: boolean }) {
  if (split && album && upNext) {
    return (
      <div className="flow-notes is-stage is-split" aria-label="Tracks">
        <div className="flow-notes-col">
          <div className="flow-notes-in">
            <AlbumTrackList />
          </div>
        </div>
        <div className="flow-notes-col">
          <div className="flow-notes-in">
            <UpNextList />
          </div>
        </div>
      </div>
    );
  }
  return (
    <div className="flow-notes is-stage" aria-label="Tracks">
      <div className="flow-notes-in">
        {album && <AlbumTrackList />}
        {upNext && <UpNextList />}
      </div>
    </div>
  );
}
