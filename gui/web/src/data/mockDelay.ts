/**
 * `?mockDelay=MS` with the demo data (`?mock=1`): every screen waits this long
 * for its data, so the loading skeletons can be looked at and screenshotted.
 * The demo data otherwise answers on the first render and no loading state is
 * ever drawn. Only with `?mock=1` in the address: the dev server's stand-in
 * demo data (no engine answered) never waits.
 */

/** The longest wait that can be asked for: ten minutes, enough to look at a skeleton. */
export const MOCK_DELAY_MAX_MS = 600_000;

/** The wait in milliseconds from the query value: 0 for none, nonsense or a negative number. */
export function parseMockDelay(value: string | null | undefined): number {
  if (value === null || value === undefined || value.trim() === '') return 0;
  const ms = Number(value);
  if (!Number.isFinite(ms) || ms <= 0) return 0;
  return Math.min(Math.round(ms), MOCK_DELAY_MAX_MS);
}

/** The wait asked for by a query string: 0 unless it also asks for the demo data with `mock=1`. */
export function mockDelayFrom(search: string): number {
  const query = new URLSearchParams(search);
  return query.get('mock') === '1' ? parseMockDelay(query.get('mockDelay')) : 0;
}

/** Resolves after `ms`, or rejects with an AbortError as soon as `signal` fires. */
export function waitFor(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) return reject(new DOMException('Aborted', 'AbortError'));
    const timer = setTimeout(resolve, ms);
    signal.addEventListener(
      'abort',
      () => {
        clearTimeout(timer);
        reject(new DOMException('Aborted', 'AbortError'));
      },
      { once: true },
    );
  });
}
