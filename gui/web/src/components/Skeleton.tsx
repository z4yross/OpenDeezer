/**
 * Loading skeletons: grey shapes where the content will be, with a slow shine
 * (none with reduced motion). Built from the screens' own layout classes, so a
 * skeleton takes the room its content will take and nothing jumps when the
 * data arrives. Styles in styles/skeleton.css.
 *
 * The pieces: `Skeleton` (the announced wrapper), `Bone` (a block), `Line` (a
 * line of text, as tall as the text it stands for), `SkCover`, `SkPill`,
 * `SkRow`, `SkTiles`, `SkTabs`. The screens' skeletons are composed of them at
 * the bottom of this file.
 */
import type { CSSProperties, ElementType, ReactNode } from 'react';
import { isMock } from '../api/config';
import { useBreakpoint } from '../hooks';

/** Widths that make a column of lines look like text, picked by position so a skeleton is the same on every render. */
const LINE_WIDTHS = ['62%', '46%', '74%', '54%', '68%', '40%', '58%', '50%'];
const NOTE_WIDTHS = [64, 48, 72, 56, 40, 60];

export const lineWidth = (i: number, widths: readonly string[] = LINE_WIDTHS): string => widths[((i % widths.length) + widths.length) % widths.length];
const noteWidth = (i: number): number => NOTE_WIDTHS[i % NOTE_WIDTHS.length];

const times = (n: number) => Array.from({ length: n }, (_, i) => i);

/**
 * The wrapper of every skeleton: announced once to a screen reader as `label`,
 * the shapes themselves hidden from it. It fades in after a moment, so data
 * that comes quickly never flashes a skeleton.
 */
export function Skeleton({ label, className, children }: { label: string; className?: string; children: ReactNode }) {
  return (
    <div className={`skeleton${className ? ` ${className}` : ''}`} role="status" aria-live="polite" aria-busy="true">
      <span className="state-sr">{label}…</span>
      <div className="skeleton-body" aria-hidden="true">
        {children}
      </div>
    </div>
  );
}

/** A plain block. Sizes in px or any CSS length. */
export function Bone({
  w,
  h,
  r,
  className,
  style,
}: {
  w?: number | string;
  h?: number | string;
  r?: number | string;
  className?: string;
  style?: CSSProperties;
}) {
  return <i className={`sk${className ? ` ${className}` : ''}`} style={{ width: w, height: h, borderRadius: r, ...style }} />;
}

/**
 * One line of text. It is rendered as `as` (a `b`, `small`, `h1`...) holding a
 * space, so it is exactly as tall as that text would be wherever it stands;
 * the bar is drawn inside, `w` wide.
 */
export function Line({ w = '60%', as: Tag = 'span', className }: { w?: number | string; as?: ElementType; className?: string }) {
  return (
    <Tag className={`sk-line${className ? ` ${className}` : ''}`} style={{ width: w }}>
      {' '}
    </Tag>
  );
}

/** A cover: fixed `size`, or the parent's width when there is none (square). */
export function SkCover({ size, radius = 12 }: { size?: number; radius?: number | string }) {
  const style: CSSProperties = size ? { width: size, height: size, borderRadius: radius } : { borderRadius: radius };
  return <i className={`sk sk-cover${size ? '' : ' is-fluid'}`} style={style} />;
}

/** A pill button (`.pill`): `w` wide, or round with `icon`. */
export function SkPill({ w = 96, icon = false }: { w?: number; icon?: boolean }) {
  return (
    <span className={`pill sk sk-pill${icon ? ' is-icon' : ''}`} style={{ width: icon ? undefined : w }}>
      {icon ? <span className="sk-pill-icon" /> : ' '}
    </span>
  );
}

/** A small note at the end of a row (`.row-note`). */
export function SkNote({ w = 48, className = 'row-note' }: { w?: number; className?: string }) {
  return <Line as="span" w={w} className={className} />;
}

/** The round icon button at the end of a row (more, keep). */
export const SkIcon = ({ size = 16 }: { size?: number }) => <Bone w={size} h={size} r="50%" className="sk-icon" />;

interface SkRowProps {
  /** Index in its list: varies the line widths. */
  i: number;
  /** Before the cover: a number, a time. */
  lead?: ReactNode;
  /** Cover size in px; 0 for none. */
  cover?: number;
  coverRadius?: number;
  /** The second line under the title; false for none. */
  sub?: boolean;
  /** What follows the text: notes, buttons. One cell each, as in the real row. */
  after?: ReactNode;
  className?: string;
}

/** A track row (`.row`), cell for cell as `TrackRow` draws it. */
export function SkRow({ i, lead, cover = 40, coverRadius, sub = true, after, className }: SkRowProps) {
  return (
    <div className={`row sk-row${className ? ` ${className}` : ''}`}>
      {lead}
      {cover > 0 && <SkCover size={cover} radius={coverRadius ?? Math.round(cover * 0.23)} />}
      <div className="row-text">
        <Line as="b" w={lineWidth(i)} />
        {sub && <Line as="small" w={lineWidth(i + 3)} />}
      </div>
      {after}
    </div>
  );
}

/** Tiles of a grid (`.tile-grid`, `.kept-grid`...): a cover and up to two lines under it. */
export function SkTiles({
  count,
  className = 'tile-grid',
  radius = 14,
  lines = 2,
}: {
  count: number;
  className?: string;
  radius?: number | string;
  lines?: 0 | 1 | 2;
}) {
  return (
    <div className={className}>
      {times(count).map((i) => (
        <div className="tile-link" key={i}>
          <SkCover radius={radius} />
          {lines > 0 && <Line as="b" w={lineWidth(i, ['78%', '60%', '70%', '52%'])} />}
          {/* A div, not a small: the real note is inline, on a line as tall as the tile's own. */}
          {lines > 1 && <Line as="div" w={lineWidth(i + 2, ['50%', '38%', '56%', '44%'])} />}
        </div>
      ))}
    </div>
  );
}

/** A tab bar (`.tabs`) with `count` tabs, the first one selected. */
export function SkTabs({ count, wide = false }: { count: number; wide?: boolean }) {
  return (
    <div className={`tabs-wrap${wide ? ' is-wide' : ''}`}>
      <div className={`tabs${wide ? ' tabs-stretch' : ''}`}>
        {times(count).map((i) => (
          <span className={`sk-tab${i === 0 ? ' is-on' : ''}`} key={i}>
            <Line w={noteWidth(i) + 16} />
          </span>
        ))}
      </div>
    </div>
  );
}

/** A heading (`h2`) that is still to come. */
export const SkHeading = ({ w = 140, className }: { w?: number | string; className?: string }) => (
  <Line as="h2" w={w} className={className} />
);

/* ---------- the screens ---------- */

export function HomeSkeleton() {
  const bp = useBreakpoint();
  const mobile = bp === 'mobile';
  return (
    <Skeleton label="Loading Home">
      <SkHeading w={130} />
      <div className="keep-going">
        {times(3).map((i) =>
          mobile ? (
            <div className="keep-card" key={i}>
              <SkCover radius={16} />
              <Line as="b" w="80%" />
              <Line as="small" w="56%" />
            </div>
          ) : (
            <div className="keep-card" key={i}>
              <SkCover radius={14} />
              <div>
                <Line as="b" w={lineWidth(i, ['74%', '58%', '66%'])} />
                <Line as="small" w={lineWidth(i, ['60%', '70%', '52%'])} />
                <Bone w={40} h={40} r="50%" />
              </div>
            </div>
          ),
        )}
      </div>
      <SkHeading w={150} />
      <div className="sent">
        {times(mobile ? 4 : 5).map((i) => (
          <Bone key={i} className="sent-tile" />
        ))}
      </div>
      <SkHeading w={90} />
      <div className="lately">
        {times(mobile ? 3 : 6).map((i) => (
          <SkRow key={i} i={i} after={<SkNote w={noteWidth(i) + 20} />} />
        ))}
      </div>
    </Skeleton>
  );
}

/** An album, a playlist or a podcast show: the cover and title block, then the list. */
export function AlbumSkeleton({ kind = 'album', rows = 9 }: { kind?: 'album' | 'playlist' | 'podcast'; rows?: number }) {
  const mobile = useBreakpoint() === 'mobile';
  const podcast = kind === 'podcast';
  const actions = (
    <div className="actions">
      <SkPill w={podcast ? 128 : mobile ? 76 : 86} />
      <SkPill w={podcast ? 112 : mobile ? 98 : 104} />
      {!podcast && <SkPill w={mobile ? 40 : 128} icon={mobile} />}
      {!podcast && <SkPill icon />}
      {!podcast && !mobile && <SkPill icon />}
      {!podcast && <SkPill icon />}
    </div>
  );
  const mine = podcast ? (
    <div className="podcast-about">
      <Line as="p" w="92%" />
      <Line as="p" w="70%" />
    </div>
  ) : (
    <div className="album-meta album-mine">
      <Line w={mobile ? '80%' : 300} />
    </div>
  );
  return (
    <Skeleton label={`Loading ${kind}`} className={`album${podcast ? ' podcast-show' : ''}`}>
      <div className="album-head">
        <SkCover radius={mobile ? 16 : 22} />
        <div>
          <Line as="h1" w={mobile ? '90%' : '64%'} />
          {!podcast && (
            <div className="album-by">
              <Line w={mobile ? '60%' : 200} />
            </div>
          )}
          <div className="album-meta">
            <Line w={mobile ? '80%' : 300} />
          </div>
          {!mobile && actions}
          {!mobile && mine}
        </div>
      </div>
      {mobile && actions}
      {mobile && mine}
      {podcast ? (
        <EpisodeRows count={rows} />
      ) : (
        <div className="tracklist">
          {times(rows).map((i) => (
            <SkRow
              key={i}
              i={i}
              cover={0}
              sub={kind === 'playlist'}
              lead={<SkNote w={mobile ? 10 : 12} className="row-num" />}
              after={
                <>
                  {/* Play counts exist in the demo only (see Album.tsx). */}
                  {!mobile && isMock && <SkNote w={noteWidth(i)} />}
                  <SkNote w={32} />
                  <SkIcon />
                </>
              }
            />
          ))}
        </div>
      )}
    </Skeleton>
  );
}

export function ArtistSkeleton() {
  return (
    <Skeleton label="Loading artist" className="artist">
      <Line as="h1" w="46%" />
      <Line as="p" w="38%" className="artist-facts" />
      <div className="actions">
        <SkPill w={140} />
        <SkPill w={128} />
        <SkPill w={120} />
        <SkPill icon />
      </div>
      <div className="artist-cols">
        <div className="artist-top">
          <SkHeading w={110} />
          {times(5).map((i) => (
            <SkRow key={i} i={i} cover={44} after={<SkNote w={noteWidth(i)} />} />
          ))}
        </div>
        <div>
          <SkHeading w={80} />
          <SkTiles count={2} className="artist-albums" radius={16} />
          <SkTiles count={4} className="artist-albums is-small" radius={10} lines={0} />
        </div>
      </div>
    </Skeleton>
  );
}

/** The sub-line under a tab bar: a count at the left, an action at the right. */
function SkSubLine({ right = 70 }: { right?: number }) {
  return (
    <div className="sub-line">
      <Line w={120} />
      <Line w={right} />
    </div>
  );
}

/** `grid`: the tab that opens shows tiles (albums, playlists); otherwise rows (liked songs, downloads). */
export function KeptSkeleton({ grid }: { grid: boolean }) {
  const mobile = useBreakpoint() === 'mobile';
  return (
    <Skeleton label="Loading what you kept">
      <SkTabs count={mobile ? 3 : 4} wide />
      <SkSubLine />
      {grid ? (
        <SkTiles count={8} className="kept-grid" radius={16} />
      ) : (
        <div className="liked-list">
          {times(9).map((i) => (
            <SkRow key={i} i={i} cover={44} after={<><SkNote w={32} /><SkIcon /></>} />
          ))}
        </div>
      )}
    </Skeleton>
  );
}

export function ChartsSkeleton() {
  const mobile = useBreakpoint() === 'mobile';
  const rows = mobile ? 8 : 14;
  return (
    <Skeleton label="Loading charts">
      {/* The demo has a chart per country and genre; the engine has only the global one, without tabs. */}
      {isMock && <SkTabs count={6} />}
      <SkSubLine right={160} />
      <div className="chart-list" style={{ '--rows': Math.ceil(rows / 2) } as CSSProperties}>
        {times(rows).map((i) => (
          <SkRow
            key={i}
            i={i}
            cover={44}
            lead={<SkNote w={16} className="chart-rank" />}
            after={
              <>
                <SkNote w={noteWidth(i)} />
                <SkIcon />
              </>
            }
          />
        ))}
      </div>
    </Skeleton>
  );
}

export function HistorySkeleton() {
  return (
    <Skeleton label="Loading history">
      <SkTabs count={4} />
      {[6, 4].map((count, day) => (
        <section key={day}>
          <div className="day-line">
            <Line as="h2" w={day === 0 ? 70 : 96} />
            <Line w={180} />
          </div>
          {times(count).map((i) => (
            <SkRow
              key={i}
              i={i + day}
              lead={<SkNote w={38} className="row-note row-time" />}
              after={
                <>
                  <SkNote w={110} className="row-note history-source" />
                  <SkNote w={44} />
                  <SkIcon />
                </>
              }
            />
          ))}
        </section>
      ))}
    </Skeleton>
  );
}

export function DownloadRowsSkeleton({ count = 4 }: { count?: number }) {
  return (
    <div className="download-list">
      {times(count).map((i) => (
        <SkRow
          key={i}
          i={i}
          cover={52}
          coverRadius={11}
          after={
            <>
              <SkNote w={80} />
              <SkNote w={52} className="row-note download-size" />
              <SkIcon />
            </>
          }
        />
      ))}
    </div>
  );
}

export function DownloadsSkeleton({ usage }: { usage: boolean }) {
  return (
    <Skeleton label="Loading downloads">
      {usage && <Bone className="usage sk-usage" />}
      <DownloadRowsSkeleton count={usage ? 6 : 3} />
      <div className="chip-row downloads-foot">
        {[180, 120].map((w) => (
          <span className="chip sk sk-pill" key={w} style={{ width: w }}>
            {' '}
          </span>
        ))}
      </div>
    </Skeleton>
  );
}

/** Search results while the engine looks: the top artist and tracks, then tiles. */
export function SearchSkeleton() {
  const mobile = useBreakpoint() === 'mobile';
  return (
    <Skeleton label="Searching">
      <div className={`search-cols${mobile ? ' is-single' : ''}`}>
        {!mobile && (
          <div className="top-result">
            <SkCover size={132} radius="50%" />
            <Line as="span" w="70%" className="top-result-name" />
            <Line as="small" w="44%" />
            <div className="actions">
              <SkPill w={82} />
              <SkPill w={110} />
            </div>
          </div>
        )}
        <div className="search-tracks">
          <SkHeading w={70} />
          {times(4).map((i) => (
            <SkRow key={i} i={i} cover={44} after={<><SkNote w={32} /><SkIcon /></>} />
          ))}
        </div>
      </div>
      <SkHeading w={190} className="search-section" />
      <SkTiles count={mobile ? 4 : 6} />
    </Skeleton>
  );
}

function EpisodeRows({ count }: { count: number }) {
  return (
    <div className="episodes">
      {times(count).map((i) => (
        <SkRow
          key={i}
          i={i}
          cover={56}
          coverRadius={12}
          after={
            <>
              <div className="episode-progress" />
              <Bone w={40} h={40} r="50%" />
            </>
          }
        />
      ))}
    </div>
  );
}

export function PodcastsSkeleton() {
  const mobile = useBreakpoint() === 'mobile';
  return (
    <Skeleton label="Loading podcasts">
      <section>
        <SkHeading w={140} />
        <SkTiles count={mobile ? 2 : 6} />
      </section>
      <section>
        <SkHeading w={150} />
        <EpisodeRows count={3} />
      </section>
      <section>
        <SkHeading w={90} />
        <SkTiles count={mobile ? 4 : 6} />
      </section>
    </Skeleton>
  );
}

/** Lyrics on their way: lines of a verse, in whatever size the lyrics view gives its lines. */
export function LyricsSkeleton({ lines = 6 }: { lines?: number }) {
  return (
    <Skeleton label="Loading lyrics" className="sk-lyrics">
      {times(lines).map((i) => (
        <Line as="p" key={i} w={lineWidth(i, ['72%', '58%', '80%', '46%', '66%', '52%'])} />
      ))}
    </Skeleton>
  );
}

/** The cells of a queue row (`.queue li`): grip, cover, title and artist, length, more. */
export function QueueSkeletonCells({ i }: { i: number }) {
  return (
    <>
      <span />
      <SkCover size={38} radius={9} />
      <div className="queue-text">
        <Line as="span" w={lineWidth(i)} />
        <Line as="small" w={lineWidth(i + 3)} />
      </div>
      <SkNote w={30} className="queue-time" />
      <SkIcon />
    </>
  );
}

/** Queue rows that are still to come, as items of the queue's own list. */
export function QueueSkeletonRows({ count }: { count: number }) {
  return (
    <>
      {times(count).map((i) => (
        <li className="sk-row" key={i} aria-hidden="true">
          <QueueSkeletonCells i={i} />
        </li>
      ))}
    </>
  );
}

/** The queue panel's list while an endless queue (Flow, a mix) is fetched. */
export function QueueSkeleton({ count = 6 }: { count?: number }) {
  return (
    <Skeleton label="Loading the queue">
      <p className="panel-meta">
        <Line w={110} />
      </p>
      <ul className="queue">
        <QueueSkeletonRows count={count} />
      </ul>
    </Skeleton>
  );
}

/** Rows with a cover and two lines: the history panel, Remote and other short lists. */
export function RowsSkeleton({ label, rows = 6, cover = 40 }: { label: string; rows?: number; cover?: number }) {
  return (
    <Skeleton label={label}>
      {times(rows).map((i) => (
        <SkRow key={i} i={i} cover={cover} className="sk-plain" />
      ))}
    </Skeleton>
  );
}
