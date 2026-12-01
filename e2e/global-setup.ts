// ut-docs#2345: builds the till binary ONCE per run, so the per-worker
// servers the `default` project boots (tests/worker-till.ts) can each
// spawn it directly instead of every worker paying for its own `go build`.
// `e2e/.bin/` is gitignored. Wired in via playwright.config.ts's
// `globalSetup`; the worker fixture falls back to building into its own
// data dir if this output is missing for any reason.
import { execFileSync } from 'child_process';
import fs from 'fs';
import path from 'path';
import { PREBUILT_BIN, REPO_ROOT } from './tests/worker-till';
// eslint-disable-next-line @typescript-eslint/no-require-imports
const { sweepStale, ensureGotmp, E2E_GOTMPDIR } = require('./sweep-stale.js');

export default function globalSetup(): void {
  // ut-docs#7498: first remove what an interrupted earlier run left behind
  // (old throwaway data dirs and go-build dirs). It never throws.
  try {
    sweepStale();
  } catch (err) {
    console.warn(`e2e sweep skipped: ${err}`);
  }
  // `go build` (and the worker seeds' `go run`) work in this dir, so only
  // those leftovers are ever swept, never another tool's go-build dirs.
  ensureGotmp(); // 0700, a real dir owned by us (throws otherwise)
  fs.mkdirSync(path.dirname(PREBUILT_BIN), { recursive: true });
  execFileSync('go', ['build', '-o', PREBUILT_BIN, '.'], { cwd: REPO_ROOT, stdio: 'inherit', env: { ...process.env, GOTMPDIR: E2E_GOTMPDIR } });
}
