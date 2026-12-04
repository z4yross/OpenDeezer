import type { CSSProperties } from 'react';
import { EPISODE_SKIP_S, formatClock, percent } from '../data/format';
import { player, skipBy, useDuration, useIsEpisode, usePlayer } from '../state/player';
import { Icon, SkipIcon } from './Icon';

interface TransportProps {
  /** Diameter of the play button. Skip buttons scale with it. */
  size?: number;
}

/** Back or forward a few seconds in an episode. */
export function SkipButton({ forward, size = 24 }: { forward: boolean; size?: number }) {
  return (
    <button
      type="button"
      className="icon-btn skip-btn"
      aria-label={`${forward ? 'Forward' : 'Back'} ${EPISODE_SKIP_S} seconds`}
      title={`${forward ? 'Forward' : 'Back'} ${EPISODE_SKIP_S} s (${forward ? 'L' : 'J'})`}
      onClick={() => skipBy(forward ? EPISODE_SKIP_S : -EPISODE_SKIP_S)}
    >
      <SkipIcon forward={forward} seconds={EPISODE_SKIP_S} size={size} />
    </button>
  );
}

export function Transport({ size = 54 }: TransportProps) {
  const playing = usePlayer((s) => s.playing);
  const shuffle = usePlayer((s) => s.shuffle);
  const repeat = usePlayer((s) => s.repeat);
  const repeatMode = usePlayer((s) => s.repeatMode);
  // Shuffle and repeat mean nothing in an episode: its ends hold the skips instead.
  const episode = useIsEpisode();
  const skip = size >= 64 ? 30 : 26;
  return (
    <div className="transport" role="group" aria-label="Playback">
      {episode ? (
        <SkipButton forward={false} size={skip - 2} />
      ) : (
        <button type="button" className={`icon-btn mode${shuffle ? ' is-on' : ''}`} aria-pressed={shuffle} aria-label="Shuffle" onClick={player.toggleShuffle}>
          <Icon name="shuffle" />
        </button>
      )}
      <button type="button" className="icon-btn" aria-label="Previous track" onClick={player.prev}>
        <Icon name="prev" size={skip} />
      </button>
      <button
        type="button"
        className="play-btn"
        style={{ width: size, height: size }}
        aria-label={playing ? 'Pause' : 'Play'}
        onClick={player.toggle}
      >
        <Icon name={playing ? 'pause' : 'play'} size={Math.round(size * 0.44)} />
      </button>
      <button type="button" className="icon-btn" aria-label="Next track" onClick={player.next}>
        <Icon name="next" size={skip} />
      </button>
      {episode ? (
        <SkipButton forward size={skip - 2} />
      ) : (
        <button
          type="button"
          className={`icon-btn mode${repeat ? ' is-on' : ''}`}
          aria-pressed={repeat}
          aria-label={repeatMode === 'all' ? 'Repeat the queue' : 'Repeat this track'}
          onClick={player.toggleRepeat}
        >
          <Icon name="repeat" />
        </button>
      )}
    </div>
  );
}

export function Seek() {
  const duration = useDuration();
  // Whole seconds: the readout and the slider move once a second, whatever the clock behind them does.
  const position = usePlayer((s) => Math.floor(s.position));
  return (
    <div className="seek-row">
      <span>{formatClock(position)}</span>
      <input
        className="range"
        type="range"
        min={0}
        max={Math.max(1, Math.floor(duration))}
        step={1}
        value={Math.min(position, Math.max(1, Math.floor(duration)))}
        disabled={duration <= 0}
        aria-label="Seek"
        aria-valuetext={`${formatClock(position)} of ${formatClock(duration)}`}
        style={{ '--pct': percent(position, duration) } as CSSProperties}
        onChange={(e) => player.seek(Number(e.target.value))}
      />
      <span>{formatClock(duration)}</span>
    </div>
  );
}

export function VolumeSlider({ className }: { className?: string }) {
  const volume = usePlayer((s) => s.volume);
  return (
    <input
      className={`range range-thin${className ? ` ${className}` : ''}`}
      type="range"
      min={0}
      max={100}
      value={Math.round(volume * 100)}
      aria-label="Volume"
      style={{ '--pct': `${volume * 100}%` } as CSSProperties}
      onChange={(e) => player.setVolume(Number(e.target.value) / 100)}
    />
  );
}
