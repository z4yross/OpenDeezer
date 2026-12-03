// The one Node API vite.config.ts uses (the project has no @types/node).
declare module 'node:child_process' {
  export function execFileSync(
    file: string,
    args: readonly string[],
    options: { encoding: 'utf8'; stdio: readonly ('ignore' | 'pipe')[] },
  ): string;
}
