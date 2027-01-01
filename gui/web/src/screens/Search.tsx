import { useEffect, useState } from 'react';
import { isMock } from '../api/config';
import { formatClock, plural } from '../data/format';
import type { SearchView } from '../data/source';
import { source, useResource } from '../data/useResource';
import type { Route } from '../router';
import { Link, navigate } from '../router';
import { MoreButton, Tabs, TrackRow, byline } from '../components/bits';
import { Cover } from '../components/Cover';
import { Icon } from '../components/Icon';
import { SearchSkeleton } from '../components/Skeleton';
import { ErrorState } from '../components/states';
import { player } from '../state/player';
import { podcastsFirst, topResult } from '../data/topResult';
import { EpisodeRow } from './Podcasts';

const scopes = [
  { id: 'all', label: 'Everything' },
  { id: 'tracks', label: 'Tracks' },
  { id: 'albums', label: 'Albums' },
  { id: 'artists', label: 'Artists' },
  { id: 'playlists', label: 'Playlists' },
  { id: 'podcasts', label: 'Podcasts' },
] as const;

type Scope = (typeof scopes)[number]['id'];

/** The engine is asked once typing pauses; the demo data answers on every key. */
const TYPING_PAUSE_MS = isMock ? 0 : 280;
/** How many episodes "Everything" lists; the Podcasts tab has them all. */
const EPISODES_IN_EVERYTHING = 4;
/** A query that stays this long counts as a search worth remembering. */
const REMEMBER_MS = 2500;

function useSettled(value: string, ms: number): string {
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    if (ms === 0) return;
    const timer = window.setTimeout(() => setSettled(value), ms);
    return () => window.clearTimeout(timer);
  }, [value, ms]);
  return ms === 0 ? value : settled;
}

export function Search({ route }: { route: Route }) {
  const [scope, setScope] = useState<Scope>('all');
  const typed = (route.query.get('q') ?? '').trim();
  const query = useSettled(typed, TYPING_PAUSE_MS);
  const empty = typed === '';
  const results = useResource(query && !empty ? `search:${query}` : null, (signal) => source.search(query, signal));

  useEffect(() => {
    if (results.status !== 'ready' || !query) return;
    const timer = window.setTimeout(() => source.rememberSearch(query), REMEMBER_MS);
    return () => window.clearTimeout(timer);
  }, [query, results.status]);

  const recent = source.recentSearches();

  return (
    <div className="search">
      {empty ? (
        <div className="search-empty">
          <h2>Search your music</h2>
          <p>
            Tracks, albums, artists, playlists and podcasts. Type in the field at the top<span className="search-key-hint">, or press / from anywhere</span>.
          </p>
          {recent.length > 0 && <h2 className="search-recent">Searched lately</h2>}
          <div className="chip-row">
            {recent.map((term) => (
              <button key={term} type="button" className="chip" onClick={() => navigate(`/search?q=${encodeURIComponent(term)}`, { replace: true })}>
                <Icon name="history" />
                {term}
              </button>
            ))}
          </div>
        </div>
      ) : (
        <>
          <div className="tabs-wrap">
            <Tabs label="Result type" tabs={scopes} value={scope} onChange={setScope} />
          </div>
          {results.status === 'error' ? (
            <ErrorState message={results.error ?? ''} onRetry={results.reload} />
          ) : results.status === 'loading' || !results.data ? (
            <SearchSkeleton />
          ) : (
            <Results found={results.data} scope={scope} query={query} />
          )}
        </>
      )}
    </div>
  );
}

function Results({ found, scope, query }: { found: SearchView; scope: Scope; query: string }) {
  const show = (s: Scope) => scope === 'all' || scope === s;
  const top = scope === 'all' ? topResult(found, query) : null;
  const topArtist = top?.kind === 'artist' ? top.artist : undefined;
  const topPodcast = top?.kind === 'podcast' ? top.podcast : undefined;
  // "Everything" usually leaves artists to the big card; when a show took it, they get a row of their own.
  const artistsRow = scope === 'artists' || (scope === 'all' && topPodcast !== undefined);
  const trackLimit = scope === 'all' ? 4 : undefined;
  // What the chosen tab would list.
  const visible =
    (show('tracks') ? found.tracks.length : 0) +
    (show('artists') ? found.artists.length : 0) +
    (show('albums') ? found.albums.length : 0) +
    (show('playlists') ? found.playlists.length : 0) +
    (show('podcasts') ? found.podcasts.length + found.episodes.length : 0);
  const nothing = Object.values(found).every((list) => list.length === 0);

  // A show that matches strongly is likely what was looked for: its section goes above albums and playlists.
  const podcastsUp = scope === 'all' && podcastsFirst(found.podcasts, query);
  const albumsAndPlaylists =
    (show('albums') || show('playlists')) && (show('albums') ? found.albums.length : 0) + (show('playlists') ? found.playlists.length : 0) > 0 && (
      <>
        <h2 className="search-section">{scope === 'albums' ? 'Albums' : scope === 'playlists' ? 'Playlists' : 'Albums and playlists'}</h2>
        <div className="tile-grid">
          {show('albums') &&
            found.albums.map((album) => (
              <Link key={album.id} to={`/album/${album.id}`} className="tile-link">
                <Cover id={album.cover} radius={14} />
                <b>{album.title}</b>
                <small>{album.year !== undefined ? `Album · ${album.year}` : ['Album', album.artistName].filter(Boolean).join(' · ')}</small>
              </Link>
            ))}
          {show('playlists') &&
            found.playlists.map((playlist) =>
              playlist.link ? (
                <Link key={playlist.id} to={playlist.link} className="tile-link">
                  <Cover id={playlist.cover} radius={14} />
                  <b>{playlist.title}</b>
                  <small>{playlist.note}</small>
                </Link>
              ) : (
                <button
                  key={playlist.id}
                  type="button"
                  className="tile-link"
                  onClick={() => player.play({ kind: 'playlist', id: playlist.id, label: playlist.title })}
                  aria-label={`Play ${playlist.title}`}
                >
                  <Cover id={playlist.cover} radius={14} />
                  <b>{playlist.title}</b>
                  <small>{playlist.note}</small>
                </button>
              ),
            )}
        </div>
      </>
    );
  // The show on the big card is not listed again.
  const podcastList = topPodcast ? found.podcasts.filter((podcast) => podcast !== topPodcast) : found.podcasts;
  const podcasts =
    show('podcasts') && podcastList.length > 0 && (
      <>
        <h2 className="search-section">Podcasts</h2>
        <div className="tile-grid">
          {/* "Everything" shows one row of shows; the Podcasts tab has them all. */}
          {podcastList.slice(0, scope === 'all' ? 6 : undefined).map((podcast) => (
            <Link key={podcast.id} to={podcast.link} className="tile-link">
              <Cover id={podcast.cover} radius={14} />
              <b>{podcast.title}</b>
              <small>{podcast.status}</small>
            </Link>
          ))}
        </div>
      </>
    );

  // Episodes come after the shows: a show is found by its name, an episode by what it is about.
  const episodes =
    show('podcasts') && found.episodes.length > 0 && (
      <>
        <h2 className="search-section">Episodes</h2>
        <div className="episodes">
          {found.episodes.slice(0, scope === 'all' ? EPISODES_IN_EVERYTHING : undefined).map((episode) => (
            <EpisodeRow key={episode.id} episode={episode} showLink />
          ))}
        </div>
      </>
    );

  return (
    <>
      {nothing ? (
        <p className="search-none">Nothing matches “{query}”.</p>
      ) : (
        visible === 0 && <p className="search-none">No {scope} match “{query}”.</p>
      )}
      <div className={`search-cols${top ? '' : ' is-single'}`}>
        {topPodcast && (
          <div className="top-result">
            {/* The title below is the link that is read out and tabbed to; the cover is the same link for the mouse. */}
            <Link to={topPodcast.link} tabIndex={-1} aria-hidden="true">
              <Cover id={topPodcast.cover} size={132} radius={18} />
            </Link>
            <Link to={topPodcast.link} className="top-result-name">
              {topPodcast.title}
            </Link>
            <small>Podcast{topPodcast.status !== 'Podcast' && ` · ${topPodcast.status}`}</small>
            <div className="actions">
              <Link to={topPodcast.link} className="pill is-primary">
                <Icon name="mic" size={18} />
                Episodes
              </Link>
            </div>
          </div>
        )}
        {topArtist && (
          <div className="top-result">
            <Link to={`/artist/${topArtist.id}`} aria-label={`Open artist ${topArtist.name}`}>
              <Cover id={topArtist.cover} size={132} radius="50%" />
            </Link>
            <Link to={`/artist/${topArtist.id}`} className="top-result-name">
              {topArtist.name}
            </Link>
            <small>
              Artist
              {topArtist.keptTracks !== undefined && ` · you kept ${plural(topArtist.keptTracks, 'track')}`}
            </small>
            <div className="actions">
              <button type="button" className="pill is-primary" onClick={() => player.play({ kind: 'artist', id: topArtist.id, label: topArtist.name })}>
                <Icon name="play" size={18} />
                Play
              </button>
              <button type="button" className="pill" onClick={() => player.play({ kind: 'artistMix', id: topArtist.id, label: `${topArtist.name} mix` })}>
                Start a mix
              </button>
            </div>
          </div>
        )}
        {show('tracks') && found.tracks.length > 0 && (
          <div className="search-tracks">
            <h2>Tracks</h2>
            {found.tracks.slice(0, trackLimit).map((track) => (
              <TrackRow key={track.id} trackId={track.id} coverSize={44} sub={byline(track)}>
                <span className="row-note">{formatClock(track.duration)}</span>
                <MoreButton label={track.title} />
              </TrackRow>
            ))}
          </div>
        )}
      </div>
      {artistsRow && found.artists.length > 0 && (
        <>
          <h2 className={scope === 'all' ? 'search-section' : undefined}>Artists</h2>
          <div className="tile-grid">
            {found.artists.slice(0, scope === 'all' ? 6 : undefined).map((artist) => (
              <Link key={artist.id} to={`/artist/${artist.id}`} className="tile-link">
                <Cover id={artist.cover} radius="50%" />
                <b>{artist.name}</b>
                <small>Artist</small>
              </Link>
            ))}
          </div>
        </>
      )}
      {podcastsUp && podcasts}
      {podcastsUp && episodes}
      {albumsAndPlaylists}
      {!podcastsUp && podcasts}
      {!podcastsUp && episodes}
    </>
  );
}
