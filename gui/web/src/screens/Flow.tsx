import { isMock } from '../api/config';
import { albumOf } from '../data/catalog';
import { useBreakpoint } from '../hooks';
import { Link } from '../router';
import { AlbumLink, ArtistLink } from '../components/bits';
import { Cover } from '../components/Cover';
import { Icon } from '../components/Icon';
import { NotForMe, TunedOutStrip } from '../components/NotForMe';
import { OutputSwitch, useLocalName } from '../components/OutputSwitch';
import { lyricsBadge, useCurrentLyric, useLyrics } from '../components/panels';
import { MoodChips, useShell } from '../components/shell';
import { Seek, Transport, VolumeSlider } from '../components/Transport';
import { startDownload } from '../state/downloads';
import { useIsDevice } from '../state/session';
import { player, useCurrentTrack, useEqPreset, useIsKept, useOutput, useOutputMode, usePlayer } from '../state/player';

function KeepIt({ withIcon = false }: { withIcon?: boolean }) {
  const track = useCurrentTrack();
  const kept = useIsKept(track.id);
  // Nothing to keep while nothing plays; an episode cannot be kept.
  if (!track.id || track.kind === 'episode') return null;
  return (
    <button type="button" className="pill is-primary" aria-pressed={kept} onClick={() => player.toggleKeep(track.id)}>
      {(withIcon || kept) && <Icon name="heart" filled={kept} />}
      {kept ? 'Kept' : 'Keep it'}
    </button>
  );
}

/** What the strip says when there are no timed lines to follow. */
function useNoLyricText(): [string, string] {
  const lyrics = useLyrics();
  if (lyrics.status === 'loading') return [' ', ' '];
  if (lyrics.status === 'error') return ['Lyrics could not be loaded', ' '];
  if (lyricsBadge(lyrics, '') === 'Not synced') return ['Lyrics are not synced', 'Open Lyrics to read them.'];
  // The demo calls it "instrumental"; the engine only knows it has no lyrics.
  return isMock ? ['Instrumental', 'No words in this one.'] : ['No lyrics', ' '];
}

/** What the listener can do with the playing track. Without a track there is one thing to do: start Flow. */
function useTrackActions() {
  const track = useCurrentTrack();
  const idle = track.id === '';
  const episode = track.kind === 'episode';
  // Downloads go to the computer's disk and are the computer's to start.
  const device = useIsDevice();
  return {
    idle,
    /** Song radio from this track. */
    moreLikeThis: idle || episode ? undefined : () => player.play({ kind: 'trackMix', id: track.id, label: `${track.title} mix` }),
    download: idle || episode || device ? undefined : () => startDownload({ kind: 'track', id: track.id, title: track.title, cover: track.cover }),
    startFlow: () => player.play({ kind: 'flow', id: '', label: 'Flow' }),
  };
}

function LyricStrip() {
  const lyrics = useLyrics();
  const none = useNoLyricText();
  const { has, previous, current, next } = useCurrentLyric();
  return (
    <div className="flow-lyrics">
      <Link className="flow-lyrics-link quiet-link" to="/lyrics">
        {lyricsBadge(lyrics, '') === 'Synced' ? 'Lyrics · synced' : 'Lyrics'}
      </Link>
      {has ? (
        <>
          <p>{previous ?? ' '}</p>
          <p className="is-now">{current}</p>
          <p>{next ?? ' '}</p>
        </>
      ) : (
        <>
          <p>&nbsp;</p>
          <p className="is-now">{none[0]}</p>
          <p>{none[1]}</p>
        </>
      )}
    </div>
  );
}

function FlowDesktop() {
  const track = useCurrentTrack();
  const album = albumOf(track);
  const bp = useBreakpoint();
  const { idle, moreLikeThis, download, startFlow } = useTrackActions();
  const error = usePlayer((s) => s.error);
  return (
    <div className="flow">
      <MoodChips />
      <div className="flow-now">
        <AlbumLink track={track} labelled className="flow-cover">
          <Cover id={track.cover} radius={24} />
        </AlbumLink>
        <div className="flow-info">
          <h1>{track.title}</h1>
          <div className="flow-by">
            <ArtistLink track={track} />
          </div>
          {album.title && (
            <div className="flow-album">
              <AlbumLink track={track} className="quiet-link">
                {album.title}
              </AlbumLink>
              {album.year !== undefined && ` · ${album.year}`}
            </div>
          )}
          {idle && <p className="flow-why">Start Flow and it sends music you like, one track after another.</p>}
          {error && <p className="flow-why">Playback failed: {error}</p>}
          {track.reason && <p className="flow-why">{track.reason}</p>}
          {idle ? (
            <div className="actions">
              <button type="button" className="pill is-primary" onClick={startFlow}>
                <Icon name="flow" />
                Start Flow
              </button>
            </div>
          ) : (
            <div className="actions">
              <KeepIt />
              {moreLikeThis && (
                <button type="button" className="pill" onClick={moreLikeThis}>
                  More like this
                </button>
              )}
              <NotForMe variant="pill" withSkip />
              <button type="button" className="pill is-icon" aria-label="Add to a playlist">
                <Icon name="plus" />
              </button>
              {download && (
                <button type="button" className="pill is-icon" aria-label="Download" onClick={download}>
                  <Icon name="download" />
                </button>
              )}
              <button type="button" className="pill is-icon" aria-label={`More options for ${track.title}`}>
                <Icon name="more" />
              </button>
            </div>
          )}
        </div>
      </div>
      <div className="flow-controls">
        <Transport size={60} />
        <Seek />
      </div>
      <TunedOutStrip />
      {bp !== 'large' && <LyricStrip />}
    </div>
  );
}

function FlowMobile() {
  const track = useCurrentTrack();
  const output = useOutput();
  const preset = useEqPreset();
  const source = usePlayer((s) => s.source);
  const upNext = usePlayer((s) => s.queue.length - s.index - 1);
  const { openPanel } = useShell();
  const { idle, moreLikeThis, startFlow } = useTrackActions();
  const format = usePlayer((s) => s.format);
  // Playing on this device: the computer's output device and equalizer do not apply, so the row stops offering them.
  const onThisDevice = useOutputMode() === 'local';
  const localName = useLocalName();
  // A joined device does not choose the computer's output device or its equalizer either.
  const device = useIsDevice();
  const plainSound = onThisDevice || device;
  return (
    <div className="flow-mobile">
      <div className="mobile-header">
        <span className="chip is-on">
          <Icon name="flow" />
          {source || 'Flow'}
        </span>
        <span className="spacer" />
        {format && <span className="chip">{format.split(' ')[0]}</span>}
        <Link to="/search" className="icon-btn" aria-label="Search">
          <Icon name="search" />
        </Link>
        <button type="button" className="icon-btn" aria-label={`More options for ${track.title}`}>
          <Icon name="more" />
        </button>
      </div>
      <AlbumLink track={track} labelled className="flow-mobile-cover">
        <Cover id={track.cover} radius={22} />
      </AlbumLink>
      <h1>{track.title}</h1>
      <div className="flow-by">
        <ArtistLink track={track} />
      </div>
      {idle && <p className="flow-why">Start Flow and it sends music you like.</p>}
      {track.reasonShort && <p className="flow-why">{track.reasonShort}</p>}
      {idle ? (
        <div className="actions">
          <button type="button" className="pill is-primary" onClick={startFlow}>
            <Icon name="flow" />
            Start Flow
          </button>
        </div>
      ) : (
        <div className="actions">
          <KeepIt withIcon />
          {moreLikeThis && (
            <button type="button" className="pill" onClick={moreLikeThis}>
              More like this
            </button>
          )}
          <NotForMe variant="pill" withSkip />
        </div>
      )}
      <Seek />
      <Transport size={66} />
      {/* A phone used as a remote has no other volume control: its own keys change the phone, not the computer. */}
      <div className="flow-mobile-volume">
        <Icon name="volume" />
        <VolumeSlider />
      </div>
      <OutputSwitch />
      <div className="flow-mobile-low">
        {onThisDevice ? (
          <button type="button" onClick={() => openPanel('sound')} aria-label={`Playing on ${localName.toLowerCase()}. Open Sound`}>
            <Icon name="phone" />
            {localName}
          </button>
        ) : device ? (
          <button type="button" onClick={() => openPanel('sound')} aria-label="Playing on the computer. Open Sound">
            <Icon name="device" />
            Computer
          </button>
        ) : (
          <button type="button" onClick={player.cycleOutput} aria-label={`Computer output: ${output.name}. Switch output`}>
            <Icon name="device" />
            {output.short}
          </button>
        )}
        <button type="button" onClick={() => openPanel('lyrics')}>
          Lyrics
        </button>
        <button type="button" onClick={() => openPanel('queue')}>
          Up next · {upNext}
        </button>
        <button type="button" onClick={() => openPanel('sound')} aria-label={plainSound ? 'Sound' : `Equalizer: ${preset.name}`}>
          <Icon name="eq" />
          {plainSound ? 'Sound' : preset.name}
        </button>
      </div>
      <TunedOutStrip />
    </div>
  );
}

export function Flow() {
  return useBreakpoint() === 'mobile' ? <FlowMobile /> : <FlowDesktop />;
}
