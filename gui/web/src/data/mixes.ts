/** The varied Flow: wording and the editor's draft, kept apart from React so they can be tested. */
import type { ApiMix, ApiMixLane, ApiMixPlaying, ApiMixProfile, ApiMixSeed, ApiPrivate, ApiSpotifyStatus, MixMode } from '../api/types';

/** Limits the engine enforces too (internal/flowmix). */
export const MAX_LANES = 100;
export const MAX_SEEDS = 50;
export const MAX_NAME = 80;
export const MAX_LABEL = 40;
export const WEIGHTS = [1, 2, 3] as const;

/** What the editor works on: a mix without its id and dates. */
export interface MixDraft {
  name: string;
  lanes: ApiMixLane[];
  learn: boolean;
  mode: MixMode;
}

export const emptyDraft = (): MixDraft => ({ name: '', lanes: [{ kind: 'flow', label: 'My Flow' }], learn: true, mode: 'discover' });

/** A mix's mode: absent (older engines, mixes saved before modes) is Discover. */
export const mixMode = (mix: Pick<ApiMix, 'mode'> | null | undefined): MixMode => (mix?.mode === 'comfy' ? 'comfy' : 'discover');

/** The two modes, in the order the switch shows them, with what each does. */
export const MIX_MODES: readonly { mode: MixMode; label: string; hint: string }[] = [
  { mode: 'comfy', label: 'Comfy', hint: 'Mostly artists and songs you know, a few close to them.' },
  { mode: 'discover', label: 'Discover', hint: 'New music from every lane, without the songs you keep.' },
];

/**
 * The saved mix the queue plays, by id only: the queue's source names it, else the engine's report on the lanes.
 * Names are not unique, so a mix is never found by its name; unknown means no switch.
 */
export function playingMix(saved: ApiMix[] | null, queueMixId: string, playing?: ApiMixPlaying | null): ApiMix | null {
  const id = queueMixId || playing?.mixId || '';
  if (!id) return null;
  return (saved ?? []).find((m) => m.id === id) ?? null;
}

/**
 * Mode changes of one mix, sent one at a time: a click while a request is out only records the wish, and the
 * latest wish is sent when it is back. A failure puts back the last mode the engine confirmed, unless a later
 * click already changed the wish.
 */
export class ModeSender {
  private wish: MixMode;
  private confirmed: MixMode;
  private busy = false;
  private readonly send: (mode: MixMode) => Promise<unknown>;
  private readonly show: (mode: MixMode) => void;
  private readonly failed: (error: unknown) => void;

  constructor(
    current: MixMode,
    send: (mode: MixMode) => Promise<unknown>,
    show: (mode: MixMode) => void,
    failed: (error: unknown) => void,
  ) {
    this.wish = current;
    this.confirmed = current;
    this.send = send;
    this.show = show;
    this.failed = failed;
  }

  get pending(): boolean {
    return this.busy;
  }

  /** The listener picked a mode: shown at once, sent when nothing else is out. */
  set(mode: MixMode): Promise<void> {
    this.wish = mode;
    this.show(mode);
    return this.busy ? Promise.resolve() : this.flush();
  }

  private async flush(): Promise<void> {
    this.busy = true;
    try {
      while (this.wish !== this.confirmed) {
        const sent = this.wish;
        try {
          await this.send(sent);
          this.confirmed = sent;
        } catch (error) {
          if (this.wish === sent) {
            // Nothing newer was asked for: show what the engine has.
            this.wish = this.confirmed;
            this.show(this.confirmed);
            this.failed(error);
          }
          // Else the newer wish is sent next.
        }
      }
    } finally {
      this.busy = false;
    }
  }
}

/** The body that saves a mix with another mode, everything else as it is. */
export function withMode(mix: ApiMix, mode: MixMode): Omit<ApiMix, 'id'> {
  return draftBody({ ...draftOf(mix), mode });
}

/** A copy of a saved mix (or of the suggestion) to edit. */
export function draftOf(mix: ApiMix | null): MixDraft {
  if (!mix) return emptyDraft();
  return {
    name: mix.name,
    learn: mix.learn,
    mode: mixMode(mix),
    lanes: mix.lanes.map((l) => ({ ...l, artists: l.artists ? [...l.artists] : undefined, tracks: l.tracks ? [...l.tracks] : undefined })),
  };
}

export const hasFlow = (d: MixDraft): boolean => d.lanes.some((l) => l.kind === 'flow');
export const hasProfile = (d: MixDraft, profileId: string): boolean => d.lanes.some((l) => l.kind === 'profile' && l.profileId === profileId);

/** The label a profile lane gets: the listener's style label, else the profile's name. */
export const profileLabel = (p: ApiMixProfile): string => (p.label.trim() || p.name).slice(0, MAX_LABEL);

/** Switch the listener's own Flow in or out. */
export function toggleFlow(d: MixDraft, on: boolean): MixDraft {
  if (on === hasFlow(d)) return d;
  const lanes = on ? [{ kind: 'flow' as const, label: 'My Flow' }, ...d.lanes] : d.lanes.filter((l) => l.kind !== 'flow');
  return { ...d, lanes };
}

/** Switch a Family profile's Flow in or out. */
export function toggleProfile(d: MixDraft, p: ApiMixProfile, on: boolean): MixDraft {
  if (on === hasProfile(d, p.id)) return d;
  const lanes = on
    ? [...d.lanes, { kind: 'profile' as const, profileId: p.id, label: profileLabel(p) }]
    : d.lanes.filter((l) => !(l.kind === 'profile' && l.profileId === p.id));
  return { ...d, lanes };
}

/** Same seeds, whatever their order: a suggested lane already added is not added twice. */
const seedKey = (l: ApiMixLane): string =>
  [...(l.artists ?? []).map((s) => `a${s.id}`), ...(l.tracks ?? []).map((s) => `t${s.id}`)].sort().join(',');

export const hasSeedLane = (d: MixDraft, lane: ApiMixLane): boolean =>
  d.lanes.some((l) => l.kind === 'seeds' && seedKey(l) === seedKey(lane));

/** Add a lane of seeds (an imported suggestion, or artists picked by search). */
export function addSeedLane(d: MixDraft, lane: ApiMixLane): MixDraft {
  if (lane.kind !== 'seeds' || hasSeedLane(d, lane)) return d;
  const { id: _id, ...rest } = lane;
  void _id;
  return { ...d, lanes: [...d.lanes, { ...rest, label: (rest.label || 'Seeds').slice(0, MAX_LABEL) }] };
}

export function removeLane(d: MixDraft, index: number): MixDraft {
  return { ...d, lanes: d.lanes.filter((_, i) => i !== index) };
}

export function setLane(d: MixDraft, index: number, patch: Partial<ApiMixLane>): MixDraft {
  return { ...d, lanes: d.lanes.map((l, i) => (i === index ? { ...l, ...patch } : l)) };
}

/** Add one artist to a seeds lane (the search picker). */
export function addArtist(d: MixDraft, index: number, artist: ApiMixSeed): MixDraft {
  const lane = d.lanes[index];
  if (!lane || lane.kind !== 'seeds') return d;
  const artists = lane.artists ?? [];
  if (artists.some((a) => a.id === artist.id) || artists.length + (lane.tracks?.length ?? 0) >= MAX_SEEDS) return d;
  return setLane(d, index, { artists: [...artists, artist] });
}

/** What keeps the draft from being saved, in plain words; "" when it can be. */
export function draftProblem(d: MixDraft): string {
  if (!d.name.trim()) return 'Give the mix a name.';
  if (d.name.trim().length > MAX_NAME) return `Keep the name under ${MAX_NAME} characters.`;
  if (d.lanes.length === 0) return 'Pick at least one lane.';
  if (d.lanes.length > MAX_LANES) return `A mix has at most ${MAX_LANES} lanes.`;
  for (const l of d.lanes) {
    if (l.kind === 'seeds' && (l.artists?.length ?? 0) + (l.tracks?.length ?? 0) === 0) return `Add an artist to ${l.label || 'the seeds lane'}.`;
  }
  return '';
}

/** The body to save: names trimmed, weights of 1 left out. */
export function draftBody(d: MixDraft): Omit<ApiMix, 'id'> {
  return {
    name: d.name.trim(),
    learn: d.learn,
    mode: d.mode,
    lanes: d.lanes.map((l) => {
      const lane: ApiMixLane = { kind: l.kind, label: l.label.trim() };
      if (l.id) lane.id = l.id;
      if (l.kind === 'profile') lane.profileId = l.profileId;
      if (l.kind === 'seeds') {
        if (l.artists?.length) lane.artists = l.artists;
        if (l.tracks?.length) lane.tracks = l.tracks;
      }
      if (l.weight && l.weight > 1) lane.weight = l.weight;
      return lane;
    }),
  };
}

/** The line under a lane. */
export function laneLine(l: ApiMixLane, profiles: ApiMixProfile[]): string {
  switch (l.kind) {
    case 'flow':
      return 'Your own Flow';
    case 'profile': {
      const p = profiles.find((x) => x.id === l.profileId);
      return p ? `Flow of ${p.name}` : 'Flow of a profile';
    }
    case 'seeds': {
      const names = [...(l.artists ?? []), ...(l.tracks ?? [])].map((s) => s.name).filter(Boolean);
      const shown = names.slice(0, 3).join(', ');
      return names.length > 3 ? `${shown} and ${names.length - 3} more` : shown || 'Radio from seeds';
    }
  }
}

/** The line under a saved mix: its lanes, that it plays Comfy, and that it does not learn. */
export function mixLine(m: ApiMix): string {
  // A joined device gets no label where it would name a Family member: such a lane is just a profile.
  let line = m.lanes.map((l) => l.label || (l.kind === 'profile' ? 'Profile' : '')).filter(Boolean).join(' · ');
  if (mixMode(m) === 'comfy') line += ' · Comfy';
  return m.learn ? line : `${line} · not learned from`;
}

/** The private badge's words: when it ends, at the listener's clock. */
export function privateLine(p: ApiPrivate, now = Date.now()): string {
  if (p.on && p.endsAt > now) {
    const end = new Date(p.endsAt);
    const hh = String(end.getHours()).padStart(2, '0');
    const mm = String(end.getMinutes()).padStart(2, '0');
    return `Private until ${hh}:${mm}. Plays are not reported to Deezer or kept in your history.`;
  }
  if (p.noLearn) return 'This mix does not learn: plays are not reported to Deezer or kept in your history.';
  return 'Off. What you play shapes your Flow and your history.';
}

export const isPrivate = (p: ApiPrivate, now = Date.now()): boolean => (p.on && p.endsAt > now) || p.noLearn;

/** The line of the Spotify import. */
export function spotifyLine(s: ApiSpotifyStatus | null): string {
  if (!s) return 'Checking';
  if (!s.configured) return 'No Spotify app is set up for this build.';
  switch (s.state) {
    case 'waiting':
      return 'Sign in to Spotify in your browser, then come back here.';
    case 'running':
      return s.total > 0 ? `Matching on Deezer: ${s.done} of ${s.total}` : 'Reading your Spotify taste';
    case 'done':
      return 'Imported. Your Spotify taste is below as lanes to add.';
    case 'error':
      return s.error ? sentence(s.error) : 'The import did not work.';
    default:
      return 'Reads your top artists, top tracks and saved tracks once. Nothing is kept from Spotify but the matches.';
  }
}

const sentence = (text: string): string => {
  const t = text.trim();
  const capital = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?]$/.test(capital) ? capital : `${capital}.`;
};

/** Whether the import is in flight and its status is worth asking for again. */
export const spotifyBusy = (s: ApiSpotifyStatus | null): boolean => s?.state === 'waiting' || s?.state === 'running';
