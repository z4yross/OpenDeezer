/**
 * Top bar chip for the sleep timer: it says what it is, shows the time left
 * while a timer runs, and opens a small menu to start or cancel one.
 */
import { useEffect, useId, useRef, useState } from 'react';
import { player, usePlayer } from '../state/player';
import { Icon } from './Icon';

const steps = [15, 30, 45, 60, 90];

export function SleepChip() {
  const sleep = usePlayer((s) => s.sleep);
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const off = sleep === 'Off';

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

  const pick = (minutes: number) => {
    player.setSleep(minutes);
    setOpen(false);
  };

  return (
    <div className="chip-pop status-wide" ref={root}>
      <button
        type="button"
        className={`chip${off ? '' : ' is-on'}`}
        aria-haspopup="true"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={off ? 'Sleep timer: off. Set a sleep timer' : `Sleep timer: music stops in ${sleep}. Change it`}
        title="Sleep timer: stop the music after a while"
        onClick={() => setOpen((v) => !v)}
      >
        <Icon name="moon" />
        {off ? 'Sleep' : sleep}
      </button>
      {open && (
        <div className="sheet chip-menu" id={menuId} role="group" aria-label="Sleep timer">
          <p className="chip-menu-note">Stop the music after</p>
          {steps.map((m) => (
            <button key={m} type="button" onClick={() => pick(m)}>
              <b>{m} min</b>
            </button>
          ))}
          {!off && (
            <button type="button" onClick={() => pick(0)}>
              <b>Turn off</b>
              <small>{sleep} left</small>
            </button>
          )}
        </div>
      )}
    </div>
  );
}
