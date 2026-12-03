import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { defineConfig, loadEnv } from 'vite';
import type { Plugin } from 'vite';
import react from '@vitejs/plugin-react';

/** The commit this bundle is built from (short hash): the checkout's, else CI's, else "". */
function commit(env: Record<string, string>): string {
  try {
    const head = execFileSync('git', ['rev-parse', '--short=7', 'HEAD'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim();
    if (/^[0-9a-f]{7,}$/.test(head)) return head;
  } catch {
    // Not a git checkout (a source archive): CI may still say.
  }
  return /^[0-9a-f]{7,}$/.test(env.GITHUB_SHA ?? '') ? env.GITHUB_SHA.slice(0, 7) : '';
}

/**
 * Which build this is, for Settings > About (src/build.ts): the release the packaging script names
 * (OPENDEEZER_WEB_BUILD, e.g. "Android 3.1.4-web.8") and the commit.
 */
function webBuild(env: Record<string, string>): string {
  const release = (env.OPENDEEZER_WEB_BUILD ?? '').trim().slice(0, 60);
  return [release, commit(env)].filter(Boolean).join(' · ');
}

/**
 * The start-up splash in index.html sets its giant letters in Big Shoulders Display. The font goes into the page
 * itself as a data URL (__SPLASH_FONT_URL__), so the letters can be drawn from the first frame with nothing else to
 * load, also on the desktop window's start page, which takes the splash from the built index.html.
 */
function splashFont(): Plugin {
  const file = new URL('./public/fonts/big-shoulders-display-900-latin.woff2', import.meta.url);
  return {
    name: 'opendeezer-splash-font',
    transformIndexHtml(html) {
      const data = readFileSync(file).toString('base64');
      return html.replaceAll('__SPLASH_FONT_URL__', `data:font/woff2;base64,${data}`);
    },
  };
}

// Relative base so the build can later be embedded (for example inside Wails).
export default defineConfig(({ mode }) => {
  // An empty prefix loads every variable, from .env files and from the shell alike.
  const env = loadEnv(mode, '.', '');
  // Where the dev server forwards /api. The engine's default is 127.0.0.1:7655 (docs/web-api.md).
  const engine = env.VITE_API_PROXY || 'http://127.0.0.1:7655';
  return {
    base: './',
    plugins: [react(), splashFont()],
    define: { __WEB_BUILD__: JSON.stringify(webBuild(env)) },
    // A second dev server on the same checkout (another port) needs its own dependency cache.
    cacheDir: env.VITE_CACHE_DIR || undefined,
    server: {
      port: 5173,
      strictPort: true,
      proxy: {
        // The Host header is left as the browser sent it (a loopback name), which the engine's guard requires.
        '/api': { target: engine, changeOrigin: false },
      },
    },
  };
});
