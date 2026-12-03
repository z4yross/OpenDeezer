/** The desktop window's own frame: the drag handle at the top and the window buttons (see desktop/shell.ts). */
import { desktopWindow, inDesktopShell, useMaximised, useSeeThrough } from '../desktop/shell';
import { seeThroughAvailable, setSeeThrough } from '../desktop/seeThrough';
import { Icon } from './Icon';

/**
 * Transparent mode on and off (desktop/seeThrough.ts); how much of the background is left is set
 * in Settings > Window.
 */
function SeeThroughButton() {
  const { on } = useSeeThrough();
  const label = on ? 'Turn off transparent window' : 'Transparent window';
  return (
    <button
      type="button"
      className="chip is-icon win-btn win-see-through"
      aria-pressed={on}
      aria-label="Transparent window"
      title={label}
      onClick={() => setSeeThrough({ on: !on })}
    >
      <Icon name="seeThrough" size={16} />
    </button>
  );
}

/**
 * Transparent mode, minimise, maximise (restore when maximised) and close. At the end of the top bar, or, where there
 * is no top bar (a phone-width window, the sign-in screens), floating in the window's top right corner.
 */
export function WindowControls({ floating = false }: { floating?: boolean }) {
  const maximised = useMaximised();
  if (!inDesktopShell()) return null;
  return (
    <div className={`win-controls${floating ? ' is-floating' : ''}`} role="group" aria-label="Window">
      {seeThroughAvailable() && <SeeThroughButton />}
      <button type="button" className="chip is-icon win-btn" aria-label="Minimise" title="Minimise" onClick={desktopWindow.minimise}>
        <Icon name="minimise" size={16} />
      </button>
      <button
        type="button"
        className="chip is-icon win-btn"
        aria-label={maximised ? 'Restore' : 'Maximise'}
        title={maximised ? 'Restore' : 'Maximise'}
        onClick={desktopWindow.toggleMaximise}
      >
        <Icon name={maximised ? 'restore' : 'maximise'} size={16} />
      </button>
      <button type="button" className="chip is-icon win-btn win-close" aria-label="Close" title="Close" onClick={desktopWindow.close}>
        <Icon name="close" size={16} />
      </button>
    </div>
  );
}

/**
 * The strip above the sheets that moves the window, with a small handle in its middle so it can be
 * found. Double-clicking it maximises or restores. With `controls`, the window buttons float in it.
 */
export function WindowChrome({ controls = false }: { controls?: boolean }) {
  if (!inDesktopShell()) return null;
  return (
    <>
      <div className="win-strip" title="Drag to move the window. Double-click to maximise or restore">
        <span className="win-handle" />
      </div>
      {controls && <WindowControls floating />}
    </>
  );
}
