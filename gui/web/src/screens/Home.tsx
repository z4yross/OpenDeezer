import type { HomeView } from '../data/source';
import { source, useResource } from '../data/useResource';
import { useBreakpoint } from '../hooks';
import { Link } from '../router';
import { RoundPlay, TrackRow } from '../components/bits';
import { Cover } from '../components/Cover';
import { startStation } from '../components/shell';
import { HomeSkeleton } from '../components/Skeleton';
import { Empty, Loaded } from '../components/states';
import { usePlayer } from '../state/player';

function KeepGoing({ cards, mobile }: { cards: HomeView['keepGoing']; mobile: boolean }) {
  return (
    <div className="keep-going">
      {cards.map((card) => {
        const name = card.link ? (
          <Link className="quiet-link" to={card.link}>
            {card.title}
          </Link>
        ) : (
          card.title
        );
        if (mobile) {
          return (
            <div className="keep-card" key={card.key}>
              <button type="button" className="cover-btn" aria-label={`Play ${card.title}`} onClick={card.play}>
                <Cover id={card.cover} radius={16} />
              </button>
              <b>{name}</b>
              <small>{card.noteShort}</small>
            </div>
          );
        }
        return (
          <div className="keep-card" key={card.key}>
            <Cover id={card.cover} radius={14} />
            <div>
              <b>{name}</b>
              <small>{card.note}</small>
              <RoundPlay label={`Play ${card.title}`} onClick={card.play} />
            </div>
          </div>
        );
      })}
    </div>
  );
}

function SentForYou({ stations, mobile }: { stations: HomeView['stations']; mobile: boolean }) {
  const source = usePlayer((s) => s.source);
  const hasTrack = usePlayer((s) => s.currentId !== '');
  return (
    <div className="sent">
      {stations
        .filter((s) => !mobile || s.onMobile)
        .map((s) => {
          const playing = hasTrack && source === s.title;
          const note = mobile ? s.noteShort : s.note;
          return (
            <button
              key={s.id}
              type="button"
              className="sent-tile"
              style={{ background: s.background, color: s.darkText ? 'var(--ground)' : '#fff' }}
              onClick={() => (playing ? undefined : startStation(s.id, s.title))}
              aria-label={`${s.title}. ${playing ? 'Playing now' : note}`}
            >
              <b>{s.title}</b>
              <small>{playing ? 'Playing now' : s.id === 'flow' && hasTrack ? 'Back to what Flow sends' : note}</small>
            </button>
          );
        })}
    </div>
  );
}

export function Home() {
  const bp = useBreakpoint();
  const mobile = bp === 'mobile';
  const home = useResource('home', (signal) => source.home(signal));
  return (
    <div className="home">
      <Loaded resource={home} skeleton={<HomeSkeleton />}>
        {(view) => (
          <>
            {view.keepGoing.length > 0 && (
              <>
                <h2>Keep going</h2>
                <KeepGoing cards={view.keepGoing} mobile={mobile} />
              </>
            )}
            <h2>Sent for you</h2>
            <SentForYou stations={view.stations} mobile={mobile} />
            <h2>Lately</h2>
            {view.lately.length === 0 ? (
              <Empty>Nothing played yet. Start Flow and what you hear will be listed here.</Empty>
            ) : (
              <div className="lately">
                {view.lately.slice(0, mobile ? 3 : undefined).map((entry) => (
                  <TrackRow key={entry.trackId} trackId={entry.trackId}>
                    <span className="row-note">{mobile ? entry.noteShort : entry.note}</span>
                  </TrackRow>
                ))}
              </div>
            )}
            {bp === 'large' && view.keptClose && view.keptClose.length > 0 && (
              <>
                <h2>Kept close</h2>
                <div className="kept-close">
                  {view.keptClose.map((album) => (
                    <Link key={album.id} to={`/album/${album.id}`} className="tile-link">
                      <Cover id={album.cover} radius={12} />
                      <b>{album.title}</b>
                    </Link>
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
