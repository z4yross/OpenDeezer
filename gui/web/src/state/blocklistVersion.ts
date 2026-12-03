/**
 * The engine reports the version of its "Not for me" list with every player
 * state. This is the hand-over between the player (which receives the state)
 * and the list (state/blocklist.ts), kept apart so neither imports the other.
 */

let onVersion: (version: number) => void = () => {};

/** The list registers what to do with a reported version. */
export function setBlocklistVersionListener(listener: (version: number) => void): void {
  onVersion = listener;
}

/** Called with every player state. An engine that does not report a version is left alone. */
export function noteBlocklistVersion(reported: number | undefined): void {
  if (reported !== undefined) onVersion(reported);
}
