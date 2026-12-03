/**
 * Moving one row of a list to another place: the list itself, where the
 * other rows end up, and where a dragged row would land. No DOM here, so the
 * queue view and the players share it and it can be tested on its own.
 */

/** A copy of `list` with the item at `from` taken out and put back at `to`. Out-of-range or equal indices give an unchanged copy. */
export function moveItem<T>(list: readonly T[], from: number, to: number): T[] {
  const out = [...list];
  if (from === to || from < 0 || to < 0 || from >= out.length || to >= out.length) return out;
  const [item] = out.splice(from, 1);
  out.splice(to, 0, item);
  return out;
}

/**
 * Where the row that was at `at` is once the row at `from` moved to `to`.
 * The same remapping the engine applies to its cursor (internal/queue Move).
 */
export function movedIndex(at: number, from: number, to: number): number {
  if (at < 0 || from === to) return at;
  if (at === from) return to;
  let x = at;
  if (x > from) x -= 1;
  if (x >= to) x += 1;
  return x;
}

/**
 * Where a dragged row lands: the number of the other rows whose middle is
 * above the dragged row's middle. `mids` are the rows' middles before the drag
 * started, `from` the dragged row, `y` the dragged row's middle now (same
 * coordinates as `mids`).
 */
export function dropIndex(mids: readonly number[], from: number, y: number): number {
  let above = 0;
  mids.forEach((mid, i) => {
    if (i !== from && mid < y) above += 1;
  });
  return above;
}

/**
 * How far row `i` slides while the row at `from` is held over `to`: one
 * `pitch` up when the dragged row passed it going down, one down when it
 * passed it going up, otherwise not at all.
 */
export function shiftFor(i: number, from: number, to: number, pitch: number): number {
  if (i === from) return 0;
  if (from < to && i > from && i <= to) return -pitch;
  if (to < from && i >= to && i < from) return pitch;
  return 0;
}
