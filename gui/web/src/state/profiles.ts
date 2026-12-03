/**
 * Deezer Family profiles: who the player listens as. An account with profiles
 * (the members of a Family plan that share its login) can switch between them;
 * every other account has none and the controls built on this stay hidden.
 *
 * Switching is an account change on the engine: the music stops and the queue
 * is dropped. The window then loads again, so nothing of the previous profile
 * (kept tracks, library, Flow) stays on screen.
 */
import { useEffect, useSyncExternalStore } from 'react';
import { ApiError, api } from '../api/client';
import { isMock } from '../api/config';
import type { Profile } from '../api/types';
import { notify } from './notice';
import { useSession } from './session';

interface ProfilesState {
  list: Profile[];
  /** The profile being switched to; '' when no switch is under way. */
  switching: string;
}

/** `?mock=1`: a made-up family, so the control can be seen without an account. */
const demo: Profile[] = [
  { id: 'p1', name: 'Andrea', picture: '', kid: false, admin: true, current: true },
  { id: 'p2', name: 'Sam', picture: '', kid: false, admin: false, current: false },
  { id: 'p3', name: 'Noa', picture: '', kid: true, admin: false, current: false },
];

let state: ProfilesState = { list: isMock ? demo : [], switching: '' };
/** The account the list was asked for; '' when none was. */
let loadedFor = '';
const listeners = new Set<() => void>();

function set(patch: Partial<ProfilesState>): void {
  state = { ...state, ...patch };
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function load(userId: string): void {
  if (loadedFor === userId) return;
  loadedFor = userId;
  api.profiles().then(
    (list) => {
      if (loadedFor === userId) set({ list });
    },
    () => {
      // Not offered is the safe answer; the next account change asks again.
      if (loadedFor === userId) loadedFor = '';
    },
  );
}

/** Switch to a profile. Resolves when it failed or was not needed; a switch that worked reloads the window. */
export async function chooseProfile(id: string): Promise<void> {
  const target = state.list.find((p) => p.id === id);
  if (!target || target.current || state.switching) return;
  if (isMock) {
    set({ list: state.list.map((p) => ({ ...p, current: p.id === id })) });
    return;
  }
  set({ switching: id });
  try {
    await api.switchProfile(id);
    window.location.reload();
  } catch (error) {
    set({ switching: '' });
    const offline = error instanceof ApiError && (error.unreachable || error.kind === 'network');
    notify(offline ? 'Deezer is not reachable. The profile was not changed.' : `${target.name} could not be opened. The profile was not changed.`);
  }
}

export interface Profiles {
  /** Empty unless the account has profiles to switch between. */
  list: Profile[];
  current: Profile | null;
  switching: string;
}

export function useProfiles(): Profiles {
  const account = useSession((s) => (s.auth?.loggedIn ? s.auth.account : null));
  const device = useSession((s) => s.device);
  // The profiles are the computer's matter: a joined device is not shown them and does not ask.
  const offered = isMock ? !device : !device && account?.family === true;
  const userId = account?.userId ?? '';
  useEffect(() => {
    if (!isMock && offered && userId) load(userId);
  }, [offered, userId]);
  const snapshot = useSyncExternalStore(subscribe, () => state);
  const list = offered && snapshot.list.length > 1 ? snapshot.list : [];
  return { list, current: list.find((p) => p.current) ?? null, switching: snapshot.switching };
}
