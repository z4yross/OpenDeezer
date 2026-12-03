/**
 * Flow on a computer or a TV, as a poster: the cover sharp at the size it is drawn, and the space under the
 * controls set like the lower half of a print: the artist (portrait, name, a few of their tracks) with the
 * record's label beside it, as on a museum wall. The lyrics keep their own sheet. The phone has its own poster
 * (FlowMobile); the compact window keeps the plain strip.
 */
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { RefObject } from 'react';
import type { CoverRef, Track } from '../data/types';
import { albumOf, findAlbum } from '../data/catalog';
import { formatClock, plural } from '../data/format';
import { source, useResource } from '../data/useResource';
import { Link } from '../router';
import { Cover, coverReady } from '../components/Cover';
import { Icon } from '../components/Icon';
import { artworkAt } from '../cover/size';
import { player, useCurrentTrack, usePlayer } from '../state/player';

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

/** Small capitals that name a block, and lead to more of it. */
function Kicker({ text, to }: { text: string; to?: string }) {
  if (!to) return <span className="flow-kicker">{text}</span>;
  return (
    <Link className="flow-kicker" to={to}>
      {text}
      <Icon name="chevron" size={13} />
    </Link>
  );
}

/** The record, as a museum label lists a work: its title, then date, place in the set, length and medium. */
function useRecordLabel() {
  const track = useCurrentTrack();
  const album = albumOf(track);
  const full = track.albumId ? findAlbum(track.albumId) : undefined;
  const format = usePlayer((s) => s.format);
  // A single is named after its track, which is already the title above.
  const single = !album.title || album.title.trim().toLowerCase() === track.title.trim().toLowerCase();
  const at = full ? full.trackIds.indexOf(track.id) : -1;
  const place = !single && full && at >= 0 && full.trackIds.length > 1 ? `track ${at + 1} of ${full.trackIds.length}` : '';
  return {
    kind: single ? 'Single' : 'Album',
    title: single ? track.title : album.title,
    to: album.id ? `/album/${album.id}` : undefined,
    year: album.year !== undefined ? String(album.year) : '',
    place,
    length: track.duration > 0 ? formatClock(track.duration) : '',
    format,
    plays: track.plays ? `Played ${plural(track.plays, 'time')}` : '',
  };
}

/** The playing track's artist: picture, the listener's own line about them, and a few tracks to play next. */
function useArtistSpot(limit: number) {
  const track = useCurrentTrack();
  const id = track.artistId;
  const view = useResource(id ? `artist:${id}` : null, (signal) => source.artist(id, signal));
  // The playing track is already on the poster.
  const top: Track[] = (view.data?.top ?? []).filter((t) => t.id !== track.id).slice(0, limit);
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

/** Portrait, then the artist with their tracks as small cards, then a hairline and the record's label in its own column. */
function Spread() {
  const artist = useArtistSpot(3);
  const label = useRecordLabel();
  return (
    <div className="flow-stage-box flow-spread">
      <Portrait id={artist.id} picture={artist.picture} name={artist.name} />
      <div className="flow-spread-artist">
        <Kicker text="The artist" to={`/artist/${artist.id}`} />
        <p className="flow-spread-name">{artist.name}</p>
        {artist.line && <p className="flow-spread-line">{artist.line}</p>}
        {artist.top.length > 0 && (
          <ul className="flow-spread-cards" aria-label={`More by ${artist.name}`}>
            {artist.top.map((t) => (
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
      <aside className="flow-spread-label" aria-label={`${label.kind}: ${label.title}`}>
        <Kicker text={label.kind} to={label.to} />
        <p className="flow-spread-label-title">{label.title}</p>
        <p>{[label.year, label.place].filter(Boolean).join(', ')}</p>
        <p>{[label.length, label.format].filter(Boolean).join(' · ')}</p>
        {label.plays && <p className="flow-spread-label-dim">{label.plays}</p>}
      </aside>
    </div>
  );
}

/** The space under the controls. */
export function PosterStage() {
  const track = useCurrentTrack();
  if (track.id === '' || track.kind === 'episode') return <div className="flow-stage" />;
  return (
    <div className="flow-stage">
      <Spread />
    </div>
  );
}
