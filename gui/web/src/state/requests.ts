/**
 * What a joined device does with a pick while the computer plays for everybody (o325). Pure, no imports, so it
 * runs under `node --test` as it is.
 *
 * A guest who taps a song asks for it: the song joins the queue behind the songs asked for before it, and what
 * plays keeps playing. Only an explicit choice replaces the music that is on.
 */

/** The part of the player these rules read. */
export interface Heard {
  currentId: string;
  status: 'stopped' | 'loading' | 'playing' | 'paused' | 'error';
}

/** Something is on (playing, loading or paused): a new start would cut it off for everybody. */
export function somethingOn(player: Heard): boolean {
  return player.currentId !== '' && player.status !== 'stopped' && player.status !== 'error';
}

/**
 * Whether a start that replaces the queue (an album, a playlist, Flow, a saved mix) is asked for again first: only
 * for a guest, and only while something is on. The computer's own window and a device that plays by itself start
 * it at once.
 */
export function asksBeforeReplacing(guest: boolean, player: Heard): boolean {
  return guest && somethingOn(player);
}

/** What the guest is told before such a start; the notice carries the "Play anyway" button. */
export function replaceNotice(what: string): string {
  return `${what ? `Playing ${what}` : 'This'} replaces the queue for everybody.`;
}

/**
 * The line shown after a request, read off the queue the engine answered with. "" when the song is the one that
 * plays now: the player shows that by itself.
 *
 * The engine keeps the waiting requests together right after the playing row, in the order they play, under
 * shuffle as well (queue.Request), so the place in the list is the place in line.
 *
 * @param queue the queue after the request, as track ids
 * @param index the playing row
 */
export function requestNotice(title: string, id: string, queue: readonly string[], index: number): string {
  if (index >= 0 && queue[index] === id && queue.indexOf(id, index + 1) < 0) return '';
  const at = queue.indexOf(id, index + 1);
  // Not in the queue this device sees: the music plays on another device, which took the request.
  if (at < 0) return `Added to the queue: ${title}`;
  const ahead = at - index - 1;
  if (ahead === 0) return `Up next: ${title}`;
  return `Added to the queue: ${title} · after ${ahead} ${ahead === 1 ? 'song' : 'songs'}`;
}
