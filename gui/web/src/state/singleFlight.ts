/**
 * One run at a time of something that is started from several places (the session's automatic retry: a timer,
 * the page coming back on screen, the network coming back). No imports, so it runs under `node --test` as it is.
 */
export interface SingleFlight {
  /** Start a run unless one is under way. */
  start(): void;
  /**
   * Something newer took over (the person asked for a retry by hand): the run under way no longer counts, so a
   * run that never settles (a request that hangs) cannot keep later starts from happening.
   */
  supersede(): void;
  readonly busy: boolean;
}

/**
 * @param run     the work; its promise settles when it is over, either way
 * @param settled called after every run, superseded or not: the place to make sure something will try again
 */
export function createSingleFlight(run: () => Promise<unknown>, settled: () => void): SingleFlight {
  let current: Promise<unknown> | null = null;
  return {
    start() {
      if (current) return;
      const mine: Promise<unknown> = run()
        .catch(() => {})
        .then(() => {
          if (current === mine) current = null;
          settled();
        });
      current = mine;
    },
    supersede() {
      current = null;
    },
    get busy() {
      return current !== null;
    },
  };
}
