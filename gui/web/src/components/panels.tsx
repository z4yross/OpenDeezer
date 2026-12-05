/** Now-playing side: the right sheet and the pieces that live in it. */
import { useEffect, useRef, useState } from 'react';
import { isMock } from '../api/config';
import { artistOf, getTrack } from '../data/catalog';
import { formatClock, formatMinutes, plural } from '../data/format';
import type { Load, LyricsView as LyricsData } from '../data/source';
import type { LyricLine } from '../data/types';
import { source, useResource } from '../data/useResource';
import type { Resource } from '../data/useResource';
import { Link } from '../router';
import { player, useCurrentTrack, useEqPreset, useOutput, useOutputMode, usePlayer } from '../state/player';
import { useControlled } from '../state/connect';
import { useShowsLyrics } from '../state/lyricsOnScreen';
import { OFFSET_MAX, lyricsPosition, offsetLabel, setOffset, stepOffset, useLyricsOffset } from '../state/lyricsOffset';
import { shiftFor } from '../state/reorder';
import { useIsDevice } from '../state/session';
import { titleParts } from '../data/titleParts';
import { AlbumLink, ArtistWithFeat, KeepToggle, MoreButton, NewBadge, Tabs, TrackRow } from './bits';
import { Cover } from './Cover';
import { Icon } from './Icon';
import { NotForMe } from './NotForMe';
import { OutputSwitch, useCanSwitchOutput, useLocalName } from './OutputSwitch';
import { useRowDrag } from './rowDrag';
import { LyricsSkeleton, QueueSkeletonCells, QueueSkeletonRows, RowsSkeleton } from './Skeleton';
import { Empty, ErrorState } from './states';
import { Seek, Transport, VolumeSlider } from './Transport';
import '../styles/queue.css';

export type PanelTab = 'queue' | 'lyrics' | 'sound' | 'history';

const tabLabels: Record<PanelTab, string> = {
  queue: 'Up next',
  lyrics: 'Lyrics',
  sound: 'Sound',
  history: 'History',
};

/* ---------- queue ---------- */

/**
 * An endless queue (Flow, a mix) grows as it is scrolled: while its end is
 * near the visible part of the list, more tracks are asked for. `open` is
 * false once an answer brought nothing, until the queue or its cursor changes.
 * `edge` goes on an element that reaches from the end of the list upwards:
 * seeing any of it means "near the end".
 */
function useMoreTracks(endless: boolean, queue: string[], index: number) {
  const edge = useRef<HTMLSpanElement>(null);
  const asking = useRef(false);
  const [near, setNear] = useState(false);
  const [busy, setBusy] = useState(false);
  const [dry, setDry] = useState<{ queue: string[]; index: number } | null>(null);
  const open = endless && !(dry !== null && dry.queue === queue && dry.index === index);

  useEffect(() => {
    const el = edge.current;
    if (!open || !el || typeof IntersectionObserver === 'undefined') return;
    const watch = new IntersectionObserver((entries) => setNear(entries[entries.length - 1].isIntersecting));
    watch.observe(el);
    return () => {
      watch.disconnect();
      setNear(false);
    };
  }, [open]);

  useEffect(() => {
    if (!open || !near || busy || asking.current) return;
    asking.current = true;
    setBusy(true);
    void player.loadMore().then((grew) => {
      asking.current = false;
      if (!grew) {
        const now = player.getState();
        setDry({ queue: now.queue, index: now.index });
      }
      setBusy(false);
    });
  }, [open, near, busy, queue, index]);

  return { open, busy, edge };
}

export function QueueList() {
  const queue = usePlayer((s) => s.queue);
  const index = usePlayer((s) => s.index);
  const endless = usePlayer((s) => s.endless);
  const upNext = queue.slice(index + 1);
  const total = upNext.reduce((sum, id) => sum + getTrack(id).duration, 0);
  const more = useMoreTracks(endless, queue, index);
  // Rows are numbered from the one after the playing track; the queue counts from its start.
  const sort = useRowDrag<HTMLUListElement>(':scope > li[data-row]', (from, to, id) => {
    const now = player.getState();
    const base = now.index + 1;
    // The queue moved on while the row was held (the track changed, the queue was replaced): drop the move.
    if (now.queue[base + from] !== id || base + to >= now.queue.length) return;
    player.moveQueue(base + from, base + to);
  });
  const drag = sort.view;
  // Keyed by track (and which copy of it), not by place: a row keeps its element, and its focus, when it moves.
  const seen = new Map<string, number>();
  const keys = upNext.map((id) => {
    const copy = seen.get(id) ?? 0;
    seen.set(id, copy + 1);
    return `${id}#${copy}`;
  });

  if (upNext.length === 0 && !more.open) {
    // A finite queue plays what is queued and stops; an endless one that has nothing more to give reads the same.
    return <p className="panel-empty">{isMock ? 'Nothing queued after this track. Flow will pick the next one.' : 'Nothing queued after this track.'}</p>;
  }

  return (
    <>
      <p className="panel-meta">
        {/* An endless queue with nothing in it yet: the tracks are being fetched, there is nothing to count. */}
        <span>{upNext.length > 0 && `${plural(upNext.length, 'track')} · ${formatMinutes(total)}`}</span>
        <span className="panel-meta-actions">
          <button type="button" className="text-btn" onClick={player.clearUpNext}>
            Clear
          </button>
          <button type="button" className="text-btn">
            Save as playlist
          </button>
        </span>
      </p>
      <ul className={`queue${drag ? ' is-sorting' : ''}`} ref={sort.list}>
        {upNext.map((id, offset) => {
          const track = getTrack(id);
          const held = drag?.from === offset;
          const shift = drag ? (held ? drag.dy : shiftFor(offset, drag.from, drag.to, drag.pitch)) : 0;
          return (
            <li
              key={keys[offset]}
              data-row=""
              className={held ? 'is-held' : undefined}
              style={shift ? { transform: `translateY(${shift}px)` } : undefined}
            >
              <button
                type="button"
                className="queue-grip"
                aria-label={`Move ${track.title}, ${offset + 1} of ${upNext.length}. Drag, or use the arrow keys`}
                title="Drag to reorder"
                {...sort.handleProps(offset, upNext.length, id)}
              >
                <Icon name="grip" />
              </button>
              <Cover id={track.cover} size={38} radius={9} />
              <div className="queue-text">
                <button
                  type="button"
                  className="row-hit"
                  aria-label={`Play ${track.title} by ${artistOf(track).name}`}
                  onClick={() => player.playTrack(id)}
                >
                  {track.title}
                </button>
                {track.isNew && <NewBadge />}
                <small>
                  {artistOf(track).name}
                  {/* A varied Flow says which lane sent the row. */}
                  {track.lane && <span className="queue-lane"> · from {track.lane}</span>}
                </small>
              </div>
              <span className="queue-time">{formatClock(track.duration)}</span>
              <MoreButton label={track.title} />
            </li>
          );
        })}
        {/* An endless queue with nothing in it yet: rows shaped like the ones on their way. */}
        {more.open && upNext.length === 0 && <QueueSkeletonRows count={6} />}
        {more.open && (
          <li className={`queue-more${upNext.length === 0 ? ' is-first' : ''}`} role="status" aria-busy={more.busy}>
            <span className="queue-more-edge" ref={more.edge} aria-hidden="true" />
            <span className="state-sr">{more.busy ? 'Loading more tracks…' : 'More tracks follow'}</span>
            {upNext.length > 0 && (
              <div className="queue-more-row skeleton-body" aria-hidden="true">
                <QueueSkeletonCells i={upNext.length} />
              </div>
            )}
          </li>
        )}
      </ul>
    </>
  );
}

/* ---------- lyrics ---------- */

/** Several views show the same lyrics at once; they share one request per track. */
const lyricsInFlight = new Map<string, Load<LyricsData>>();

function loadLyrics(trackId: string, key: string, signal: AbortSignal): Load<LyricsData> {
  const known = lyricsInFlight.get(key);
  if (known) return known;
  // The shared request must outlive whichever view asked first, so it does not take that view's signal.
  void signal;
  const job = source.lyrics(trackId, new AbortController().signal);
  if (job instanceof Promise) {
    lyricsInFlight.set(key, job);
    const forget = () => lyricsInFlight.delete(key);
    job.then(() => window.setTimeout(forget, 60_000), forget);
  }
  return job;
}

/** Lyrics of the playing track. Nothing is asked for while nothing plays, or for a podcast episode. */
export function useLyrics(): Resource<LyricsData> {
  const track = useCurrentTrack();
  // Part of the key: turning the LRCLIB fallback on or off asks again instead of showing the old answer.
  const fallback = usePlayer((s) => s.settings.lyricsFallback);
  const wanted = track.id !== '' && track.kind !== 'episode';
  const key = `lyrics:${track.id}:${fallback ? 'lrclib' : 'deezer'}`;
  return useResource(wanted ? key : null, (signal) => loadLyrics(track.id, key, signal));
}

/** "Synced", "Lyrics" (untimed) or `none`. */
export function lyricsBadge(lyrics: Resource<LyricsData>, none: string): string {
  if (lyrics.status !== 'ready' || !lyrics.data) return none;
  if (lyrics.data.lines) return 'Synced';
  return lyrics.data.plain ? 'Not synced' : none;
}

/** Deezer times the instrumental stretches as empty lines. An empty current line would look like the highlight is broken. */
const INTERLUDE = '♪';

/** Index of the line being sung, or -1 before the first one. */
function activeLine(lines: LyricLine[], position: number): number {
  // Lines are in sung order: stop at the first one still to come, so a stray
  // early time further down (an untimed break) cannot pull the highlight there.
  let active = -1;
  for (let i = 0; i < lines.length; i++) {
    if (position < lines[i].t) break;
    active = i;
  }
  return active;
}

/** The sung line, with the listener's timing shift for this track applied (see state/lyricsOffset). */
function useActiveLine(lines: LyricLine[] | null | undefined): number {
  const offset = useLyricsOffset(useCurrentTrack().id);
  return usePlayer((s) => (lines ? Math.max(0, activeLine(lines, lyricsPosition(s.position, offset))) : -1));
}

/**
 * Under the lyrics: the LRCLIB credit when they come from there, and for synced lyrics the timing shift
 * (earlier / later by 0.1 s, back to on time). The shift is kept per track.
 */
function LyricsFoot({ data }: { data: LyricsData | undefined }) {
  const trackId = useCurrentTrack().id;
  const offset = useLyricsOffset(trackId);
  const synced = (data?.lines?.length ?? 0) > 0;
  const credit = data?.source === 'lrclib' && (synced || Boolean(data.plain));
  if (!credit && !synced) return null;
  return (
    <div className="lyrics-foot">
      {credit && (
        <a className="lyrics-credit" href="https://lrclib.net" target="_blank" rel="noreferrer">
          Lyrics: LRCLIB
        </a>
      )}
      {synced && (
        <div className="lyrics-sync" role="group" aria-label="Lyrics timing">
          <button
            type="button"
            aria-label="Show lyrics 0.1 seconds earlier"
            title="Earlier"
            disabled={offset <= -OFFSET_MAX}
            onClick={() => setOffset(trackId, stepOffset(offset, -1))}
          >
            <span aria-hidden="true">−</span>
          </button>
          <output aria-live="polite">{offsetLabel(offset)}</output>
          <button
            type="button"
            aria-label="Show lyrics 0.1 seconds later"
            title="Later"
            disabled={offset >= OFFSET_MAX}
            onClick={() => setOffset(trackId, stepOffset(offset, 1))}
          >
            <span aria-hidden="true">+</span>
          </button>
          {offset !== 0 && (
            <button type="button" className="lyrics-sync-reset" aria-label="Reset lyrics timing" onClick={() => setOffset(trackId, 0)}>
              Reset
            </button>
          )}
        </div>
      )}
    </div>
  );
}

export function useCurrentLyric(): { previous?: string; current?: string; next?: string; has: boolean } {
  const lines = useLyrics().data?.lines;
  const at = useActiveLine(lines);
  if (!lines || lines.length === 0) return { has: false };
  return { has: true, previous: lines[at - 1]?.text, current: lines[at].text || INTERLUDE, next: lines[at + 1]?.text };
}

/** Synced lyrics. It is its own scroll container and keeps the sung line centred. */
export function LyricsView({ className }: { className?: string }) {
  const track = useCurrentTrack();
  const lyrics = useLyrics();
  const lines = lyrics.data?.lines;
  const plain = lyrics.data?.plain;
  const active = useActiveLine(lines);
  const scroller = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const box = scroller.current;
    const line = box?.querySelector<HTMLElement>('.is-now');
    if (!box || !line) return;
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    box.scrollTo({
      top: line.offsetTop - (box.clientHeight - line.offsetHeight) / 2,
      behavior: reduce ? 'auto' : 'smooth',
    });
  }, [active, track.id]);

  let body;
  if (track.id === '') body = <p className="is-now lyrics-none">Nothing is playing.</p>;
  else if (lyrics.status === 'error') body = <ErrorState message={lyrics.error ?? ''} onRetry={lyrics.reload} />;
  else if (lyrics.status === 'loading' && track.kind !== 'episode') body = <LyricsSkeleton />;
  else if (lines) {
    body = lines.map((line, i) => (
      <p key={`${line.t}-${i}`} className={i === active ? 'is-now' : undefined} aria-current={i === active ? 'true' : undefined}>
        {line.text || INTERLUDE}
      </p>
    ));
  } else if (plain) {
    // Untimed text: every line reads the same, none is marked as being sung.
    body = plain.map((text, i) => <p key={i}>{text || ' '}</p>);
  } else {
    // Only the demo data knows a track is instrumental; the engine just has no lyrics for it.
    body = <p className="is-now lyrics-none">{isMock ? 'No lyrics for this one. It is instrumental.' : 'No lyrics for this one.'}</p>;
  }

  return (
    <>
      <div className={`lyrics${className ? ` ${className}` : ''}`} ref={scroller}>
        {body}
      </div>
      {track.id !== '' && lyrics.status === 'ready' && <LyricsFoot data={lyrics.data} />}
    </>
  );
}

/** The always-visible lyrics sheet on large desktop. */
export function LyricsSheet() {
  useShowsLyrics();
  const lyrics = useLyrics();
  return (
    <section className="sheet lyrics-sheet" aria-label="Lyrics">
      <div className="lyrics-sheet-head">
        <h2>Lyrics</h2>
        <span>{lyricsBadge(lyrics, 'None')}</span>
      </div>
      <LyricsView className="lyrics-medium" />
    </section>
  );
}

/* ---------- sound ---------- */

export function PresetChips({ limit }: { limit?: number }) {
  const preset = useEqPreset();
  const presets = usePlayer((s) => s.eq.presets);
  return (
    <div className="chip-row" role="group" aria-label="Equalizer preset">
      {presets.slice(0, limit).map((p) => (
        <button
          key={p.id}
          type="button"
          className={`chip${p.id === preset.id ? ' is-on' : ''}`}
          aria-pressed={p.id === preset.id}
          onClick={() => player.setEqPreset(p.id)}
        >
          {p.name}
        </button>
      ))}
    </div>
  );
}

export function OutputList() {
  const output = useOutput();
  const outputs = usePlayer((s) => s.outputs);
  return (
    <div role="radiogroup" aria-label="Output device">
      {outputs.map((o) => (
        <button
          key={o.id}
          type="button"
          role="radio"
          aria-checked={o.id === output.id}
          className={`device${o.id === output.id ? ' is-on' : ''}`}
          onClick={() => player.setOutput(o.id)}
        >
          <Icon name="device" />
          {o.name}
          {o.id === output.id && <Icon name="check" className="device-check" />}
        </button>
      ))}
    </div>
  );
}

/** "FLAC · lossless · gapless": the playing format when there is one, then the gapless setting. */
export function useStreamLine(): string {
  const format = usePlayer((s) => s.format);
  const gapless = usePlayer((s) => s.settings.gapless);
  return [format, gapless ? 'gapless' : ''].filter(Boolean).join(' · ');
}

function SoundPanel() {
  const line = useStreamLine();
  const sleep = usePlayer((s) => s.sleep);
  const note = [line, sleep === 'Off' ? '' : `sleep timer stops in ${sleep}`].filter(Boolean).join(' · ');
  const canSwitch = useCanSwitchOutput();
  const localName = useLocalName();
  const onThisDevice = useOutputMode() === 'local';
  const device = useIsDevice();
  const remote = useControlled();
  return (
    <div className="panel-scroll sound-panel">
      {canSwitch && <h2>Play on</h2>}
      <OutputSwitch />
      {/* Shown where the top bar has no volume slider (see shell.css). */}
      <div className="sound-volume">
        <h2>Volume</h2>
        <div className="volume-line">
          <Icon name="volume" />
          <VolumeSlider />
        </div>
      </div>
      {remote ? (
        // Another device plays: its sound is set on it.
        <p className="panel-note">The equalizer and the output of {remote.name} are set on {remote.name}.</p>
      ) : onThisDevice ? (
        // The equalizer, the output device and the sleep timer are the computer's: they do nothing to what this device plays.
        <p className="panel-note">
          {device
            ? `${localName} plays the music as it is. The equalizer and the output device are set on the computer; the sleep timer works again once you switch back to Computer.`
            : `${localName} plays the music as it is. The equalizer, the output device and the sleep timer belong to the computer; switch back to Computer to use them.`}
        </p>
      ) : device ? (
        <p className="panel-note">
          The equalizer and the output device are set on the computer.{note && ` Now: ${note}.`}
        </p>
      ) : (
        <>
          <h2>{canSwitch ? 'Computer equalizer' : 'Equalizer'}</h2>
          <PresetChips />
          <h2>Computer output</h2>
          <OutputList />
          {note && <p className="panel-note">{note}</p>}
        </>
      )}
      <Link className="chip" to="/settings">
        <Icon name="eq" />
        {device ? 'Sleep timer and settings' : 'All sound settings'}
      </Link>
    </div>
  );
}

/** The small sound sheet under the queue on large desktop. */
export function SoundMini() {
  const output = useOutput();
  const line = useStreamLine();
  const sleep = usePlayer((s) => s.sleep);
  // The equalizer and the output device are the computer's own, and not the controlled device's.
  const joined = useIsDevice();
  const remote = useControlled() !== null;
  const device = joined || remote;
  return (
    <section className="sheet sound-mini" aria-label="Sound">
      <OutputSwitch />
      {!device && <PresetChips limit={4} />}
      {!device && (
        <button type="button" className="sound-mini-line" onClick={player.cycleOutput} aria-label={`Output: ${output.name}. Switch output`}>
          <Icon name="device" />
          {output.name}
          <span>{line}</span>
        </button>
      )}
      {/* The timer is this computer's: it does not stop the music another device plays. */}
      {!remote && (
        <Link className="sound-mini-line" to="/settings">
          <Icon name="moon" />
          Sleep timer
          <span>{!sleep || sleep === 'Off' ? 'off' : `stops in ${sleep}`}</span>
        </Link>
      )}
    </section>
  );
}

/* ---------- history ---------- */

function HistoryPanel() {
  const history = useResource('history', (signal) => source.history(signal));
  if (history.status === 'error') {
    return (
      <div className="panel-scroll">
        <ErrorState message={history.error ?? ''} onRetry={history.reload} />
      </div>
    );
  }
  if (history.status === 'loading') {
    return (
      <div className="panel-scroll">
        <RowsSkeleton label="Loading history" rows={5} cover={38} />
      </div>
    );
  }
  const today = history.data?.days[0];
  if (!today) {
    return (
      <div className="panel-scroll">
        <Empty>Nothing played yet. What you listen to shows up here.</Empty>
      </div>
    );
  }
  return (
    <div className="panel-scroll">
      <p className="panel-meta">
        <span>
          {today.label} · {today.summary}
        </span>
        <Link className="text-btn" to="/history">
          All history
        </Link>
      </p>
      <div className="panel-history">
        {today.entries.map((entry) => (
          <TrackRow key={entry.key} trackId={entry.trackId} coverSize={38}>
            <span className="row-note">{entry.outcome || entry.time}</span>
          </TrackRow>
        ))}
      </div>
    </div>
  );
}

/* ---------- the sheet ---------- */

interface SidePanelProps {
  tab: PanelTab;
  onTab: (tab: PanelTab) => void;
  tabs: PanelTab[];
  /** Mini now-playing, transport and seek. Hidden where the main sheet already shows them. */
  showNowPlaying: boolean;
  onClose?: () => void;
}

export function SidePanel({ tab, onTab, tabs, showNowPlaying, onClose }: SidePanelProps) {
  const track = useCurrentTrack();
  const parts = titleParts(track.title);
  const shown = tabs.includes(tab) ? tab : tabs[0];
  useShowsLyrics(shown === 'lyrics');
  return (
    <aside className="sheet side-panel" aria-label="Now playing and queue">
      {showNowPlaying && (
        <>
          <div className="mini">
            <AlbumLink track={track} labelled>
              <Cover id={track.cover} size={72} radius={14} />
            </AlbumLink>
            <div className="mini-text">
              <Link to="/" className="mini-title" title={parts.main !== track.title ? track.title : undefined}>
                {parts.main}
              </Link>
              <span className="mini-by">
                <ArtistWithFeat track={track} feat={parts.feat} version={parts.version.join(' · ')} />
              </span>
            </div>
            <NotForMe variant="icon" />
            <KeepToggle track={track} />
          </div>
          <Transport size={54} />
          <Seek />
        </>
      )}
      <div className="side-panel-tabs">
        <Tabs
          label="Now playing panels"
          stretch
          tabs={tabs.map((id) => ({ id, label: tabLabels[id] }))}
          value={shown}
          onChange={onTab}
        />
        {onClose && (
          <button type="button" className="icon-btn" aria-label="Close panel" onClick={onClose}>
            <Icon name="close" />
          </button>
        )}
      </div>
      {shown === 'queue' && (
        <div className="panel-scroll">
          <QueueList />
        </div>
      )}
      {shown === 'lyrics' && <LyricsView className="lyrics-medium panel-lyrics" />}
      {shown === 'sound' && <SoundPanel />}
      {shown === 'history' && <HistoryPanel />}
    </aside>
  );
}
