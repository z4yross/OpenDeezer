/** Small shared controls. */
import type { KeyboardEvent, ReactNode } from 'react';
import { albumOf, artistOf, getTrack } from '../data/catalog';
import { formatClock } from '../data/format';
import type { Track } from '../data/types';
import { Link } from '../router';
import { player, useIsKept, usePlayer } from '../state/player';
import { Cover } from './Cover';
import { Icon } from './Icon';

interface TabsProps<T extends string> {
  label: string;
  tabs: readonly { id: T; label: string }[];
  value: T;
  onChange: (id: T) => void;
  /** Tabs share the width equally instead of hugging their labels. */
  stretch?: boolean;
  /** "radio": the same control picking a value instead of a view; announced as a radio group. */
  kind?: 'tabs' | 'radio';
}

/**
 * One tab stop for the whole set; the arrow keys, Home and End move between
 * the options and select as they go, as tab lists and radio groups do.
 */
export function Tabs<T extends string>({ label, tabs, value, onChange, stretch = false, kind = 'tabs' }: TabsProps<T>) {
  const radio = kind === 'radio';
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const at = tabs.findIndex((tab) => tab.id === value);
    const last = tabs.length - 1;
    let to = -1;
    if (event.key === 'ArrowRight' || event.key === 'ArrowDown') to = at >= last ? 0 : at + 1;
    else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') to = at <= 0 ? last : at - 1;
    else if (event.key === 'Home') to = 0;
    else if (event.key === 'End') to = last;
    if (to < 0 || !tabs[to]) return;
    event.preventDefault();
    onChange(tabs[to].id);
    (event.currentTarget.children[to] as HTMLElement | undefined)?.focus();
  };
  return (
    <div className={`tabs${stretch ? ' tabs-stretch' : ''}`} role={radio ? 'radiogroup' : 'tablist'} aria-label={label} onKeyDown={onKeyDown}>
      {tabs.map((tab, i) => {
        const on = tab.id === value;
        // With nothing selected the first option is the way in.
        const reachable = on || (i === 0 && !tabs.some((t) => t.id === value));
        return (
          <button
            key={tab.id}
            type="button"
            role={radio ? 'radio' : 'tab'}
            aria-selected={radio ? undefined : on}
            aria-checked={radio ? on : undefined}
            tabIndex={reachable ? 0 : -1}
            className={on ? 'is-on' : undefined}
            onClick={() => onChange(tab.id)}
          >
            {tab.label}
          </button>
        );
      })}
    </div>
  );
}

export function Toggle({ label, on, onChange }: { label: string; on: boolean; onChange: (on: boolean) => void }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      aria-label={label}
      className={`toggle${on ? ' is-on' : ''}`}
      onClick={() => onChange(!on)}
    />
  );
}

/** Heart button: keep or stop keeping a track. Absent for what cannot be kept (nothing playing, an episode). */
export function KeepToggle({ track, size = 20 }: { track: Track; size?: number }) {
  const kept = useIsKept(track.id);
  if (!track.id || track.kind === 'episode') return null;
  return (
    <button
      type="button"
      className={`icon-btn keep-toggle${kept ? ' is-kept' : ''}`}
      aria-pressed={kept}
      aria-label={kept ? `Stop keeping ${track.title}` : `Keep ${track.title}`}
      onClick={() => player.toggleKeep(track.id)}
    >
      <Icon name="heart" size={size} filled={kept} />
    </button>
  );
}

/** Placeholder for the per-item menu. It has no menu yet. */
export function MoreButton({ label }: { label: string }) {
  return (
    <button type="button" className="icon-btn" aria-label={`More options for ${label}`}>
      <Icon name="more" />
    </button>
  );
}

export function RoundPlay({ label, size = 40, onClick }: { label: string; size?: number; onClick: () => void }) {
  return (
    <button type="button" className="round-play" style={{ width: size, height: size }} aria-label={label} onClick={onClick}>
      <Icon name="play" size={Math.round(size / 2)} />
    </button>
  );
}

export function NewBadge() {
  return <span className="new-badge">NEW</span>;
}

/** The track's artist, linked when the artist has a page to go to. */
export function ArtistLink({ track }: { track: Track }) {
  const artist = artistOf(track);
  if (!artist.id) return <span>{artist.name}</span>;
  return (
    <Link className="quiet-link" to={`/artist/${artist.id}`}>
      {artist.name}
    </Link>
  );
}

/**
 * The track's artist, then what the title's notes leave for this line (titleParts): the version, dimmed, and the
 * featured artists ("Ronnie James Dio · feat. Jason Christopher, …"). The line's box cuts it at an ellipsis.
 */
export function ArtistWithFeat({ track, feat, version = '' }: { track: Track; feat: string; version?: string }) {
  const rest = [version, feat && `feat. ${feat}`].filter(Boolean).join(' · ');
  return (
    <>
      <ArtistLink track={track} />
      {rest && <span className="title-feat"> · {rest}</span>}
    </>
  );
}

interface AlbumLinkProps {
  track: Track;
  className?: string;
  /** Used as the accessible name when the link wraps a cover. */
  labelled?: boolean;
  children: ReactNode;
}

/**
 * Link to the track's album. Engine tracks name their album but carry no
 * album id, so there the content is shown without a link.
 */
export function AlbumLink({ track, className, labelled = false, children }: AlbumLinkProps) {
  const album = albumOf(track);
  if (!album.id) return <span className={className}>{children}</span>;
  return (
    <Link to={`/album/${album.id}`} className={className} aria-label={labelled ? `Open album ${album.title}` : undefined}>
      {children}
    </Link>
  );
}

interface TrackRowProps {
  trackId: string;
  /** Leading cell, before the cover: a rank, a time, a grip. */
  lead?: ReactNode;
  coverSize?: number;
  /** Second line under the title. Defaults to the artist. */
  sub?: ReactNode;
  /** Cells after the title. */
  children?: ReactNode;
  className?: string;
  onPlay?: () => void;
}

/**
 * A playable row. The title is the real button and stretches over the row;
 * other controls inside sit above it.
 */
export function TrackRow({ trackId, lead, coverSize = 40, sub, children, className, onPlay }: TrackRowProps) {
  const track = getTrack(trackId);
  const isCurrent = usePlayer((s) => s.currentId === trackId);
  return (
    <div className={`row${isCurrent ? ' is-current' : ''}${className ? ` ${className}` : ''}`}>
      {lead}
      {coverSize > 0 && <Cover id={track.cover} size={coverSize} radius={Math.round(coverSize * 0.23)} />}
      <div className="row-text">
        <button
          type="button"
          className="row-hit"
          aria-label={`Play ${track.title} by ${artistOf(track).name}`}
          aria-current={isCurrent ? 'true' : undefined}
          onClick={onPlay ?? (() => player.playTrack(trackId))}
        >
          {track.title}
        </button>
        {track.isNew && <NewBadge />}
        {sub !== null && <small>{sub ?? artistOf(track).name}</small>}
      </div>
      {children}
    </div>
  );
}

/** "Artist · Album", leaving out whichever is unknown. */
export function byline(track: Track): string {
  return [artistOf(track).name, albumOf(track).title].filter(Boolean).join(' · ');
}

export const clock = formatClock;
