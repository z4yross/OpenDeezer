// The Node APIs vite.config.ts uses (the project has no @types/node).
declare module 'node:child_process' {
  export function execFileSync(
    file: string,
    args: readonly string[],
    options: { encoding: 'utf8'; stdio: readonly ('ignore' | 'pipe')[] },
  ): string;
}

declare module 'node:fs' {
  export function readFileSync(path: URL): { toString(encoding: 'base64'): string };
}
