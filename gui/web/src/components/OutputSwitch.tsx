/**
 * Where the music comes out: the computer (this browser is its remote) or
 * this browser itself. One control, remembered per browser.
 */
import { isMock } from '../api/config';
import { switchOutput, useOutputMode, useOutputNote, usePlayer } from '../state/player';
import type { OutputMode } from '../state/player';
import { useControlled } from '../state/connect';
import { useSession } from '../state/session';
import { ConnectDevices } from './Connect';
import { Icon } from './Icon';

/** "This phone" on a joined device (and in the demo, which shows the phone's view); a desktop browser otherwise. */
export function useLocalName(): string {
  const device = useSession((s) => s.device);
  return device || isMock ? 'This phone' : 'This browser';
}

/** One line under the switch: who is playing, or what the browser player is waiting for. */
function useOutputLine(local: string): string {
  const mode = useOutputMode();
  const note = useOutputNote();
  const playing = usePlayer((s) => s.playing);
  const idle = usePlayer((s) => s.currentId === '');
  const remote = useControlled();
  const where = remote ? remote.name : mode === 'local' ? local.toLowerCase() : 'the computer';
  if (mode === 'local' && note && !remote) return note;
  if (idle) return `Music will play on ${where}.`;
  return playing ? `Playing on ${where}.` : `Paused on ${where}.`;
}

/**
 * The switch is for a device that is not the computer: a phone or tablet that joined (and the demo, which shows
 * the phone's view). In the computer's own window "this browser" is the same speakers, so there is nothing
 * to choose; it only stays if that window was somehow left in browser mode, as the way back.
 */
export function useCanSwitchOutput(): boolean {
  const device = useSession((s) => s.device);
  const mode = useOutputMode();
  return device || isMock || mode === 'local';
}

export function OutputSwitch({ className }: { className?: string }) {
  const mode = useOutputMode();
  const local = useLocalName();
  const line = useOutputLine(local);
  const shown = useCanSwitchOutput();
  // The owner's other devices (Connect) come under it, or alone where there is no switch.
  if (!shown) return <ConnectDevices />;
  const options: { id: OutputMode; label: string; icon: 'device' | 'phone' }[] = [
    { id: 'engine', label: 'Computer', icon: 'device' },
    { id: 'local', label: local, icon: 'phone' },
  ];
  return (
    <div className={`out${className ? ` ${className}` : ''}`}>
      <div className="out-switch" role="radiogroup" aria-label="Play on">
        {options.map((o) => (
          <button
            key={o.id}
            type="button"
            role="radio"
            aria-checked={o.id === mode}
            className={o.id === mode ? 'is-on' : undefined}
            onClick={() => switchOutput(o.id)}
          >
            <Icon name={o.icon} />
            {o.label}
          </button>
        ))}
      </div>
      <p className="out-line" role="status">
        {line}
      </p>
      <ConnectDevices />
    </div>
  );
}
