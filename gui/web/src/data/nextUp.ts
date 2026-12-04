/**
 * The episode of a show to go on with. The engine picks it the same way for
 * GET /api/podcasts/next-up (internal/podmarks/nextup.go).
 */

/**
 * resume: the newest episode touched is half heard. next: the oldest one not
 * heard that is newer than the newest one heard. latest: nothing of the show
 * heard yet. waiting: every episode newer than the last one heard was heard
 * too; the newest, while a new one is awaited.
 */
export type NextUpState = 'resume' | 'next' | 'latest' | 'waiting';

/** What the choice reads of an episode (a PodcastEpisode has all of it). */
export interface NextUpEpisode {
  /** The release date as the engine gives it; sorts as text. */
  released?: string;
  /** Heard to the end, or marked played. */
  played?: boolean;
  /** How far in, 0..1. */
  progress?: number;
}

export interface NextUp<T> {
  episode: T;
  state: NextUpState;
}

/**
 * Picks the episode to go on with. `episodes` are newest first, as the engine
 * lists them; when every one has a release date they are ordered by it
 * instead. Only the newest episode touched counts (one half heard before it
 * is taken as left behind). Null for no episodes.
 */
export function nextUp<T extends NextUpEpisode>(episodes: readonly T[]): NextUp<T> | null {
  if (episodes.length === 0) return null;
  let list = episodes;
  if (episodes.every((e) => e.released)) {
    // Newest first; a stable sort keeps the engine's order among equal dates.
    list = [...episodes].sort((a, b) => (a.released! < b.released! ? 1 : a.released! > b.released! ? -1 : 0));
  }
  const heard = (e: T) => e.played === true;
  const started = (e: T) => !heard(e) && (e.progress ?? 0) > 0;
  const touched = list.findIndex((e) => heard(e) || started(e));
  if (touched < 0) return { episode: list[0], state: 'latest' };
  if (!heard(list[touched])) return { episode: list[touched], state: 'resume' };
  for (let i = touched - 1; i >= 0; i--) {
    if (!heard(list[i])) return { episode: list[i], state: 'next' };
  }
  return { episode: list[0], state: 'waiting' };
}

/**
 * A show's episodes in the order its queue plays them: oldest first (the
 * engine does the same, corelib/webapp_podcastqueue.go). `episodes` are
 * newest first; by release date when every one has it.
 */
export function oldestFirst<T extends NextUpEpisode>(episodes: readonly T[]): T[] {
  const list = [...episodes].reverse();
  if (!list.every((e) => e.released)) return list;
  return list.sort((a, b) => (a.released! < b.released! ? -1 : a.released! > b.released! ? 1 : 0));
}

/**
 * Where the queue's cursor goes from `index` (no repeat, no shuffle): the
 * next or previous row, or for next-unheard the next row that is not an
 * episode already heard. -1 when it cannot move. The engine does the same
 * for POST /api/queue/step; the demo player uses this.
 */
export function stepIndex(heard: readonly boolean[], index: number, to: 'next' | 'prev' | 'next-unheard'): number {
  if (to === 'prev') return index > 0 ? index - 1 : -1;
  if (to === 'next') return index + 1 < heard.length ? index + 1 : -1;
  for (let i = index + 1; i < heard.length; i++) if (!heard[i]) return i;
  return -1;
}

/** What the primary button of a next-up says. */
export function nextUpAction(state: NextUpState): string {
  switch (state) {
    case 'resume':
      return 'Continue';
    case 'next':
      return 'Play next';
    case 'latest':
      return 'Play latest';
    case 'waiting':
      return 'Play again';
  }
}

/** The line under a next-up episode. */
export function nextUpNote(state: NextUpState): string {
  switch (state) {
    case 'resume':
      return 'Pick up where you left off';
    case 'next':
      return 'Next episode';
    case 'latest':
      return 'Latest episode';
    case 'waiting':
      return 'You are up to date. Waiting for a new episode';
  }
}
