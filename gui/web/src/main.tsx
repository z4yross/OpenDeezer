import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { apiBase, engineOnly, fallBackToMock, isMock } from './api/config';
import { startDesktopShell } from './desktop/shell';
import { startScale } from './scale';
import { SPLASH_MAX_MS, hideSplash } from './splash';
import { ApiError, createHttp } from './api/http';
import './entry';
import './styles/fonts.css';
import './styles/tokens.css';
import './styles/base.css';
import './styles/shell.css';
import './styles/screens.css';
import './styles/poster.css';
import './styles/states.css';
import './styles/skeleton.css';
import './styles/remote.css';
import './styles/output.css';
import './styles/mixes.css';
import './styles/desktop.css';

/** How long the dev server waits for the engine before showing the demo data. */
const PROBE_MS = 2500;

/**
 * Dev server only: with no engine behind `/api`, show the demo data so a
 * design session always has an app to look at. A build never does this; it
 * shows "engine not reachable" (see state/session.ts). `?mock=0` opts out.
 */
async function devFallback(): Promise<void> {
  // MODE is checked as well: a shell with NODE_ENV=production makes Vite report DEV as false while serving.
  const serving = import.meta.env.DEV || import.meta.env.MODE === 'development';
  if (!serving || isMock || engineOnly) return;
  const http = createHttp(apiBase, (url, init) => fetch(url, init));
  try {
    await http.request('/state', { signal: AbortSignal.timeout(PROBE_MS) });
  } catch (error) {
    // An engine that answers, even with a refusal (a phone that has not joined), is an engine.
    if (error instanceof ApiError && !error.unreachable) return;
    fallBackToMock();
    console.info('[opendeezer] No engine answered on /api: showing the demo data. Add ?mock=0 to see the real "not reachable" state.');
  }
}

async function start(): Promise<void> {
  // The splash never outstays a start that went wrong: App takes it away as soon as there is something to show.
  window.setTimeout(hideSplash, SPLASH_MAX_MS);
  // Before anything is drawn: a big screen gets the whole UI zoomed (see scale.ts).
  startScale();
  await devFallback();
  // After the demo data is settled: the demo never gets the desktop window's frame.
  startDesktopShell();
  const root = createRoot(document.getElementById('root')!);

  // Loaded only now: these modules pick the demo or the engine implementation as they load. The app first, and
  // alone, so the modules are always evaluated in the same order: once, an import cycle through state/player let
  // a parallel load of playerMock run player.ts before mockPlayer existed, and the app never came up. The modules
  // have no cycle now; the fixed order keeps a new one from turning into a start that fails only sometimes.
  const { App } = await import('./App');
  const [{ session }, { startMockPlayer }] = await Promise.all([import('./state/session'), import('./state/playerMock')]);
  if (isMock) startMockPlayer();
  else session.start();

  root.render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}

void start();
