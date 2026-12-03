/**
 * Fetch wrapper for the local engine API. No imports, so it runs under
 * `node --test` as it is.
 */

/** Sent on every call. The engine uses it to tell this app from a stray cross-site request. */
export const CLIENT_HEADER = 'X-OpenDeezer-Client';
/** Carries the token of a device that joined through the link. The desktop UI on loopback has none. */
export const SESSION_HEADER = 'X-OpenDeezer-Session';

export type LoginErrorKind = '' | 'expired' | 'network' | 'other';

const UNREACHABLE = 'The engine is not reachable.';

/**
 * A failed call. `status` is the HTTP status, or 0 when the engine did not
 * answer (not running, connection refused, a proxy with nothing behind it).
 */
export class ApiError extends Error {
  readonly status: number;
  /** Login failures only. */
  readonly kind: LoginErrorKind;
  /** Seconds from the `Retry-After` header; 0 when the answer had none. */
  readonly retryAfter: number;

  constructor(status: number, message: string, kind: LoginErrorKind = '', extra: { retryAfter?: number } = {}) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.kind = kind;
    this.retryAfter = extra.retryAfter ?? 0;
  }

  /** The web session of a joined device is missing, unknown or over. Not a Deezer matter. */
  get sessionLost(): boolean {
    return this.status === 401 && (this.message === 'session_required' || this.message === 'invalid_session');
  }

  /** Nothing that speaks the API answered. */
  get unreachable(): boolean {
    return this.status === 0;
  }
  /** 401: no Deezer session, or no web session (see `sessionLost`). */
  get unauthorized(): boolean {
    return this.status === 401;
  }
}

export function isAbort(error: unknown): boolean {
  return typeof error === 'object' && error !== null && (error as { name?: unknown }).name === 'AbortError';
}

/** A failed call, said in one short sentence for a notice or an error state. */
export function errorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.unreachable) return 'The engine is not answering.';
    if (error.unauthorized) return 'Sign in to see this.';
    if (error.status >= 500) return 'The engine could not load this.';
    const text = error.message.trim();
    return text ? `${text.charAt(0).toUpperCase()}${text.slice(1)}${/[.!?]$/.test(text) ? '' : '.'}` : 'That did not work.';
  }
  return 'That did not work.';
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  body?: unknown;
  signal?: AbortSignal;
  headers?: Record<string, string>;
}

export interface Http {
  url(path: string): string;
  /**
   * Send one request. Resolves with the response (2xx or 304) so a caller can
   * read headers; rejects with ApiError otherwise. An aborted request rejects
   * with the AbortError, untouched.
   */
  send(path: string, options?: RequestOptions): Promise<Response>;
  /** Send a request and parse the JSON answer. */
  request<T>(path: string, options?: RequestOptions): Promise<T>;
}

/**
 * @param base    URL prefix without a trailing slash; "" for same origin.
 * @param doFetch the fetch to use.
 * @param onError called with every ApiError before it is thrown.
 * @param token   the session token to send, "" for none; read on every call.
 */
export function createHttp(
  base: string,
  doFetch: (url: string, init: RequestInit) => Promise<Response>,
  onError: (error: ApiError) => void = () => {},
  token: () => string = () => '',
): Http {
  const fail = (error: ApiError): ApiError => {
    onError(error);
    return error;
  };
  const url = (path: string) => `${base}/api${path}`;

  async function send(path: string, options: RequestOptions = {}): Promise<Response> {
    const headers: Record<string, string> = { Accept: 'application/json', ...options.headers, [CLIENT_HEADER]: '1' };
    const session = token();
    if (session) headers[SESSION_HEADER] = session;
    const init: RequestInit = { method: options.method ?? 'GET', headers, signal: options.signal, cache: 'no-store' };
    if (options.body !== undefined) {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(options.body);
    }

    let response: Response;
    try {
      response = await doFetch(url(path), init);
    } catch (error) {
      if (isAbort(error)) throw error;
      throw fail(new ApiError(0, UNREACHABLE));
    }
    if (response.ok || response.status === 304) return response;

    // The engine answers every error with {"error": "..."}. Anything else did not come from it.
    let message = '';
    let kind: LoginErrorKind = '';
    const seconds = Number(response.headers.get('Retry-After') ?? '');
    const retryAfter = Number.isFinite(seconds) && seconds > 0 ? Math.ceil(seconds) : 0;
    try {
      const body = (await response.json()) as { error?: unknown; kind?: unknown };
      if (typeof body.error === 'string') message = body.error;
      if (body.kind === 'expired' || body.kind === 'network' || body.kind === 'other') kind = body.kind;
    } catch {
      // Not JSON: a proxy or a file server answered in the engine's place.
    }
    if (!message && response.status >= 500) throw fail(new ApiError(0, UNREACHABLE));
    throw fail(new ApiError(response.status, message || `Request failed (${response.status}).`, kind, { retryAfter }));
  }

  async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
    const response = await send(path, options);
    try {
      return (await response.json()) as T;
    } catch (error) {
      if (isAbort(error)) throw error;
      // A 200 that is not JSON is another server (a dev server's index.html, for instance).
      throw fail(new ApiError(0, UNREACHABLE));
    }
  }

  return { url, send, request };
}
