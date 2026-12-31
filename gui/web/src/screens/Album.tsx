import { isMock } from '../api/config';
import { formatClock, formatMinutes, plural } from '../data/format';
import type { AlbumView as AlbumData } from '../data/source';
import { source, useResource } from '../data/useResource';
import { useBreakpoint } from '../hooks';
import { Link } from '../router';
import { KeepToggle, TrackRow } from '../components/bits';
import { Cover } from '../components/Cover';
import { FitTitle } from '../components/FitTitle';
import { notesLine, titleParts } from '../data/titleParts';
import { Icon } from '../components/Icon';
import { AlbumSkeleton } from '../components/Skeleton';
import { Empty, Loaded } from '../components/states';
import { startDownload } from '../state/downloads';
import { useIsDevice } from '../state/session';
import { playFromList, player, shuffled, usePlayer } from '../state/player';

export function NotFound({ what }: { what: string }) {
  return (
    <div className="not-found">
      <h1>Not here</h1>
      <p>{isMock ? `That ${what} is not in the demo library.` : `That ${what} could not be found.`}</p>
      <Link className="pill is-primary" to="/home">
        Back to Home
      </Link>
    </div>
  );
}

/** An album page, or a playlist page: the same sheet, fed from a different list. */
export function Album({ id, kind = 'album' }: { id: string; kind?: 'album' | 'playlist' }) {
  const view = useResource(id ? `${kind}:${id}` : null, (signal) => (kind === 'album' ? source.album(id, signal) : source.playlist(id, signal)));
  if (!id) return <NotFound what={kind} />;
  return (
    <Loaded resource={view} skeleton={<AlbumSkeleton kind={kind} />}>
      {(data) => (data ? <AlbumView album={data} /> : <NotFound what={kind} />)}
    </Loaded>
  );
}

function AlbumView({ album }: { album: AlbumData }) {
  const mobile = useBreakpoint() === 'mobile';
  // Downloads go to the computer's disk and are the computer's to start.
  const device = useIsDevice();
  const { tracks } = album;
  const ids = tracks.map((t) => t.id);
  const kept = usePlayer((s) => ids.filter((id) => s.kept.has(id)).length);
  // Play counts exist in the demo only; the engine has none per track.
  const counted = tracks.length > 0 && tracks.every((t) => t.plays !== undefined);
  const plays = tracks.reduce((sum, t) => sum + (t.plays ?? 0), 0);
  const length = formatMinutes(tracks.reduce((sum, t) => sum + t.duration, 0));
  const since = album.playedSince ? ` since ${album.playedSince}` : '';
  const mine = `You kept ${kept} of ${tracks.length}${counted ? ` · played ${plural(plays, 'time')}${since}` : ''}`;
  const play = (index: number) => player.playQueue(ids, index, album.title);
  // A row: a guest asks for that song; the Play button above is the one that replaces the queue.
  const playRow = (index: number) => playFromList(ids, index, album.title);
  const noun = album.kind;

  const facts = album.facts.filter((fact) => !mobile || !fact.wide).map((fact) => fact.text);
  const year = facts.find((text) => /^\d{4}$/.test(text));
  const meta = [...(year ? [year] : []), plural(tracks.length, 'track'), length, ...facts.filter((text) => text !== year)];

  const actions = (
    <div className="actions">
      <button type="button" className="pill is-primary" onClick={() => play(0)} disabled={tracks.length === 0}>
        <Icon name="play" size={18} />
        Play
      </button>
      <button type="button" className="pill" onClick={() => player.playQueue(shuffled(ids), 0, album.title)} disabled={tracks.length === 0}>
        <Icon name="shuffle" />
        Shuffle
      </button>
      {album.kept !== undefined &&
        (mobile ? (
          <button type="button" className="pill is-icon" aria-label={album.kept ? 'Album kept' : 'Keep album'}>
            <Icon name="heart" filled={album.kept} />
          </button>
        ) : (
          <button type="button" className="pill">
            <Icon name="heart" filled={album.kept} />
            {album.kept ? 'Album kept' : 'Keep album'}
          </button>
        ))}
      {!device && (
        <button
          type="button"
          className="pill is-icon"
          aria-label={`Download ${noun}`}
          onClick={() => startDownload({ kind: noun, id: album.id, title: album.title, cover: album.cover })}
        >
          <Icon name="download" />
        </button>
      )}
      {!mobile && (
        <button type="button" className="pill is-icon" aria-label={`Add ${noun} to a playlist`}>
          <Icon name="plus" />
        </button>
      )}
      <button type="button" className="pill is-icon" aria-label={`More options for ${album.title}`}>
        <Icon name="more" />
      </button>
    </div>
  );

  // A long name keeps its notes ("Deluxe Edition, Remastered 2024") for a small line under the large part.
  const head = titleParts(album.title);
  const headNote = notesLine(head);

  return (
    <div className="album">
      <div className="album-head">
        <Cover id={album.cover} radius={mobile ? 16 : 22} />
        <div>
          <FitTitle text={head.main} full={album.title} />
          {headNote && <p className="title-version">{headNote}</p>}
          {album.by && (
            <div className="album-by">
              {album.by.link ? (
                <Link className="quiet-link" to={album.by.link}>
                  {album.by.name}
                </Link>
              ) : (
                album.by.name
              )}
            </div>
          )}
          <div className="album-meta">{meta.join(' · ')}</div>
          {!mobile && actions}
          {!mobile && <div className="album-meta album-mine">{mine}</div>}
        </div>
      </div>
      {mobile && actions}
      {mobile && <div className="album-meta album-mine">{mine}</div>}
      {tracks.length === 0 ? (
        <Empty>This {noun} has no tracks.</Empty>
      ) : (
        <div className="tracklist">
          {tracks.map((track, i) => (
            <TrackRow
              key={`${track.id}-${i}`}
              trackId={track.id}
              coverSize={0}
              lead={<span className="row-num">{i + 1}</span>}
              sub={mobile && track.plays !== undefined ? plural(track.plays, 'play') : noun === 'playlist' ? undefined : null}
              onPlay={() => playRow(i)}
            >
              {!mobile && track.plays !== undefined && <span className="row-note">{plural(track.plays, 'play')}</span>}
              <span className="row-note">{formatClock(track.duration)}</span>
              <KeepToggle track={track} />
            </TrackRow>
          ))}
        </div>
      )}
    </div>
  );
}
