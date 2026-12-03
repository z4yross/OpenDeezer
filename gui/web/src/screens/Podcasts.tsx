/** Podcasts: the shows the account follows, their newest episodes, the chart, and the page of one show. */
import { useState } from 'react';
import type { CSSProperties } from 'react';
import { plural } from '../data/format';
import type { PodcastShowView, PodcastsView } from '../data/source';
import type { PodcastEpisode, PodcastShow } from '../data/types';
import { errorText } from '../api/client';
import { source, useResource } from '../data/useResource';
import { useBreakpoint } from '../hooks';
import { Link } from '../router';
import { Cover } from '../components/Cover';
import { Icon } from '../components/Icon';
import { AlbumSkeleton, PodcastsSkeleton } from '../components/Skeleton';
import { Empty, Loaded } from '../components/states';
import { notify } from '../state/notice';
import { player, usePlayer } from '../state/player';
import { NotFound } from './Album';

/** Chart entries shown before "Show all". */
const POPULAR_SHOWN = 12;
/** A description longer than this is folded behind "More". */
const ABOUT_FOLD = 220;

export function Podcasts({ id }: { id?: string }) {
  return id ? <Show id={id} /> : <Overview />;
}

/* ---------- shared pieces ---------- */

function ShowTiles({ shows }: { shows: PodcastShow[] }) {
  return (
    <div className="tile-grid">
      {shows.map((show) => (
        <Link key={show.id} to={show.link} className="tile-link" aria-label={`${show.title}, ${show.status}`}>
          <Cover id={show.cover} radius={14} />
          <b>{show.title}</b>
          <small>{show.status}</small>
        </Link>
      ))}
    </div>
  );
}

/** One episode. The title plays it; with `showLink` the second line leads to its show. */
function EpisodeRow({ episode, showLink = false }: { episode: PodcastEpisode; showLink?: boolean }) {
  const mobile = useBreakpoint() === 'mobile';
  const isCurrent = usePlayer((s) => s.currentId === episode.id);
  const playing = usePlayer((s) => s.currentId === episode.id && s.playing);
  const start = () =>
    isCurrent ? player.toggle() : player.play({ kind: 'episode', id: episode.id, label: episode.showTitle || 'Podcast', durationMs: episode.durationMs });
  // The progress column is dropped on a phone; what it says moves into the second line.
  const facts = [episode.date, episode.length, mobile ? episode.progressLabel : undefined].filter(Boolean).join(' · ');
  return (
    <div className={`row${isCurrent ? ' is-current' : ''}`}>
      <Cover id={episode.cover} size={56} radius={12} />
      <div className="row-text">
        <button type="button" className="row-hit" aria-label={`${playing ? 'Pause' : 'Play'} ${episode.title}`} aria-current={isCurrent ? 'true' : undefined} onClick={start}>
          {episode.title}
        </button>
        <small>
          {showLink && episode.showTitle && (
            <>
              {episode.showId ? (
                <Link className="quiet-link episode-show" to={`/podcasts/${encodeURIComponent(episode.showId)}`}>
                  {episode.showTitle}
                </Link>
              ) : (
                episode.showTitle
              )}
              {facts && ' · '}
            </>
          )}
          {facts}
        </small>
      </div>
      <div className="episode-progress">
        {episode.progressLabel !== undefined && (
          <>
            {episode.progressLabel}
            <div className="bar" style={{ '--pct': `${(episode.progress ?? 0) * 100}%` } as CSSProperties} />
          </>
        )}
      </div>
      <button type="button" className="round-play" style={{ width: 40, height: 40 }} tabIndex={-1} aria-hidden="true" onClick={start}>
        <Icon name={playing ? 'pause' : 'play'} size={20} />
      </button>
    </div>
  );
}

/* ---------- the Podcasts screen ---------- */

function Overview() {
  const podcasts = useResource('podcasts', (signal) => source.podcasts(signal));
  return (
    <div className="podcasts">
      <Loaded resource={podcasts} skeleton={<PodcastsSkeleton />}>
        {(view) => <OverviewLists view={view} />}
      </Loaded>
    </div>
  );
}

function OverviewLists({ view }: { view: PodcastsView }) {
  const [allPopular, setAllPopular] = useState(false);
  const { followed, latest, popular } = view;
  const popularShown = popular ? (allPopular ? popular : popular.slice(0, POPULAR_SHOWN)) : [];
  return (
    <>
      <section aria-labelledby="podcasts-yours">
        <h2 id="podcasts-yours">Your podcasts</h2>
        {followed === null ? (
          <p className="search-none">The shows you follow could not be loaded right now.</p>
        ) : followed.length === 0 ? (
          <Empty>You follow no shows yet. Open one from Popular below, or find one with the search field, and press Follow.</Empty>
        ) : (
          <ShowTiles shows={followed} />
        )}
      </section>

      {/* With nothing followed there are no episodes to wait for, and the line above already says why. */}
      {(followed === null || followed.length > 0 || (latest?.length ?? 0) > 0) && (
        <section aria-labelledby="podcasts-latest">
          <h2 id="podcasts-latest">Latest episodes</h2>
          {latest === null ? (
            <p className="search-none">The latest episodes could not be loaded right now.</p>
          ) : latest.length === 0 ? (
            <p className="search-none">No new episodes from the shows you follow.</p>
          ) : (
            <div className="episodes">
              {latest.map((episode) => (
                <EpisodeRow key={episode.id} episode={episode} showLink />
              ))}
            </div>
          )}
        </section>
      )}

      <section aria-labelledby="podcasts-popular">
        <div className="section-line">
          <h2 id="podcasts-popular">Popular</h2>
          {popular && popular.length > POPULAR_SHOWN && (
            <button type="button" className="text-btn" aria-expanded={allPopular} onClick={() => setAllPopular(!allPopular)}>
              {allPopular ? 'Show fewer' : `Show all ${popular.length}`}
            </button>
          )}
        </div>
        {popular === null ? (
          <p className="search-none">The podcast chart could not be loaded right now.</p>
        ) : popular.length === 0 ? (
          <p className="search-none">The podcast chart is empty right now.</p>
        ) : (
          <ShowTiles shows={popularShown} />
        )}
      </section>
    </>
  );
}

/* ---------- one show ---------- */

/**
 * What was pressed on a show page, kept past the page itself: the copy of the
 * page shown while it loads again was fetched before the press.
 */
const followPressed = new Map<string, boolean>();

function Show({ id }: { id: string }) {
  const show = useResource(`podcast:${id}`, (signal) => source.podcastShow(id, signal));
  return (
    <Loaded resource={show} skeleton={<AlbumSkeleton kind="podcast" rows={6} />}>
      {(view) => (view ? <ShowPage view={view} /> : <NotFound what="podcast" />)}
    </Loaded>
  );
}

function ShowPage({ view }: { view: PodcastShowView }) {
  const mobile = useBreakpoint() === 'mobile';
  const { show, episodes } = view;
  const [pressed, setPressed] = useState(() => followPressed.get(show.id));
  const [busy, setBusy] = useState(false);
  const [open, setOpen] = useState(false);
  const followed = pressed ?? view.followed;
  const latest = episodes[0];
  const about = show.description?.trim() ?? '';
  const long = about.length > ABOUT_FOLD;

  const setFollowed = (next: boolean) => {
    setBusy(true);
    source.setPodcastFollowed(show.id, next).then(
      () => {
        followPressed.set(show.id, next);
        setPressed(next);
        setBusy(false);
      },
      (error: unknown) => {
        setBusy(false);
        notify(`${next ? 'Following' : 'Unfollowing'} ${show.title} did not work. ${errorText(error)}`);
      },
    );
  };

  const actions = (
    <div className="actions">
      <button
        type="button"
        className="pill is-primary"
        disabled={!latest}
        onClick={() => latest && player.play({ kind: 'episode', id: latest.id, label: show.title, durationMs: latest.durationMs })}
      >
        <Icon name="play" size={18} />
        Play latest
      </button>
      {followed !== undefined && (
        <button type="button" className="pill" aria-pressed={followed} disabled={busy} onClick={() => setFollowed(!followed)}>
          <Icon name={followed ? 'check' : 'plus'} />
          {followed ? 'Following' : 'Follow'}
        </button>
      )}
    </div>
  );

  const description = about !== '' && (
    <div className="podcast-about">
      <p className={long && !open ? 'is-folded' : undefined}>{about}</p>
      {long && (
        <button type="button" className="text-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? 'Less' : 'More'}
        </button>
      )}
    </div>
  );

  return (
    <div className="album podcast-show">
      <div className="album-head">
        <Cover id={show.cover} radius={mobile ? 16 : 22} />
        <div>
          <h1>{show.title}</h1>
          <div className="album-meta">{['Podcast', episodes.length > 0 ? plural(episodes.length, 'episode') : ''].filter(Boolean).join(' · ')}</div>
          {!mobile && actions}
          {!mobile && description}
        </div>
      </div>
      {mobile && actions}
      {mobile && description}
      {episodes.length === 0 ? (
        <Empty>No episodes are available for this show right now.</Empty>
      ) : (
        <div className="episodes">
          {episodes.map((episode) => (
            <EpisodeRow key={episode.id} episode={episode} />
          ))}
        </div>
      )}
    </div>
  );
}
