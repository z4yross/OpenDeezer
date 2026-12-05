/**
 * Comfy or Discover (docs/flow-modes.md). Each mix keeps its own mode; the Flow screen shows the switch while a
 * saved mix plays and changes that mix, and the mix editor shows it too. Mixes are the computer's: a joined device
 * does not see the switch.
 */
import { useEffect } from 'react';
import type { MixMode } from '../api/types';
import { MIX_MODES, mixMode, playingMix } from '../data/mixes';
import { mixes, useMixes } from '../state/mixes';
import { usePlayer } from '../state/player';
import { useIsDevice } from '../state/session';

/** The two-way control itself. */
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
  return (
    <div className={`tabs mode-switch${compact ? ' is-compact' : ''}`} role="group" aria-label={label}>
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
    </div>
  );
}

/** The switch on Flow: the mode of the saved mix that plays; nothing while none does. */
export function MixModeSwitch({ compact = false }: { compact?: boolean }) {
  const device = useIsDevice();
  const source = usePlayer((s) => s.source);
  const saved = useMixes((s) => s.data.mixes);
  const playing = useMixes((s) => s.data.playing);
  useEffect(() => {
    if (!device) mixes.ensure();
  }, [device]);
  if (device) return null;
  const mix = playingMix(saved, source, playing);
  if (!mix) return null;
  return <ModeChoice value={mixMode(mix)} onChange={(mode) => mixes.setMode(mix, mode)} label={`How ${mix.name} plays`} compact={compact} />;
}
