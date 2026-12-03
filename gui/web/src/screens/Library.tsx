/** Kept, Charts, Podcasts, History, Downloads, Lyrics and the mobile More list. */
import { useState } from 'react';
import type { CSSProperties } from 'react';
import { isMock } from '../api/config';
import { getTrack } from '../data/catalog';
import { formatClock } from '../data/format';
import type { KeptTabInfo, KeptView } from '../data/source';
import type { DownloadItem, HistoryOutcome } from '../data/types';
import { source, useResource } from '../data/useResource';
import { Link, goBack, navigate } from '../router';
import { AlbumLink, KeepToggle, MoreButton, RoundPlay, Tabs, TrackRow, byline } from '../components/bits';
import { Cover } from '../components/Cover';
import { Icon } from '../components/Icon';
import type { IconName } from '../components/Icon';
import { LyricsView, lyricsBadge, useLyrics } from '../components/panels';
import { Empty, Loaded } from '../components/states';
import { useSessionDownloads } from '../state/downloads';
import { player, useCurrentTrack, usePlayer } from '../state/player';

/* ---------- Kept ---------- */

/** Rows drawn at once in the liked list. "Play all" still plays the whole list. */
const LIKED_SHOWN = 400;

export function Kept({ tab }: { tab?: string }) {
  const kept = useResource('kept', (signal) => source.kept(signal));
  return (
    <div className="kept">
      <Loaded resource={kept} label="Loading what you kept" rows={8}>
        {(view) => <KeptTabs view={view} tab={tab} />}
      </Loaded>
    </div>
  );
}

function KeptTabs({ view, tab }: { view: KeptView; tab?: string }) {
  const active: KeptTabInfo['id'] = view.tabs.some((t) => t.id === tab) ? (tab as KeptTabInfo['id']) : view.defaultTab;
  const keptSet = usePlayer((s) => s.kept);
  // The demo list follows the hearts on screen; the engine sends the list itself.
  const likedIds = view.liked ? view.liked.map((t) => t.id) : [...keptSet];
  const shown = likedIds.slice(0, LIKED_SHOWN);

  return (
    <>
      <div className="tabs-wrap is-wide">
        <Tabs label="Kept" stretch tabs={view.tabs} value={active} onChange={(id) => navigate(`/kept/${id}`)} />
      </div>
      {active === 'albums' && view.albums && (
        <>
          <div className="sub-line">
            <span>{view.albums.line}</span>
            {view.sortLine && <span>{view.sortLine}</span>}
          </div>
          <div className="kept-grid">
            {view.albums.items.map((album) => (
              <Link key={album.id} to={`/album/${album.id}`} className="tile-link">
                <Cover id={album.cover} radius={16} />
                <b>{album.title}</b>
                <small>{[album.artistName, album.year].filter(Boolean).join(' · ')}</small>
              </Link>
            ))}
          </div>
        </>
      )}
      {active === 'liked' && (
        <>
          <div className="sub-line">
            <span>
              {view.likedLine}
              {likedIds.length > shown.length ? ` · showing the latest ${shown.length}` : ''}
            </span>
            {likedIds.length > 0 && (
              <button type="button" className="text-btn" onClick={() => player.playQueue(likedIds, 0, 'Liked songs')}>
                Play all
              </button>
            )}
          </div>
          {likedIds.length === 0 ? (
            <Empty>Nothing kept yet. Press the heart on a track and it lands here.</Empty>
          ) : (
            <div className="liked-list">
              {shown.map((id, i) => (
                <TrackRow
                  key={id}
                  trackId={id}
                  coverSize={44}
                  sub={byline(getTrack(id))}
                  // With the engine, a liked song starts the liked list from there. The demo slots the track in.
                  onPlay={view.liked ? () => player.playQueue(likedIds, i, 'Liked songs') : undefined}
                >
                  <span className="row-note">{formatClock(getTrack(id).duration)}</span>
                  <KeepToggle track={getTrack(id)} />
                </TrackRow>
              ))}
            </div>
          )}
        </>
      )}
      {active === 'playlists' && (
        <>
          <div className="sub-line">
            <span>{view.playlistsLine}</span>
            {view.sortLine && <span>{view.sortLine}</span>}
          </div>
          {view.playlists.length === 0 ? (
            <Empty>No playlists in this account yet.</Empty>
          ) : (
            <div className="kept-grid">
              {view.playlists.map((playlist) =>
                playlist.link ? (
                  <Link key={playlist.id} to={playlist.link} className="tile-link">
                    <Cover id={playlist.cover} radius={16} />
                    <b>{playlist.title}</b>
                    <small>{playlist.trackCount} tracks</small>
                  </Link>
                ) : (
                  <button
                    key={playlist.id}
                    type="button"
                    className="tile-link"
                    aria-label={`Play ${playlist.title}`}
                    onClick={() => player.play({ kind: 'playlist', id: playlist.id, label: playlist.title })}
                  >
                    <Cover id={playlist.cover} radius={16} />
                    <b>{playlist.title}</b>
                    <small>{playlist.trackCount} tracks</small>
                  </button>
                ),
              )}
            </div>
          )}
        </>
      )}
      {active === 'artists' && view.artists && (
        <>
          <div className="sub-line">
            <span>{view.artists.line}</span>
            <span>{view.artists.sortLine}</span>
          </div>
          <div className="kept-grid">
            {view.artists.items.map((artist) => (
              <Link key={artist.id} to={`/artist/${artist.id}`} className="tile-link">
                <Cover id={artist.cover} radius="50%" />
                <b>{artist.name}</b>
                {artist.keptTracks !== undefined && <small>You kept {artist.keptTracks}</small>}
              </Link>
            ))}
          </div>
        </>
      )}
      {active === 'podcasts' && view.podcasts && (
        <>
          <div className="sub-line">
            <span>{view.podcasts.line}</span>
            <Link className="text-btn" to="/podcasts">
              All podcasts
            </Link>
          </div>
          <div className="kept-grid">
            {view.podcasts.items.map((show) => (
              <Link key={show.id} to={show.link} className="tile-link">
                <Cover id={show.cover} radius={16} />
                <b>{show.title}</b>
                <small>{show.status}</small>
              </Link>
            ))}
          </div>
        </>
      )}
      {active === 'downloads' && (
        <>
          <div className="sub-line">
            <span>{view.downloadsLine}</span>
            <Link className="text-btn" to="/downloads">
              Manage downloads
            </Link>
          </div>
          <DownloadList />
        </>
      )}
    </>
  );
}

/* ---------- Charts ---------- */

export function Charts() {
  const [tab, setTab] = useState('');
  const charts = useResource(`charts:${tab}`, (signal) => source.charts(tab, signal));
  return (
    <div className="charts">
      <Loaded resource={charts} label="Loading charts" rows={8}>
        {(view) => {
          const active = view.tabs.includes(tab) ? tab : view.tabs[0];
          const ids = view.entries.map((entry) => entry.trackId);
          return (
            <>
              {/* One chart (the engine has only the global one) needs no tabs. */}
              {view.tabs.length > 1 && (
                <div className="tabs-wrap">
                  <Tabs label="Chart" tabs={view.tabs.map((label) => ({ id: label, label }))} value={active} onChange={setTab} />
                </div>
              )}
              <div className="sub-line">
                <span>{view.line}</span>
                {ids.length > 0 && (
                  <span className="sub-actions">
                    <button type="button" className="text-btn" onClick={() => player.playQueue(ids, 0, `${active} chart`)}>
                      Play all
                    </button>
                    {view.canMix && (
                      <button type="button" className="text-btn" onClick={() => player.playQueue([...ids].reverse(), 0, `${active} mix`)}>
                        Start a mix from this
                      </button>
                    )}
                  </span>
                )}
              </div>
              {view.entries.length === 0 ? (
                <Empty>The chart is empty right now.</Empty>
              ) : (
                <div className="chart-list" style={{ '--rows': Math.ceil(view.entries.length / 2) } as CSSProperties}>
                  {view.entries.map((entry, i) => (
                    <TrackRow
                      key={entry.rank}
                      trackId={entry.trackId}
                      coverSize={44}
                      lead={<span className="chart-rank">{entry.rank}</span>}
                      onPlay={isMock ? undefined : () => player.playQueue(ids, i, `${active} chart`)}
                    >
                      <span className={`row-note${entry.note === 'new to you' ? ' is-new' : ''}`}>{entry.note}</span>
                      <MoreButton label={getTrack(entry.trackId).title} />
                    </TrackRow>
                  ))}
                </div>
              )}
            </>
          );
        }}
      </Loaded>
    </div>
  );
}

/* ---------- Podcasts ---------- */

export function Podcasts({ id }: { id?: string }) {
  const podcasts = useResource(`podcasts:${id ?? ''}`, (signal) => source.podcasts(id, signal));
  return (
    <div className="podcasts">
      <Loaded resource={podcasts} label="Loading podcasts" rows={6}>
        {(view) => (
          <>
            {view.shows.length === 0 && view.episodes.length === 0 && <Empty title="Podcasts">{view.emptyText}</Empty>}
            {view.shows.length > 0 && (
              <>
                <h2>{view.showsTitle}</h2>
                <div className="tile-grid">
                  {view.shows.map((show) => (
                    <Link key={show.id} to={show.link} className="tile-link" aria-label={`${show.title}, ${show.status}`}>
                      <Cover id={show.cover} radius={14} />
                      <b>{show.title}</b>
                      <small>{show.status}</small>
                    </Link>
                  ))}
                </div>
              </>
            )}
            {view.episodes.length > 0 && (
              <>
                <h2>{view.episodesTitle}</h2>
                <div className="episodes">
                  {view.episodes.map((episode) => (
                    <div className="row" key={episode.id}>
                      <Cover id={episode.cover} size={56} radius={12} />
                      <div className="row-text">
                        <b>{episode.title}</b>
                        <small>{[episode.showTitle, episode.length].filter(Boolean).join(' · ')}</small>
                      </div>
                      {/* The engine keeps no resume position, so there is no progress to show there. */}
                      {episode.progressLabel !== undefined && (
                        <div className="episode-progress">
                          {episode.progressLabel}
                          <div className="bar" style={{ '--pct': `${(episode.progress ?? 0) * 100}%` } as CSSProperties} />
                        </div>
                      )}
                      <RoundPlay
                        label={`Play ${episode.title}`}
                        onClick={() => player.play({ kind: 'episode', id: episode.id, label: episode.showTitle, durationMs: episode.durationMs })}
                      />
                    </div>
                  ))}
                </div>
              </>
            )}
          </>
        )}
      </Loaded>
    </div>
  );
}

/* ---------- History ---------- */

type HistoryFilter = 'all' | 'kept' | 'skipped' | 'new';

export function History() {
  const [filter, setFilter] = useState<HistoryFilter>('all');
  const history = useResource('history', (signal) => source.history(signal));
  return (
    <div className="history">
      <Loaded resource={history} label="Loading history" rows={8}>
        {(view) => {
          const keep = (outcome: HistoryOutcome) => filter === 'all' || outcome === filter;
          const days = view.days
            .map((day) => ({ ...day, entries: day.entries.filter((e) => keep(e.outcome)) }))
            .filter((day) => day.entries.length > 0);
          return (
            <>
              <div className="tabs-wrap">
                <Tabs label="Filter history" tabs={view.filters} value={filter} onChange={setFilter} />
              </div>
              {days.length === 0 && <p className="search-none">Nothing here yet.</p>}
              {days.map((day) => (
                <section key={day.label} aria-label={day.label}>
                  <div className="day-line">
                    <h2>{day.label}</h2>
                    <span>
                      {day.summary}
                      {day.canReplay && (
                        <>
                          {' · '}
                          <button
                            type="button"
                            className="text-btn"
                            onClick={() => player.playQueue([...new Set(day.entries.map((e) => e.trackId).reverse())], 0, `${day.label}'s session`)}
                          >
                            Play this session again
                          </button>
                        </>
                      )}
                    </span>
                  </div>
                  {day.entries.map((entry) => (
                    <TrackRow key={entry.key} trackId={entry.trackId} lead={<span className="row-note row-time">{entry.time}</span>}>
                      {entry.source && <span className="row-note history-source">{entry.source}</span>}
                      <span className="row-note history-outcome">{entry.outcome}</span>
                      <MoreButton label={getTrack(entry.trackId).title} />
                    </TrackRow>
                  ))}
                </section>
              ))}
            </>
          );
        }}
      </Loaded>
    </div>
  );
}

/* ---------- Downloads ---------- */

function DownloadRows({ items }: { items: DownloadItem[] }) {
  return (
    <div className="download-list">
      {items.map((item) => (
        <div className="row" key={item.id}>
          {item.cover !== null ? (
            <Cover id={item.cover} size={52} radius={11} />
          ) : (
            <span className="liked-cover">
              <Icon name="heart" />
            </span>
          )}
          <div className="row-text">
            {item.link ? (
              <Link className="row-hit" to={item.link}>
                {item.title}
              </Link>
            ) : (
              <b>{item.title}</b>
            )}
            <small>{item.detail}</small>
          </div>
          <span className="row-note">{item.state}</span>
          {item.size !== undefined && <span className="row-note download-size">{item.size}</span>}
          <MoreButton label={item.title} />
        </div>
      ))}
    </div>
  );
}

/** The demo's list, or what was downloaded from this window when the engine is behind it. */
function DownloadList({ items }: { items?: DownloadItem[] }) {
  const session = useSessionDownloads();
  const downloads = useResource(items ? null : 'downloads', (signal) => source.downloads(signal));
  const list = items ?? downloads.data?.items ?? session;
  if (list.length === 0) {
    return (
      <Empty>
        Nothing downloaded from this window yet. Use the download button on an album, a playlist or the playing track. Files
        from earlier sessions are in the download folder; the engine cannot list them.
      </Empty>
    );
  }
  return <DownloadRows items={list} />;
}

export function Downloads() {
  const downloads = useResource('downloads', (signal) => source.downloads(signal));
  return (
    <div className="downloads">
      <Loaded resource={downloads} label="Loading downloads" rows={5}>
        {(view) => (
          <>
            {view.usage && (
              <div className="usage">
                <b>{view.usage.used}</b>
                <span>{view.usage.detail}</span>
                <div className="bar" style={{ '--pct': `${view.usage.fraction * 100}%` } as CSSProperties} />
              </div>
            )}
            <DownloadList items={view.items} />
            <div className="chip-row downloads-foot">
              {view.chips.map((chip) => (
                <span className="chip" key={chip}>
                  {chip}
                </span>
              ))}
            </div>
          </>
        )}
      </Loaded>
    </div>
  );
}

/* ---------- Lyrics ---------- */

export function Lyrics() {
  const track = useCurrentTrack();
  const lyrics = useLyrics();
  return (
    <div className="lyrics-screen">
      <div className="lyrics-head">
        <AlbumLink track={track} labelled>
          <Cover id={track.cover} size={64} radius={12} />
        </AlbumLink>
        <div>
          <h1>{track.title}</h1>
          <span>{byline(track)}</span>
        </div>
        <div className="actions">
          <span className="pill is-static">{lyricsBadge(lyrics, lyrics.status === 'loading' && track.id ? 'Loading' : 'No lyrics')}</span>
          <button type="button" className="pill is-icon" aria-label="Lyrics options">
            <Icon name="more" />
          </button>
          {/* Lyrics is not in the dock: the way out is spelled out here as well as in the top bar. */}
          <button type="button" className="pill is-icon" aria-label="Close lyrics" title="Close lyrics (Esc)" onClick={() => goBack('/')}>
            <Icon name="close" />
          </button>
        </div>
      </div>
      <LyricsView className="lyrics-big" />
    </div>
  );
}

/* ---------- More (mobile) ---------- */

const moreLinks: { to: string; label: string; icon: IconName; note: string }[] = [
  { to: '/charts', label: 'Charts', icon: 'chart', note: 'What you already know is marked' },
  { to: '/podcasts', label: 'Podcasts', icon: 'mic', note: isMock ? 'Shows you follow' : 'Shows and episodes' },
  { to: '/history', label: 'History', icon: 'history', note: 'Everything you played' },
  { to: '/downloads', label: 'Downloads', icon: 'download', note: isMock ? '14.6 GB' : 'Music on this computer' },
  { to: '/lyrics', label: 'Lyrics', icon: 'queue', note: 'For the playing track' },
  { to: '/party', label: 'Phone & party', icon: 'party', note: 'Your phone as a remote, friends adding songs' },
  { to: '/settings', label: 'Settings', icon: 'eq', note: 'Sound, downloads, account' },
];

export function More() {
  return (
    <div className="more">
      <h1>More</h1>
      {moreLinks.map((item) => (
        <Link key={item.to} to={item.to} className="more-link">
          <span className="more-icon">
            <Icon name={item.icon} />
          </span>
          <span>
            <b>{item.label}</b>
            <small>{item.note}</small>
          </span>
          <Icon name="chevron" />
        </Link>
      ))}
    </div>
  );
}
