/** Podcasts: the shows the account follows, their newest episodes, the chart, and the page of one show. */
import { useId, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import type { CSSProperties } from 'react';
import { episodeProgress, plural } from '../data/format';
import { nextUp, nextUpAction, nextUpNote } from '../data/nextUp';
import { showState } from '../data/showState';
import type { ShowState } from '../data/showState';
import type { NextUpState } from '../data/nextUp';
import type { PodcastShowView, PodcastsView } from '../data/source';
import type { PodcastEpisode, PodcastShow } from '../data/types';
import { errorText } from '../api/client';
import { source, useResource } from '../data/useResource';
import { useBreakpoint } from '../hooks';
import { Link } from '../router';
import { Cover } from '../components/Cover';
import { Icon } from '../components/Icon';
import { useDismiss } from '../components/NotForMe';
import { AlbumSkeleton, PodcastsSkeleton } from '../components/Skeleton';
import { Empty, Loaded } from '../components/states';
import { notify } from '../state/notice';
import { player, usePlayer } from '../state/player';
import { useIsDevice } from '../state/session';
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

/**
 * Episodes marked played or unplayed from a row's menu, and when. Kept past
 * the page: the copy shown while a list loads again was fetched before the
 * press, and the same episode can be on two lists. A mark only speaks for
 * copies loaded before it; a copy loaded since carries the engine's own
 * record, which has the mark and anything heard after it. An account change
 * reloads the page (state/session.ts), which empties this.
 */
const markedPlayed = new Map<string, { played: boolean; at: number }>();
const markListeners = new Set<() => void>();
let markVersion = 0;

function setMarked(id: string, played: boolean): void {
  markedPlayed.set(id, { played, at: Date.now() });
  markVersion++;
  markListeners.forEach((listener) => listener());
}

const subscribeMarks = (listener: () => void) => {
  markListeners.add(listener);
  return () => {
    markListeners.delete(listener);
  };
};

/** The mark set by hand that is newer than this copy of the episode, if any. */
function markedOf(episode: PodcastEpisode): boolean | undefined {
  const mark = markedPlayed.get(episode.id);
  return mark && (episode.loadedAt ?? 0) <= mark.at ? mark.played : undefined;
}

function useMarked(episode: PodcastEpisode): boolean | undefined {
  useSyncExternalStore(subscribeMarks, () => markVersion);
  return markedOf(episode);
}

/** The episodes with the marks set by hand since they were loaded: what next-up reads. */
function useWithMarks(episodes: PodcastEpisode[]): PodcastEpisode[] {
  const version = useSyncExternalStore(subscribeMarks, () => markVersion);
  return useMemo(
    () =>
      episodes.map((episode) => {
        const marked = markedOf(episode);
        return marked === undefined ? episode : { ...episode, played: marked, progress: marked ? 1 : 0 };
      }),
    [episodes, version],
  );
}

/** Starts an episode, or pauses and resumes it when it is the one loaded. */
function playEpisode(episode: PodcastEpisode, label: string): void {
  if (player.getState().currentId === episode.id) player.toggle();
  else player.play({ kind: 'episode', id: episode.id, label, durationMs: episode.durationMs });
}

/** What the row says about where the listener is: "Played", "31 min left", or nothing. */
function useEpisodeProgress(episode: PodcastEpisode): { label: string; fraction: number; played: boolean } | null {
  const marked = useMarked(episode);
  // While it plays, the row follows the player, a minute at a time.
  const liveMinute = usePlayer((s) => (s.currentId === episode.id && s.position > 0 ? Math.floor(s.position / 60) : -1));
  const played = marked ?? episode.played ?? false;
  const durationMs = episode.durationMs ?? 0;
  if (played) return { label: 'Played', fraction: 1, played: true };
  if (liveMinute >= 0 && durationMs > 0) {
    // At least a millisecond in: in its first minute the episode is started, not untouched.
    const live = episodeProgress(durationMs, Math.max(1, liveMinute * 60_000), false);
    if (live) return { ...live, played: live.fraction === 1 };
  }
  // Marked unplayed: back at the start, whatever was known before.
  if (marked === false || episode.progressLabel === undefined) return null;
  return { label: episode.progressLabel, fraction: episode.progress ?? 0, played: false };
}

/** The row's "more" button: mark the episode played or unplayed. The computer's alone: a joined device has none. */
function EpisodeMenu({ episode, played }: { episode: PodcastEpisode; played: boolean }) {
  return useIsDevice() ? null : <EpisodeMenuControl episode={episode} played={played} />;
}

function EpisodeMenuControl({ episode, played }: { episode: PodcastEpisode; played: boolean }) {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const close = useRef(() => setOpen(false)).current;
  useDismiss(open, close, [root]);
  const label = `More options for ${episode.title}`;
  const mark = (next: boolean) => {
    setOpen(false);
    setBusy(true);
    source.setEpisodePlayed(episode.id, next).then(
      () => {
        setBusy(false);
        setMarked(episode.id, next);
      },
      (error: unknown) => {
        setBusy(false);
        notify(`Marking ${episode.title} as ${next ? 'played' : 'unplayed'} did not work. ${errorText(error)}`);
      },
    );
  };
  return (
    <div className="chip-pop episode-menu" ref={root}>
      <button
        type="button"
        className="icon-btn"
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        disabled={busy}
        onClick={() => setOpen((v) => !v)}
      >
        <Icon name="more" />
      </button>
      {open && (
        <div className="sheet chip-menu" id={menuId} role="menu" aria-label={label}>
          <button type="button" role="menuitem" onClick={() => mark(!played)}>
            <b>{played ? 'Mark as unplayed' : 'Mark as played'}</b>
            <small>{played ? 'It starts over from the beginning' : 'Shows it as heard to the end'}</small>
          </button>
        </div>
      )}
    </div>
  );
}

/**
 * One episode. The title plays it; with `showLink` the second line leads to
 * its show. With `next` it is a followed show's next-up: the second line says
 * why it is the one, and the play button names what it does.
 */
export function EpisodeRow({ episode, showLink = false, next }: { episode: PodcastEpisode; showLink?: boolean; next?: NextUpState }) {
  const mobile = useBreakpoint() === 'mobile';
  const isCurrent = usePlayer((s) => s.currentId === episode.id);
  const playing = usePlayer((s) => s.currentId === episode.id && s.playing);
  const at = useEpisodeProgress(episode);
  const played = at?.played ?? false;
  const start = () => playEpisode(episode, episode.showTitle || 'Podcast');
  // The progress column is dropped on a phone; what it says moves into the second line.
  const facts = [next && nextUpNote(next), episode.date, episode.length].filter(Boolean).join(' · ');
  const status = at && (
    <span className={`episode-status${played ? ' is-played' : ''}`}>
      {played && <Icon name="check" size={14} />}
      {at.label}
    </span>
  );
  return (
    <div className={`row${isCurrent ? ' is-current' : ''}${played ? ' is-played' : ''}`}>
      <Cover id={episode.cover} size={56} radius={12} />
      <div className="row-text">
        <button
          type="button"
          className="row-hit"
          aria-label={`${playing ? 'Pause' : next ? nextUpAction(next) : 'Play'} ${episode.title}${at ? `, ${at.label}` : ''}`}
          aria-current={isCurrent ? 'true' : undefined}
          onClick={start}
        >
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
        {mobile && at && (
          <div className="episode-line">
            {status}
            {!played && <div className="bar" style={{ '--pct': `${at.fraction * 100}%` } as CSSProperties} />}
          </div>
        )}
      </div>
      <div className="episode-progress">
        {status}
        {at && !played && <div className="bar" style={{ '--pct': `${at.fraction * 100}%` } as CSSProperties} />}
      </div>
      <EpisodeMenu episode={episode} played={played} />
      {next && !mobile ? (
        <button type="button" className="pill is-primary next-up-play" tabIndex={-1} aria-hidden="true" onClick={start}>
          <Icon name={playing ? 'pause' : 'play'} size={18} />
          {playing ? 'Pause' : nextUpAction(next)}
        </button>
      ) : (
        <button type="button" className="round-play" style={{ width: 40, height: 40 }} tabIndex={-1} aria-hidden="true" onClick={start}>
          <Icon name={playing ? 'pause' : 'play'} size={20} />
        </button>
      )}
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

/**
 * The followed shows, each with the episode to go on with: the one left half
 * heard, the next after the last one heard, the newest when nothing was heard,
 * or the newest again while a new one is awaited. Until that is known (or when
 * it cannot be), the shows are tiles; a show without a next-up stays a tile.
 */
function FollowedShows({ shows }: { shows: PodcastShow[] }) {
  const next = useResource('podcasts:next-up', (signal) => source.podcastNextUp(signal));
  const list = next.status === 'ready' ? next.data : null;
  if (!list || list.length === 0) return <ShowTiles shows={shows} />;
  const byShow = new Map(list.map((n) => [n.showId, n]));
  const without = shows.filter((show) => !byShow.has(show.id));
  return (
    <>
      <div className="episodes next-up">
        {shows.map((show) => {
          const n = byShow.get(show.id);
          return n && <EpisodeRow key={show.id} episode={{ ...n.episode, showTitle: show.title, showId: show.id }} showLink next={n.state} />;
        })}
      </div>
      {without.length > 0 && <ShowTiles shows={without} />}
    </>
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
          <FollowedShows shows={followed} />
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
  // The primary action goes on with the show (data/nextUp.ts), not always its newest episode.
  const pick = nextUp(useWithMarks(episodes));
  const nextId = useId();
  const nextPlaying = usePlayer((s) => pick !== null && s.currentId === pick.episode.id && s.playing);
  const about = show.description?.trim() ?? '';
  const long = about.length > ABOUT_FOLD;
  const state = showState(view);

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
        disabled={!pick}
        aria-describedby={pick ? nextId : undefined}
        onClick={() => pick && playEpisode(pick.episode, show.title)}
      >
        <Icon name={nextPlaying ? 'pause' : 'play'} size={18} />
        {nextPlaying ? 'Pause' : pick ? nextUpAction(pick.state) : 'Play latest'}
      </button>
      {followed !== undefined && (
        <button type="button" className="pill" aria-pressed={followed} disabled={busy} onClick={() => setFollowed(!followed)}>
          <Icon name={followed ? 'check' : 'plus'} />
          {followed ? 'Following' : 'Follow'}
        </button>
      )}
    </div>
  );
  // Which episode the primary button starts, and why that one.
  const note = pick && (
    <p className="next-up-note" id={nextId}>
      {nextUpNote(pick.state)}
      {pick.state !== 'waiting' && (
        <>
          : <b>{pick.episode.title}</b>
        </>
      )}
    </p>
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
          <div className="album-meta">
            {['Podcast', state.kind === 'unavailable' ? 'No longer on Deezer' : episodes.length > 0 ? plural(episodes.length, 'episode') : '']
              .filter(Boolean)
              .join(' · ')}
          </div>
          {!mobile && actions}
          {!mobile && note}
          {!mobile && description}
        </div>
      </div>
      {mobile && actions}
      {mobile && note}
      {mobile && description}
      {state.kind !== 'episodes' ? (
        <ShowNotice state={state} />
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

/**
 * In place of the episode list when there is none: why, and for a show Deezer
 * has disabled, the show that likely replaced it on a new feed. Following that
 * one is left to the listener; the old show is not unfollowed.
 */
function ShowNotice({ state }: { state: Exclude<ShowState, { kind: 'episodes' }> }) {
  const replacement = state.kind === 'unavailable' ? state.replacement : undefined;
  const [followed, setFollowed] = useState(() => (replacement ? followPressed.get(replacement.id) : undefined));
  const [busy, setBusy] = useState(false);

  const follow = () => {
    if (!replacement) return;
    setBusy(true);
    source.setPodcastFollowed(replacement.id, true).then(
      () => {
        followPressed.set(replacement.id, true);
        setFollowed(true);
        setBusy(false);
      },
      (error: unknown) => {
        setBusy(false);
        notify(`Following ${replacement.title} did not work. ${errorText(error)}`);
      },
    );
  };

  return (
    <div className="state state-empty show-notice">
      <h2>{state.title}</h2>
      <p>{state.text}</p>
      {replacement && (
        <div className="actions">
          <Link to={replacement.link} className="pill is-primary">
            Open the new feed
          </Link>
          {(replacement.canFollow || followed) && (
            <button type="button" className="pill" aria-pressed={followed === true} disabled={busy || followed === true} onClick={follow}>
              <Icon name={followed ? 'check' : 'plus'} />
              {followed ? 'Following the new feed' : 'Follow the new feed'}
            </button>
          )}
        </div>
      )}
    </div>
  );
}
