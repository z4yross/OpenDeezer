/**
 * Top bar chip for the stream quality. It shows the format of what is playing
 * (or the chosen quality when nothing plays) and opens a small menu to pick
 * the quality, the same setting as Settings > Playback > Quality.
 */
import { useEffect, useId, useRef, useState } from 'react';
import { player, usePlayer } from '../state/player';
import { useIsDevice } from '../state/session';

const names = ['MP3 128', 'MP3 320', 'FLAC'];
const hints = ['Smallest, uses the least data', 'High quality MP3', 'Lossless, falls back to MP3 320 when a track has no FLAC'];

export function QualityChip() {
  const format = usePlayer((s) => s.format);
  const settings = usePlayer((s) => s.settings);
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const device = useIsDevice();

  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (root.current && !root.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);

  const chosen = names[settings.quality] ?? String(settings.quality);
  const label = format || chosen;
  // One step only: nothing to choose (a free account, or settings not loaded yet). A joined device
  // sees the format and leaves the choice to the computer.
  const canPick = settings.qualities.length > 1 && !device;

  if (!canPick) {
    return format ? (
      <span className="chip status-wide" title="Format of the stream that is playing">
        {format}
      </span>
    ) : null;
  }

  return (
    <div className="chip-pop status-wide" ref={root}>
      <button
        type="button"
        className={`chip${open ? ' is-open' : ''}`}
        aria-haspopup="true"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={`Quality: ${label}. Change quality`}
        title="Stream quality"
        onClick={() => setOpen((v) => !v)}
      >
        {label}
      </button>
      {open && (
        <div className="sheet chip-menu" id={menuId} role="radiogroup" aria-label="Stream quality">
          {settings.qualities.map((q) => (
            <button
              key={q}
              type="button"
              role="radio"
              aria-checked={q === settings.quality}
              className={q === settings.quality ? 'is-on' : undefined}
              onClick={() => {
                if (q !== settings.quality) player.updateSettings({ quality: q });
                setOpen(false);
              }}
            >
              <b>{names[q] ?? String(q)}</b>
              <small>{hints[q] ?? ''}</small>
            </button>
          ))}
          <p className="chip-menu-note">Applies from the next track.</p>
        </div>
      )}
    </div>
  );
}
