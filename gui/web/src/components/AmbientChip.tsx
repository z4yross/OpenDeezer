/**
 * Top bar chip for the ambient lights: one tap puts the colours of the cover
 * on the Home Assistant lights, another puts the lights back. It only shows
 * while Home Assistant is running to drive them; Settings › Account has the
 * same switch with a word on how to set it up.
 */
import { showAmbientChip } from '../data/ambient';
import { setAmbient, useAmbient } from '../state/ambient';
import { Icon } from './Icon';

export function AmbientChip() {
  const status = useAmbient((v) => v.status);
  const connected = useAmbient((v) => v.connected);
  if (!status || !showAmbientChip({ status, connected })) return null;
  const on = status.enabled;
  return (
    <button
      type="button"
      className={`chip has-label status-wide${on ? ' is-on' : ''}`}
      aria-pressed={on}
      aria-label={on ? 'Ambient lights: on. Put the lights back' : 'Ambient lights: off. Light the room with the cover'}
      title="Ambient lights: your Home Assistant lights take the colours of the cover"
      onClick={() => setAmbient(!on)}
    >
      <Icon name="bulb" />
      <span className="chip-label">Lights</span>
    </button>
  );
}
