import { useEffect, useRef, useState } from 'react';
import type { CoverRef } from '../data/types';
import { isMock } from '../api/config';
import { albumOf } from '../data/catalog';
import { useBreakpoint, useViewport } from '../hooks';
import { Link } from '../router';
import { AlbumLink, ArtistWithFeat } from '../components/bits';
import { FitTitle } from '../components/FitTitle';
import { titleParts, versionLine } from '../data/titleParts';
import { Cover, coverReady } from '../components/Cover';
import { CoverSwipe } from '../components/CoverSwipe';
import { Icon } from '../components/Icon';
import { MixModeSwitch } from '../components/MixMode';
import { NotForMeChip } from '../components/NotForMe';
import { PrivateChip } from '../components/PrivateChip';
import { AlbumNotes, PosterStage, useSharpCover } from './FlowPoster';
import { useLocalName } from '../components/OutputSwitch';
import { lyricsBadge, useCurrentLyric, useLyrics } from '../components/panels';
import { MoodChips, useShell } from '../components/shell';
import { TrackMenu, VersionsPill } from '../components/Versions';
import { Seek, Transport, VolumeSlider } from '../components/Transport';
import { EpisodeVideoBar } from '../components/EpisodeVideoBar';
import { VideoSlot } from '../components/VideoStage';
import { otherDevices, useConnect, useControlled } from '../state/connect';
import { startDownload } from '../state/downloads';
import { useIsDevice } from '../state/session';
import { player, useCurrentTrack, useEqPreset, useIsKept, useOutput, useOutputMode, usePlayer } from '../state/player';

function KeepIt() {
  const track = useCurrentTrack();
  const kept = useIsKept(track.id);
  // Nothing to keep while nothing plays; an episode cannot be kept.
  if (!track.id || track.kind === 'episode') return null;
  return (
    <button type="button" className="pill is-primary" aria-pressed={kept} onClick={() => player.toggleKeep(track.id)}>
      {kept && <Icon name="heart" filled={kept} />}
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
  const parts = titleParts(track.title);
  const bp = useBreakpoint();
  const { idle, moreLikeThis, download, startFlow } = useTrackActions();
  const error = usePlayer((s) => s.error);
  const viewport = useViewport();
  // A compact window much taller than wide (a portrait half screen) has the height for the poster too, and the
  // plain strip would leave most of it empty.
  const narrowTall = bp === 'compact' && viewport.height >= viewport.width * NARROW_TALL;
  // A desktop window or a TV: the sheet is a poster (FlowPoster.tsx). Other compact windows keep the plain strip.
  const poster = bp === 'desktop' || bp === 'large' || narrowTall;
  const coverBox = useRef<HTMLSpanElement>(null);
  const sharp = useSharpCover(poster ? track.cover : '', coverBox);
  const bleed = useDrawableCover(track.cover);
  const lyrics = useLyrics();
  // The strip is kept for timed lines (and while they load); untimed lyrics leave its room to the rest of the poster.
  const timed = lyrics.status === 'loading' || lyricsBadge(lyrics, '') === 'Synced';
  return (
    <div className={`flow${poster ? ' is-poster' : ''}${narrowTall ? ' is-narrow' : ''}`}>
      {poster && <Bleed cover={bleed} className="flow-poster-bleed" />}
      <div className="flow-top">
        <MoodChips />
        <MixModeSwitch />
        <PrivateChip />
        <NotForMeChip />
        {narrowTall && <SheetButtons />}
      </div>
      <div className="flow-now">
        <AlbumLink track={track} labelled className="flow-cover">
          <span className="flow-cover-box" ref={coverBox}>
            <VideoSlot>
              <Cover id={poster ? sharp : track.cover} radius={24} />
            </VideoSlot>
          </span>
        </AlbumLink>
        <div className="flow-info">
          {poster && (track.reasonShort || track.lane) && <p className="flow-eyebrow">{track.reasonShort || `from ${track.lane}`}</p>}
          <FitTitle text={parts.main} full={track.title} />
          {versionLine(parts) && <p className="title-version">{versionLine(parts)}</p>}
          <div className={`flow-by${parts.feat ? ' title-by' : ''}`}>
            <ArtistWithFeat track={track} feat={parts.feat} />
          </div>
          {album.title && (
            <div className="flow-album" title={album.title}>
              <AlbumLink track={track} className="quiet-link">
                {album.title}
              </AlbumLink>
              {album.year !== undefined && ` · ${album.year}`}
            </div>
          )}
          {idle && <p className="flow-why">Start Flow and it sends music you like, one track after another.</p>}
          {error && <p className="flow-why">Playback failed: {error}</p>}
          {track.reason && <p className="flow-why is-reason">{track.reason}</p>}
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
              <VersionsPill />
              <button type="button" className="pill is-icon" aria-label="Add to a playlist">
                <Icon name="plus" />
              </button>
              {download && (
                <button type="button" className="pill is-icon" aria-label="Download" onClick={download}>
                  <Icon name="download" />
                </button>
              )}
              <TrackMenu look="pill" />
            </div>
          )}
        </div>
        {poster && <AlbumNotes beside />}
      </div>
      <div className="flow-controls">
        <Transport size={60} />
        <Seek />
        <EpisodeVideoBar />
      </div>
      {poster ? <PosterStage strip={<LyricStrip />} timed={timed} fill={narrowTall} /> : <LyricStrip />}
    </div>
  );
}

/** Height to width ratio from which a compact window gets the poster (FlowDesktop). */
const NARROW_TALL = 1.3;

/**
 * Lyrics and Up next, for the poster in a compact window: the card has its own transport there, so the mini bar
 * that otherwise opens them is hidden (poster.css).
 */
function SheetButtons() {
  const { openPanel } = useShell();
  const upNext = usePlayer((s) => s.queue.length - s.index - 1);
  return (
    <div className="flow-sheet-btns">
      <button type="button" className="chip" aria-label="Lyrics" title="Lyrics" onClick={() => openPanel('lyrics')}>
        <Icon name="lyrics" />
        Lyrics
      </button>
      <button type="button" className="chip" aria-label={`Up next: ${upNext} tracks`} title="Up next" onClick={() => openPanel('queue')}>
        <Icon name="queue" />
        Up next
      </button>
    </div>
  );
}

/** Keep it, as a round icon: the phone's title row has no room for the word. */
function KeepIcon() {
  const track = useCurrentTrack();
  const kept = useIsKept(track.id);
  if (!track.id || track.kind === 'episode') return null;
  return (
    <button
      type="button"
      className={`flow-mobile-act${kept ? ' is-on' : ''}`}
      aria-pressed={kept}
      aria-label={kept ? 'Kept' : 'Keep it'}
      title={kept ? 'Kept' : 'Keep it'}
      onClick={() => player.toggleKeep(track.id)}
    >
      <Icon name="heart" filled={kept} size={22} />
    </button>
  );
}

/** The line being sung, in large type, as on the computer's lyric column; it opens Lyrics. */
function LiveLine() {
  const { openPanel } = useShell();
  const { has, current } = useCurrentLyric();
  const track = useCurrentTrack();
  const text = has ? current : undefined;
  if (!text) return null;
  return (
    <button type="button" className="flow-mobile-line" onClick={() => openPanel('lyrics')} aria-label={`Lyrics: ${text}. Open Lyrics`}>
      {/* Keyed by the line, so each new line plays the short rise in. */}
      <span key={`${track.id}:${text}`}>{text}</span>
    </button>
  );
}

/**
 * The cover to draw: the one asked for once it can be drawn at once, the previous one until then, so a track
 * change never shows an empty frame while the next artwork loads.
 */
function useDrawableCover(id: CoverRef): CoverRef {
  const [shown, setShown] = useState(id);
  useEffect(() => {
    let alive = true;
    void coverReady(id).then(() => {
      if (alive) setShown(id);
    });
    return () => {
      alive = false;
    };
  }, [id]);
  return shown;
}

/**
 * The cover, blown up and blurred, behind the top of the sheet. A new cover fades in over the old one, which
 * stays until the fade is over; the fade starts only once the new artwork can be drawn.
 */
function Bleed({ cover, className = 'flow-mobile-bleed' }: { cover: CoverRef; className?: string }) {
  const [layers, setLayers] = useState<{ cover: CoverRef; key: number }[]>(() => [{ cover, key: 0 }]);
  const keys = useRef(1);
  useEffect(() => {
    // At most three: the settled one, one still fading in, and the newest (a fast run of skips).
    setLayers((ls) => (ls[ls.length - 1].cover === cover ? ls : [...ls, { cover, key: keys.current++ }].slice(-3)));
  }, [cover]);
  // A layer that finished fading in hides every layer under it.
  const settle = (key: number) =>
    setLayers((ls) => {
      const at = ls.findIndex((l) => l.key === key);
      return at > 0 ? ls.slice(at) : ls;
    });
  return (
    <div className={className} aria-hidden="true">
      {layers.map((l, i) => (
        <div
          key={l.key}
          className={`flow-mobile-bleed-layer${i > 0 ? ' is-in' : ''}`}
          onAnimationEnd={i > 0 ? () => settle(l.key) : undefined}
        >
          <Cover id={l.cover} radius={0} />
        </div>
      ))}
    </div>
  );
}

function FlowMobile() {
  const track = useCurrentTrack();
  const parts = titleParts(track.title);
  const output = useOutput();
  const preset = useEqPreset();
  const source = usePlayer((s) => s.source);
  const upNext = usePlayer((s) => s.queue.length - s.index - 1);
  const { openPanel } = useShell();
  const { idle, moreLikeThis, startFlow } = useTrackActions();
  const format = usePlayer((s) => s.format);
  const cover = useDrawableCover(track.cover);
  const playing = usePlayer((s) => s.playing);
  const [volumeOpen, setVolumeOpen] = useState(false);
  const low = useRef<HTMLDivElement>(null);
  const opened = useRef(false);
  // Focus follows the swap: into the slider when it opens, back to the volume button when it closes.
  useEffect(() => {
    if (!opened.current && !volumeOpen) return;
    opened.current = true;
    low.current?.querySelector<HTMLElement>(volumeOpen ? 'input' : '[data-volume]')?.focus();
  }, [volumeOpen]);
  // Playing on this device: the computer's output device and equalizer do not apply.
  const onThisDevice = useOutputMode() === 'local';
  const localName = useLocalName();
  // A joined device does not choose the computer's output device or its equalizer either.
  const device = useIsDevice();
  const plainSound = onThisDevice || device;
  // Where the music plays is only news on a joined device, or when there is another device of the owner's to
  // move it to. Otherwise a plain Sound button opens the same panel (output, equalizer, volume).
  const canMove = useConnect((v) => !!v.status?.enabled && otherDevices(v.status).length > 0);
  // Another device of the owner's is controlled from here: everything on this screen is that device's.
  const remote = useControlled();
  const showWhere = device || canMove || remote !== null;
  // One chip says where the music plays; it opens Sound, which holds the switch, the output list, the equalizer and the volume.
  const where = remote ? remote.name : onThisDevice ? localName : device ? 'Computer' : output.short;
  const whereLabel = remote
    ? `Playing on ${remote.name}. Pick a device`
    : onThisDevice
      ? `Playing on ${localName.toLowerCase()}. Open Sound`
      : device
        ? 'Playing on the computer. Open Sound'
        : `Computer output: ${output.name}, equalizer: ${preset.name}. Open Sound`;
  const header = (
    <div className="mobile-header">
      {device ? (
        <span className="chip is-on mobile-source" title={source || 'Flow'}>
          <Icon name="flow" />
          <span className="mobile-source-label">{source || 'Flow'}</span>
        </span>
      ) : (
        // The phone has no row of mood chips: what plays is the way to the mixes, where one is started, made or
        // set to Comfy or Discover. Mixes are the computer's, so a joined device keeps the plain chip.
        <Link className="chip is-on mobile-source" to="/mixes" title="Your mixes" aria-label={`Playing from ${source || 'Flow'}. Choose a mix`}>
          <Icon name="flow" />
          <span className="mobile-source-label">{source || 'Flow'}</span>
          <Icon name="chevron" size={14} />
        </Link>
      )}
      <span className="spacer" />
      <PrivateChip look="compact" />
      <NotForMeChip look="compact" />
      {format && <span className="chip">{format.split(' ')[0]}</span>}
      <Link to="/search" className="icon-btn" aria-label="Search">
        <Icon name="search" />
      </Link>
      <TrackMenu look="icon" />
    </div>
  );
  const acts = idle ? (
    <button type="button" className="pill is-primary" onClick={startFlow}>
      <Icon name="flow" />
      Start Flow
    </button>
  ) : (
    <div className="flow-mobile-acts">
      {moreLikeThis && (
        <button type="button" className="flow-mobile-act" aria-label="More like this" title="More like this" onClick={moreLikeThis}>
          <Icon name="radio" size={22} />
        </button>
      )}
      <KeepIcon />
    </div>
  );
  return (
    <div className="flow-mobile" data-playing={playing ? 'true' : 'false'}>
      {/* The cover, blown up and blurred, runs to the sheet's edges behind the header and the sharp cover. */}
      <div className="flow-mobile-stage">
        <Bleed cover={cover} />
        {header}
        <div className="flow-mobile-art">
          {/* Swiped left or right, the cover skips to the next or the previous track. */}
          <CoverSwipe cover={cover} radius={20}>
            <AlbumLink track={track} labelled className="flow-mobile-cover">
              <VideoSlot>
                <Cover id={cover} radius={20} />
              </VideoSlot>
            </AlbumLink>
          </CoverSwipe>
          {/* Which version this is, worn on the sleeve. */}
          {!idle && (
            <div className="flow-mobile-sleeve">
              <VersionsPill />
            </div>
          )}
        </div>
      </div>
      {/* Where the track comes from, and while a saved mix plays, its Comfy / Discover switch. */}
      <div className="flow-mobile-eyerow">
        {(track.reasonShort || track.lane || idle) && (
          <p className="flow-mobile-eyebrow">{idle ? 'Start Flow and it sends music you like.' : track.reasonShort || `from ${track.lane}`}</p>
        )}
        <MixModeSwitch compact />
      </div>
      <FitTitle text={parts.main} full={track.title} />
      <div className="flow-mobile-meta">
        <div className="flow-by">
          <ArtistWithFeat track={track} feat={parts.feat} version={versionLine(parts)} />
        </div>
        {acts}
      </div>
      <LiveLine />
      <Seek />
      <Transport size={68} />
      <EpisodeVideoBar />
      <div
        className={`flow-mobile-low${volumeOpen ? ' is-volume' : showWhere ? '' : ' is-icons'}`}
        ref={low}
        onKeyDown={(e) => {
          if (volumeOpen && e.key === 'Escape') setVolumeOpen(false);
        }}
      >
        {volumeOpen ? (
          <>
            <Icon name="volume" />
            {/* A phone used as a remote has no other volume control: its own keys change the phone, not the computer. */}
            <VolumeSlider />
            <button type="button" className="flow-mobile-low-btn" aria-label="Close volume" onClick={() => setVolumeOpen(false)}>
              <Icon name="close" />
            </button>
          </>
        ) : (
          <>
            {showWhere ? (
              <>
                <button
                  type="button"
                  className={`flow-mobile-where${remote ? ' is-remote' : ''}`}
                  onClick={() => openPanel('sound')}
                  aria-label={whereLabel}
                >
                  <Icon name={remote ? (remote.kind === 'phone' ? 'phone' : 'device') : onThisDevice ? 'phone' : 'device'} />
                  <span>{where}</span>
                  {!plainSound && !remote && preset.name && <small>{preset.name}</small>}
                </button>
                <span className="spacer" />
              </>
            ) : (
              <button type="button" className="flow-mobile-low-btn" aria-label={`Sound: ${preset.name || 'output and equalizer'}`} title="Sound" onClick={() => openPanel('sound')}>
                <Icon name="eq" />
              </button>
            )}
            <button type="button" className="flow-mobile-low-btn" aria-label="Volume" title="Volume" data-volume onClick={() => setVolumeOpen(true)}>
              <Icon name="volume" />
            </button>
            <button type="button" className="flow-mobile-low-btn" aria-label="Lyrics" title="Lyrics" onClick={() => openPanel('lyrics')}>
              <Icon name="lyrics" />
            </button>
            <button type="button" className="flow-mobile-low-btn" aria-label={`Up next: ${upNext} tracks`} title="Up next" onClick={() => openPanel('queue')}>
              <Icon name="queue" />
              {upNext > 0 && <span className="flow-mobile-count">{upNext > 99 ? '99+' : upNext}</span>}
            </button>
          </>
        )}
      </div>
    </div>
  );
}

export function Flow() {
  return useBreakpoint() === 'mobile' ? <FlowMobile /> : <FlowDesktop />;
}
