/**
 * Which build of the app this is, as set by vite.config.ts at build time: the
 * release (OPENDEEZER_WEB_BUILD, e.g. "Android 3.1.4-web.8") and the commit
 * (short hash). "" when unknown (tests, a build outside a checkout).
 */
declare const __WEB_BUILD__: string | undefined;

export const webBuild: string = typeof __WEB_BUILD__ === 'string' ? __WEB_BUILD__ : '';

/** The About line: the engine's version and, when known, this app build. */
export function aboutLine(engineVersion: string, build: string = webBuild): string {
  return build ? `Engine version ${engineVersion}, app build ${build}.` : `Engine version ${engineVersion}.`;
}
