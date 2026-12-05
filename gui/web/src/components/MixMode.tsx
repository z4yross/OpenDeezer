/**
 * Comfy or Discover (docs/flow-modes.md). Each mix keeps its own mode; the Flow screen shows the switch while a
 * saved mix plays and changes that mix, and the mix editor shows it too. Mixes are the computer's: a joined device
 * does not see the switch.
 */
import { useEffect, useId } from 'react';
import type { MixMode } from '../api/types';
import { MIX_MODES, mixMode, playingMix } from '../data/mixes';
import { mixes, useMixes } from '../state/mixes';
import { usePlayer } from '../state/player';
import { useIsDevice } from '../state/session';

/** The two-way control itself. What the chosen mode does is its description, for screen readers too. */
export function ModeChoice({
  value,
  onChange,
  label,
  compact = false,
}: {
  value: MixMode;
  onChange: (mode: MixMode) => void;
  label: string;
  compact?: boolean;
}) {
  const hintId = useId();
  const hint = MIX_MODES.find((m) => m.mode === value)?.hint ?? '';
  return (
    <div className={`tabs mode-switch${compact ? ' is-compact' : ''}`} role="group" aria-label={label} aria-describedby={hintId}>
      {MIX_MODES.map((m) => {
        const on = value === m.mode;
        return (
          <button
            key={m.mode}
            type="button"
            className={on ? 'is-on' : undefined}
            aria-pressed={on}
            title={m.hint}
            onClick={() => {
              if (!on) onChange(m.mode);
            }}
          >
            {m.label}
          </button>
        );
      })}
      <span id={hintId} className="state-sr">
        {hint}
      </span>
    </div>
  );
}

/** The switch on Flow: the mode of the saved mix the queue plays (by its id); nothing while none does. */
export function MixModeSwitch({ compact = false }: { compact?: boolean }) {
  const device = useIsDevice();
  const queueMixId = usePlayer((s) => s.mixId);
  const saved = useMixes((s) => s.data.mixes);
  const playing = useMixes((s) => s.data.playing);
  useEffect(() => {
    if (!device) mixes.ensure();
  }, [device]);
  if (device) return null;
  const mix = playingMix(saved, queueMixId, playing);
  if (!mix) return null;
  return <ModeChoice value={mixMode(mix)} onChange={(mode) => mixes.setMode(mix, mode)} label={`How ${mix.name} plays`} compact={compact} />;
}
