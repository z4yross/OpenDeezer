import { defineConfig, loadEnv } from 'vite';
import react from '@vitejs/plugin-react';

// Relative base so the build can later be embedded (for example inside Wails).
export default defineConfig(({ mode }) => {
  // An empty prefix loads every variable, from .env files and from the shell alike.
  const env = loadEnv(mode, '.', '');
  // Where the dev server forwards /api. The engine's default is 127.0.0.1:7655 (docs/web-api.md).
  const engine = env.VITE_API_PROXY || 'http://127.0.0.1:7655';
  return {
    base: './',
    plugins: [react()],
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
