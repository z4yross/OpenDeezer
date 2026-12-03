import { useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { Backdrop, backdropWords, visibleInks } from './components/Backdrop';
import type { BackdropContent } from './components/Backdrop';
import { isMock } from './api/config';
import { LyricsSheet, SidePanel, SoundMini } from './components/panels';
import type { PanelTab } from './components/panels';
import { Dock, MiniPlayer, MobileBar, MobileHeader, SEARCH_INPUT_ID, ShellContext, TopBar, parentOf } from './components/shell';
import { Notice } from './components/states';
import { IDLE_INKS } from './cover/inks';
import { useSettledInks } from './cover/sample';
import { useBreakpoint } from './hooks';
import { Link, closePanelEntry, goBack, navigate, openPanelEntry, usePanelEntry, useRoute } from './router';
import type { Route } from './router';
import { Album } from './screens/Album';
import { Artist } from './screens/Artist';
import { Flow } from './screens/Flow';
import { Home } from './screens/Home';
import { Charts, Downloads, History, Kept, Lyrics, More } from './screens/Library';
import { Podcasts } from './screens/Podcasts';
import { Connecting, Login, Unreachable } from './screens/Login';
import { Guest } from './screens/Guest';
import { Pair } from './screens/Pair';
import { RemoteSignedOut } from './screens/RemoteSignedOut';
import { Party } from './screens/Party';
import { Search } from './screens/Search';
import { Settings } from './screens/Settings';
import { player, useCurrentTrack, usePlayer } from './state/player';
import { useSession } from './state/session';

const loginBackdrop: BackdropContent = {
  id: 'login',
  words: ['Nothing', 'Playing', 'Yet'],
  inks: IDLE_INKS,
};

function screenFor(route: Route): { name: string; node: ReactNode } {
  const [head, arg] = route.segments;
  switch (head) {
    case undefined:
      return { name: 'flow', node: <Flow /> };
    case 'home':
      return { name: 'home', node: <Home /> };
    case 'search':
      return { name: 'search', node: <Search route={route} /> };
    case 'kept':
      return { name: 'kept', node: <Kept tab={arg} /> };
    case 'album':
      return { name: 'album', node: <Album id={arg ?? ''} /> };
    case 'playlist':
      // A playlist page is the album sheet with another list in it.
      return { name: 'album', node: <Album id={arg ?? ''} kind="playlist" /> };
    case 'artist':
      return { name: 'artist', node: <Artist id={arg ?? ''} /> };
    case 'charts':
      return { name: 'charts', node: <Charts /> };
    case 'podcasts':
      return { name: 'podcasts', node: <Podcasts id={arg} /> };
    case 'history':
      return { name: 'history', node: <History /> };
    case 'downloads':
      return { name: 'downloads', node: <Downloads /> };
    case 'settings':
      return { name: 'settings', node: <Settings /> };
    case 'lyrics':
      return { name: 'lyrics', node: <Lyrics /> };
    case 'party':
      return { name: 'party', node: <Party tab={arg} /> };
    case 'more':
      return { name: 'more', node: <More /> };
    default:
      return { name: 'home', node: <Home /> };
  }
}

function isTyping(target: EventTarget | null): boolean {
  return target instanceof HTMLElement && target.closest('input, textarea, select, [contenteditable]') !== null;
}

function useGlobalKeys(route: Route, mobile: boolean): void {
  useEffect(() => {
    const back = () => goBack(parentOf(route, mobile));
    const onKey = (event: KeyboardEvent) => {
      // Alt+Left and Alt+Right, as in a browser. Handled here so they also work in the desktop window.
      if (event.altKey && !event.ctrlKey && !event.metaKey && (event.key === 'ArrowLeft' || event.key === 'ArrowRight')) {
        event.preventDefault();
        if (event.key === 'ArrowLeft') back();
        else window.history.forward();
        return;
      }
      if (event.ctrlKey || event.metaKey || event.altKey) return;
      if (isTyping(event.target)) return;
      if (event.key === 'Escape' && !event.defaultPrevented) {
        // Escape leaves what covers the screen: the now-playing panel on narrow layouts, or the lyrics.
        if (window.history.state?.panel) closePanelEntry();
        else if (route.segments[0] === 'lyrics') back();
        return;
      }
      if (event.key === ' ' || event.code === 'Space') {
        // Space on a focused button or link keeps its normal meaning.
        if (event.target instanceof HTMLElement && event.target.closest('button, a, [role="tab"], [role="switch"]')) return;
        event.preventDefault();
        player.toggle();
      } else if (event.key === '/') {
        event.preventDefault();
        // The field is in the top bar on every screen; only Flow on a phone has none until Search opens.
        const field = document.getElementById(SEARCH_INPUT_ID);
        if (field) field.focus();
        else {
          navigate('/search');
          window.setTimeout(() => document.getElementById(SEARCH_INPUT_ID)?.focus(), 60);
        }
      }
    };
    // The mouse's back and forward buttons. The default is cancelled so a browser does not step twice.
    const onMouse = (event: MouseEvent) => {
      if (event.button !== 3 && event.button !== 4) return;
      event.preventDefault();
      if (event.button === 3) back();
      else window.history.forward();
    };
    window.addEventListener('keydown', onKey);
    window.addEventListener('mouseup', onMouse);
    return () => {
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('mouseup', onMouse);
    };
  }, [route, mobile]);
}

export function App() {
  const route = useRoute();
  const bp = useBreakpoint();
  const track = useCurrentTrack();
  const playing = usePlayer((s) => s.playing);
  const phase = useSession((s) => s.phase);
  const loggedIn = useSession((s) => s.auth?.loggedIn ?? false);
  const paired = useSession((s) => s.paired);
  const settled = useSettledInks(track);
  const [panelTab, setPanelTab] = useState<PanelTab>('queue');
  // The panel that covers the main sheet on narrow layouts is a history entry: back closes it.
  const panelOpen = usePanelEntry();

  useGlobalKeys(route, bp === 'mobile');

  // The position runs on a timer between engine reports (in the demo, the timer is all there is).
  useEffect(() => {
    if (!playing) return;
    const timer = window.setInterval(player.tick, player.tickMs);
    return () => window.clearInterval(timer);
  }, [playing]);

  // Sheets re-tint from the playing cover. The custom properties animate (see tokens.css).
  // `settled` changes once per track, when the inks of its cover are known.
  useEffect(() => {
    const root = document.documentElement;
    visibleInks(settled.inks).forEach((ink, i) => root.style.setProperty(`--ink-${i + 1}`, ink));
  }, [settled]);

  const shell = useMemo(
    () => ({
      openPanel: (tab: PanelTab) => {
        setPanelTab(tab);
        openPanelEntry();
      },
    }),
    [],
  );

  const trackBackdrop = useMemo<BackdropContent>(
    () => ({ id: settled.track.id || 'idle', words: backdropWords(settled.track.title), inks: visibleInks(settled.inks) }),
    [settled],
  );

  // Before the shell: no engine yet, no engine at all, a phone that is not paired, or no Deezer session.
  const gate =
    phase === 'connecting' ? (
      <Connecting />
    ) : phase === 'unreachable' ? (
      <Unreachable />
    ) : phase === 'unpaired' ? (
      <Pair />
    ) : phase === 'ready' && !loggedIn ? (
      // A paired phone never gets the ARL form: the cookie would cross the Wi-Fi unencrypted.
      paired ? (
        <RemoteSignedOut />
      ) : (
        <Login />
      )
    ) : null;

  // Phone & party does not need the Deezer account: pairing a phone (which can then sign in) and
  // setting a party up work while signed out, so the screen is reachable from the sign-in screen.
  const signedOut = phase === 'ready' && !loggedIn;
  if (signedOut && route.segments[0] === 'party') {
    return (
      <>
        <Backdrop content={loginBackdrop} />
        <div className="solo pp-solo">
          <main className="sheet main-sheet">
            <Link to="/" className="text-btn pp-back">
              Back to sign-in
            </Link>
            <Party tab={route.segments[1]} />
          </main>
        </div>
        <Notice />
      </>
    );
  }

  if (gate || (isMock && route.path === '/login')) {
    return (
      <>
        <Backdrop content={loginBackdrop} />
        <div className="solo">
          {gate ?? <Login />}
          {signedOut && (
            <Link to="/party" className="pp-gate-link">
              Phone &amp; party
            </Link>
          )}
        </div>
        <Notice />
      </>
    );
  }

  // Demo only: the guest page as a friend's phone shows it. With an engine it lives at /join.
  if (isMock && route.path === '/party/guest') return <Guest />;

  const screen = screenFor(route);
  const onFlow = screen.name === 'flow';
  const overlay = bp === 'mobile' || bp === 'compact';
  const showPanelInstead = overlay && panelOpen;
  const allTabs: PanelTab[] = ['queue', 'lyrics', 'sound', 'history'];

  const main = (
    <main className={`sheet main-sheet screen-${screen.name}`} key="main">
      {bp === 'mobile' && !onFlow && <MobileHeader route={route} />}
      {screen.node}
    </main>
  );

  return (
    <ShellContext.Provider value={shell}>
      <Backdrop content={trackBackdrop} />
      <div className="app" data-bp={bp} data-screen={screen.name}>
        {bp !== 'mobile' && <TopBar route={route} />}

        {showPanelInstead ? (
          <SidePanel tab={panelTab} onTab={setPanelTab} tabs={allTabs} showNowPlaying={false} onClose={closePanelEntry} />
        ) : (
          main
        )}

        {bp === 'large' && <LyricsSheet />}

        {!overlay && (
          <div className="side">
            <SidePanel
              tab={panelTab}
              onTab={setPanelTab}
              tabs={bp === 'large' ? ['queue', 'history'] : allTabs}
              showNowPlaying={!onFlow}
            />
            {bp === 'large' && <SoundMini />}
          </div>
        )}

        {overlay && (bp === 'compact' || !onFlow || panelOpen) && (
          <MiniPlayer
            withQueue={bp === 'compact'}
            queueOpen={panelOpen}
            onQueue={panelOpen ? closePanelEntry : openPanelEntry}
          />
        )}

        {bp === 'mobile' ? <MobileBar route={route} /> : <Dock route={route} />}
      </div>
      <Notice />
    </ShellContext.Provider>
  );
}
