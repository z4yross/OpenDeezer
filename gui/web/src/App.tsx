import { useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { Backdrop, backdropWords, visibleInks } from './components/Backdrop';
import type { BackdropContent } from './components/Backdrop';
import { isMock } from './api/config';
import { LyricsSheet, SidePanel, SoundMini } from './components/panels';
import type { PanelTab } from './components/panels';
import { Dock, MiniPlayer, MobileBar, MobileHeader, SEARCH_INPUT_ID, ShellContext, TopBar, parentOf } from './components/shell';
import { InviteDialog } from './components/Invite';
import { Notice } from './components/states';
import { VideoStage } from './components/VideoStage';
import { WindowChrome } from './components/WindowChrome';
import { IDLE_INKS } from './cover/inks';
import { useSettledInks } from './cover/sample';
import { useBreakpoint } from './hooks';
import { Link, closePanelEntry, goBack, navigate, openPanelEntry, usePanelEntry, useRoute } from './router';
import type { Route } from './router';
import { Album } from './screens/Album';
import { Artist } from './screens/Artist';
import { Flow } from './screens/Flow';
import { Home } from './screens/Home';
import { Mixes } from './screens/Mixes';
import { Charts, Downloads, History, Kept, Lyrics, More } from './screens/Library';
import { Podcasts } from './screens/Podcasts';
import { Connecting, Login, Unreachable } from './screens/Login';
import { Joining, Outside } from './screens/Join';
import { Remote } from './screens/Remote';
import { RemoteSignedOut } from './screens/RemoteSignedOut';
import { Search } from './screens/Search';
import { Settings } from './screens/Settings';
import { TunedOut } from './screens/TunedOut';
import { getTrack } from './data/catalog';
import { EPISODE_SKIP_S } from './data/format';
import { player, setQueueOpener, skipBy, useCurrentTrack, usePlayer } from './state/player';
import { useSession } from './state/session';
import { applyPhoneFx } from './phoneFx';
import { hideSplash, splashCanLeave } from './splash';

const loginBackdrop: BackdropContent = {
  id: 'login',
  words: ['Nothing', 'Playing', 'Yet'],
  inks: IDLE_INKS,
};

/** Screens of the computer's own window. A joined device has no use for them: the engine refuses what they ask for. */
const computerOnly = ['history', 'downloads', 'remote', 'tuned-out', 'mixes'];

/** The Remote screen, also under the address it had as "Phone & party". */
const isRemoteRoute = (route: Route): boolean => route.segments[0] === 'remote' || route.segments[0] === 'party';

function screenFor(route: Route, device: boolean): { name: string; node: ReactNode } {
  const [first, arg] = route.segments;
  const named = first === 'party' ? 'remote' : first;
  const head = device && named !== undefined && computerOnly.includes(named) ? 'home' : named;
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
    case 'tuned-out':
      return { name: 'tuned-out', node: <TunedOut /> };
    case 'mixes':
      return { name: 'mixes', node: <Mixes id={arg} fromSuggestion={route.query.get('from') === 'suggestion'} /> };
    case 'remote':
      return { name: 'remote', node: <Remote /> };
    case 'more':
      return { name: 'more', node: <More /> };
    default:
      return { name: 'home', node: <Home /> };
  }
}

function isTyping(target: EventTarget | null): boolean {
  return target instanceof HTMLElement && target.closest('input, textarea, select, [contenteditable]') !== null;
}

/** J or L, or Shift with Left or Right. Called only when no other modifier is held. */
function isEpisodeSkipKey(event: KeyboardEvent): boolean {
  if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') return event.shiftKey;
  return !event.shiftKey && (event.key === 'j' || event.key === 'l');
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
      } else if (isEpisodeSkipKey(event) && getTrack(player.getState().currentId).kind === 'episode') {
        // J and L (or Shift with an arrow), as in most players: a few seconds back or forward in an episode.
        event.preventDefault();
        const forward = event.key === 'l' || event.key === 'ArrowRight';
        skipBy(forward ? EPISODE_SKIP_S : -EPISODE_SKIP_S);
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
  // The phone layout swaps a few GPU-heavy effects for cheaper ones (see phoneFx.ts).
  useEffect(() => applyPhoneFx(bp === 'mobile'), [bp]);
  const track = useCurrentTrack();
  const playing = usePlayer((s) => s.playing);
  const phase = useSession((s) => s.phase);
  const loggedIn = useSession((s) => s.auth?.loggedIn ?? false);
  const auth = useSession((s) => s.auth);
  const device = useSession((s) => s.device);
  const settled = useSettledInks(track);
  const [panelTab, setPanelTab] = useState<PanelTab>('queue');
  // The panel that covers the main sheet on narrow layouts is a history entry: back closes it.
  const panelOpen = usePanelEntry();

  useGlobalKeys(route, bp === 'mobile');

  // The start-up splash (index.html) stays until the engine has answered; the screens draw their own skeletons from there.
  useEffect(() => {
    if (splashCanLeave(phase, auth)) hideSplash();
  }, [phase, auth]);

  // Old addresses (#/party, #/party/phone) land on the screen that replaced them.
  useEffect(() => {
    if (route.segments[0] === 'party') navigate('/remote', { replace: true });
  }, [route]);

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

  // The notice after a guest's request offers the queue (state/player.ts).
  useEffect(() => {
    setQueueOpener(() => shell.openPanel('queue'));
    return () => setQueueOpener(null);
  }, [shell]);

  const trackBackdrop = useMemo<BackdropContent>(
    () => ({ id: settled.track.id || 'idle', words: backdropWords(settled.track.title), inks: visibleInks(settled.inks) }),
    [settled],
  );

  // Before the shell: no engine yet, no engine at all, a device that is joining or is not in, or no Deezer session.
  const gate =
    phase === 'connecting' ? (
      <Connecting />
    ) : phase === 'unreachable' ? (
      <Unreachable />
    ) : phase === 'joining' ? (
      <Joining />
    ) : phase === 'outside' ? (
      <Outside />
    ) : phase === 'ready' && !loggedIn ? (
      // A joined device never gets the sign-in form: the account is the computer's matter.
      device ? (
        <RemoteSignedOut />
      ) : (
        <Login />
      )
    ) : null;

  // Remote does not need the Deezer account: the link and the other apps can be set up while
  // signed out, so the computer's window reaches the screen from its sign-in screen.
  const signedOut = phase === 'ready' && !loggedIn && !device;
  if (signedOut && isRemoteRoute(route)) {
    return (
      <>
        <Backdrop content={loginBackdrop} />
        <div className="solo pp-solo">
          <main className="sheet main-sheet">
            <Link to="/" className="text-btn pp-back">
              Back to sign-in
            </Link>
            <Remote />
          </main>
        </div>
        <WindowChrome controls />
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
            <Link to="/remote" className="pp-gate-link">
              Remote
            </Link>
          )}
        </div>
        <WindowChrome controls />
        <Notice />
      </>
    );
  }

  const screen = screenFor(route, device);
  const onFlow = screen.name === 'flow';
  const overlay = bp === 'mobile' || bp === 'compact';
  const showPanelInstead = overlay && panelOpen;
  // The listening history is kept by the computer, for its own window.
  const allTabs: PanelTab[] = device ? ['queue', 'lyrics', 'sound'] : ['queue', 'lyrics', 'sound', 'history'];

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
              tabs={bp === 'large' ? (device ? ['queue'] : ['queue', 'history']) : allTabs}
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
      <WindowChrome controls={bp === 'mobile'} />
      <InviteDialog />
      <VideoStage />
      <Notice />
    </ShellContext.Provider>
  );
}
