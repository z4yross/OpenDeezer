import { albumOf } from '../data/catalog';
import { plural } from '../data/format';
import type { ArtistView } from '../data/source';
import { source, useResource } from '../data/useResource';
import { Link } from '../router';
import { TrackRow } from '../components/bits';
import { Cover } from '../components/Cover';
import { FitTitle } from '../components/FitTitle';
import { Icon } from '../components/Icon';
import { ArtistSkeleton } from '../components/Skeleton';
import { Empty, Loaded } from '../components/states';
import { player } from '../state/player';
import { NotFound } from './Album';

export function Artist({ id }: { id: string }) {
  const view = useResource(id ? `artist:${id}` : null, (signal) => source.artist(id, signal));
  if (!id) return <NotFound what="artist" />;
  return (
    <Loaded resource={view} skeleton={<ArtistSkeleton />}>
      {(data) => (data ? <ArtistPage view={data} /> : <NotFound what="artist" />)}
    </Loaded>
  );
}

function ArtistPage({ view }: { view: ArtistView }) {
  const { artist, top, albums, related } = view;
  const featured = albums.slice(0, 2);
  const rest = albums.slice(2);

  return (
    <div className="artist">
      <FitTitle text={artist.name} />
      {view.facts && <p className="artist-facts">{view.facts}</p>}
      <div className="actions">
        <button type="button" className="pill is-primary" onClick={view.primary.play}>
          <Icon name="play" size={18} />
          {view.primary.label}
        </button>
        <button type="button" className="pill" onClick={() => player.play({ kind: 'artistMix', id: artist.id, label: `${artist.name} mix` })}>
          <Icon name="flow" />
          Start a mix
        </button>
        <button type="button" className="pill" onClick={view.shuffle.play}>
          <Icon name="shuffle" />
          {view.shuffle.label}
        </button>
        <button type="button" className="pill is-icon" aria-label={`More options for ${artist.name}`}>
          <Icon name="more" />
        </button>
      </div>
      <div className="artist-cols">
        <div className="artist-top">
          <h2>{view.topTitle}</h2>
          {top.length === 0 && <Empty>No tracks to show for this artist.</Empty>}
          {top.map((track) => (
            <TrackRow key={track.id} trackId={track.id} coverSize={44} sub={albumOf(track).title}>
              {track.plays !== undefined && <span className="row-note">{plural(track.plays, 'play')}</span>}
            </TrackRow>
          ))}
          {related.length > 0 && (
            <div className="chip-row artist-near">
              <span className="chip is-label">Close to this</span>
              {related.map((other) => (
                <Link key={other.id} className="chip" to={`/artist/${other.id}`}>
                  {other.name}
                </Link>
              ))}
            </div>
          )}
        </div>
        <div>
          <h2>Albums</h2>
          {albums.length === 0 && <Empty>No albums to show.</Empty>}
          <div className="artist-albums">
            {featured.map((album) => (
              <Link key={album.id} to={`/album/${album.id}`} className="tile-link">
                <Cover id={album.cover} radius={16} />
                <b>{album.title}</b>
                {(album.year !== undefined || album.kept) && (
                  <small>
                    {album.year}
                    {album.kept ? ' · kept' : ''}
                  </small>
                )}
              </Link>
            ))}
          </div>
          {rest.length > 0 && (
            <div className="artist-albums is-small">
              {rest.map((album) => (
                <Link
                  key={album.id}
                  to={`/album/${album.id}`}
                  className="tile-link"
                  aria-label={album.year !== undefined ? `${album.title}, ${album.year}` : album.title}
                  title={album.title}
                >
                  <Cover id={album.cover} radius={10} />
                </Link>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
