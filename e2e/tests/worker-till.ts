// ut-docs#2345: per-worker till servers for the `default` project.
//
// The `default` project used to drive ONE shared `unitill-pos` process
// (port 8091, booted once via playwright.config.ts's `webServer` array),
// which is why `workers` was pinned to 1: `internal/pos.Engine` is a
// server-side singleton, so two workers against the same server race each
// other's basket/settings state. Booting a separate server per worker
// (own throwaway data dir, own port) removes the shared state entirely,
// and fixtures.ts's per-file reset then isolates files within a worker
// exactly as it always did — each Playwright worker is its own Node
// process, so that module-level Set is per-worker already.
//
// This module is the process plumbing; the fixture that calls it lives in
// fixtures.ts (`workerServerURL`). It reproduces what e2e/run-till.sh does
// for the shared server (the docs-shots harness still uses that script):
// fresh data dir, the two seeds, then the BINARY run from INSIDE the data
// dir — see run-till.sh's own comment for why the CWD matters (the app's
// legacy-DB migration is CWD-relative; running from the repo root can
// silently import a real local dev database into a "throwaway" till).
import { execFileSync, spawn, type ChildProcess, type ExecFileSyncOptions } from 'child_process';
import fs from 'fs';
import os from 'os';
import path from 'path';
// eslint-disable-next-line @typescript-eslint/no-require-imports
const { E2E_GOTMPDIR } = require('../sweep-stale.js'); // ut-docs#7498

export const REPO_ROOT = path.resolve(__dirname, '..', '..');

// Built ONCE per run by e2e/global-setup.ts, not once per worker. The
// fallback below (build into the worker's own data dir) only exists so a
// worker still boots if global setup was somehow skipped.
export const PREBUILT_BIN = path.join(REPO_ROOT, 'e2e', '.bin', 'unitill-pos-e2e');

// A fresh, previously-unused port band — deliberately NOT 8091+N: the
// single-server projects (auth/layout/diagnostics) keep their
// static 8092/8094/8095 (and the diagnostics spec's fake ut-cloud on 8096), and
// they run in other worker slots of the SAME overall run.
// UT_E2E_WORKER_PORT_BASE (local only): several agent sessions/worktrees on
// one machine each run this suite; with a fixed 9091 a second run would
// REUSE the first run's till (the isHealthy() reuse below) and silently test
// the other checkout's binary. A distinct base per session avoids that.
export const WORKER_PORT_BASE = Number(process.env.UT_E2E_WORKER_PORT_BASE) || 9091;

// How long a fresh server may take to answer /healthz (covers the two
// `go run` seeds, which compile on a cold build cache).
const BOOT_TIMEOUT_MS = 60_000;
// SIGTERM grace before SIGKILL at teardown.
const STOP_GRACE_MS = 5_000;

export function workerPort(parallelIndex: number): number {
  return WORKER_PORT_BASE + parallelIndex;
}

export async function isHealthy(baseURL: string, timeoutMs = 1_000): Promise<boolean> {
  try {
    const res = await fetch(`${baseURL}/healthz`, { signal: AbortSignal.timeout(timeoutMs) });
    return res.status === 200;
  } catch {
    return false;
  }
}

// ut-docs#2499: the shared worker till browses in strip_overflow — the
// quick-button strip every pre-#2499 sell-screen spec taps tiles on. The
// setting's real default (category_tabs) renders category tiles on /, with
// no product tile until one is tapped, so without this every spec that
// clicks a .btn-tile on the sale screen would break at once. Set through
// the till's own endpoint, after boot (UT_AUTH=off, so no elevation; an
// `auth` till sends its first-boot session cookie instead), not
// baked into seed_demo: run-till.sh / docs-shots reuse that seed and the
// manual's screenshots should show the real default. Specs that want
// another mode switch it explicitly (helpers.ts's setBrowsingMode) and
// restore this one afterwards.
export const WORKER_TILL_BROWSING_MODE = 'strip_overflow';
export const WORKER_TILL_EFFECTS_LEVEL = 'full';
async function applyWorkerTillDefaults(baseURL: string, cookie?: string): Promise<void> {
  // ut-docs#5466: an auth-on till needs the first-boot session on these POSTs.
  const authHeaders = cookie ? { Cookie: cookie } : {};
  const res = await fetch(`${baseURL}/api/settings/browsing-mode`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded', ...authHeaders },
    body: new URLSearchParams({ mode: WORKER_TILL_BROWSING_MODE }),
    signal: AbortSignal.timeout(5_000),
  });
  if (!res.ok) {
    throw new Error(`worker till ${baseURL}: could not set browsing mode ${WORKER_TILL_BROWSING_MODE}: HTTP ${res.status}`);
  }
  // ut-docs#2859 / ADR-0119: the effects level defaults to Auto, which
  // detects the host -- a 2-core CI runner would resolve to Light, and
  // every spec that proves the page motion (page-transitions-2223,
  // page-snapshot-no-jump-2496, ...) would then see no View Transition at
  // all. Pin Full so the suite does not depend on the runner's hardware;
  // effects-level-2859.spec.ts switches levels explicitly and restores
  // this one.
  const fx = await fetch(`${baseURL}/api/settings/effects-level`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded', ...authHeaders },
    body: new URLSearchParams({ level: WORKER_TILL_EFFECTS_LEVEL }),
    signal: AbortSignal.timeout(5_000),
  });
  if (!fx.ok) {
    throw new Error(`worker till ${baseURL}: could not set effects level ${WORKER_TILL_EFFECTS_LEVEL}: HTTP ${fx.status}`);
  }
}

export type WorkerTill = {
  url: string;
  // ut-docs#5466: set only for an `auth: true` till. A test PIN, not a secret.
  // The session cookie from first boot is NOT exposed: a spec signs in
  // through /login like a real operator.
  adminPin?: string;
  // The till's own throwaway data dir (ut-docs#2717: a spec that must
  // change the database out of band, the way a cloud directive lands,
  // runs a Go helper against it). Undefined for a reused server — the
  // spec skips.
  dataDir?: string;
  // Resolves once the server is gone and its data dir removed. A no-op
  // for a reused (not spawned here) server, mirroring `reuseExistingServer`.
  stop: () => Promise<void>;
};

function sleep(ms: number): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

function waitForExit(child: ChildProcess, timeoutMs: number): Promise<boolean> {
  if (child.exitCode !== null || child.signalCode !== null) return Promise.resolve(true);
  return new Promise((resolve) => {
    const t = setTimeout(() => resolve(false), timeoutMs);
    child.once('exit', () => {
      clearTimeout(t);
      resolve(true);
    });
  });
}

// ut-docs#2320: `fresh` boots a till with NO seeds (no demo catalogue, so no
// categories, no FAQ) on its own port band (worker port + FRESH_PORT_OFFSET),
// for a spec that needs a genuinely empty shop and must not touch the shared
// per-worker till other specs assume is demo-seeded. Never reuses a till
// already listening there -- a reused one could carry state from an earlier
// run, which defeats the point of an empty shop.
// Locally, keep per-session UT_E2E_WORKER_PORT_BASE values more than
// FRESH_PORT_OFFSET + workers apart, or one session's regular till could
// reuse another's unseeded fresh till.
export const FRESH_PORT_OFFSET = 50;

// ut-docs#4431: `extraSeeds` boots a till with the usual two seeds PLUS the
// given `go run` seed packages (e.g. './e2e/seed_api_importer', a test
// plugin the shared worker till must not carry), on its own port band
// (worker port + EXTRA_SEEDS_PORT_OFFSET). Like `fresh`, it never reuses a
// till already listening there.
export const EXTRA_SEEDS_PORT_OFFSET = 100;

// ut-docs#5466: `auth` boots a till WITHOUT UT_AUTH=off (the variable is
// removed, not inherited), for a spec that needs a real signed-in operator,
// e.g. the plugin-view `confirm` component: core stamps an agent operator
// only from an auth session, so with auth off every action_propose is
// refused (ut-docs#4168). First boot goes through the real
// POST /api/auth/setup with WORKER_TILL_ADMIN_PIN, so no seed writes a PIN
// hash. Own port band (worker port + AUTH_PORT_OFFSET), never reuses a
// listening till. Keep UT_E2E_WORKER_PORT_BASE values more than
// AUTH_PORT_OFFSET + workers apart too.
export const AUTH_PORT_OFFSET = 150;
// Same value as helpers.ts ADMIN_PIN (not imported: helpers pulls in Playwright).
export const WORKER_TILL_ADMIN_PIN = '482913';

async function completeFirstBoot(baseURL: string): Promise<string> {
  const tag = `worker till ${baseURL}`;
  const res = await fetch(`${baseURL}/api/auth/setup`, {
    method: 'POST',
    redirect: 'manual',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ pin: WORKER_TILL_ADMIN_PIN, pin_confirm: WORKER_TILL_ADMIN_PIN, store_name: 'E2E Agent Shop', till_name: 'E2E Agent Till', city: 'Leeds' }),
    signal: AbortSignal.timeout(10_000),
  });
  // 303 -> '/' is success; a refusal re-renders with 200 or redirects to /login.
  if (res.status !== 303 || res.headers.get('location') !== '/') {
    throw new Error(`${tag}: first boot via /api/auth/setup failed: HTTP ${res.status} -> ${res.headers.get('location')}`);
  }
  const c = res.headers.getSetCookie().find((h) => h.startsWith('ut_session='));
  if (!c) throw new Error(`${tag}: first boot set no ut_session cookie`);
  // AC1: prove auth is really on -- an anonymous "/" must go to /login.
  const anon = await fetch(`${baseURL}/`, { redirect: 'manual', signal: AbortSignal.timeout(5_000) });
  const loc = anon.headers.get('location') ?? '';
  if (anon.status < 300 || anon.status >= 400 || !loc.includes('/login')) {
    throw new Error(`${tag}: auth is not on: anonymous / answered HTTP ${anon.status} -> ${loc}`);
  }
  return c.split(';')[0];
}

export async function startWorkerTill(parallelIndex: number, opts: { fresh?: boolean; extraSeeds?: string[]; auth?: boolean } = {}): Promise<WorkerTill> {
  const fresh = opts.fresh === true;
  const extraSeeds = opts.extraSeeds ?? [];
  const auth = opts.auth === true;
  const ownTill = fresh || auth || extraSeeds.length > 0;
  const port =
    workerPort(parallelIndex) + (auth ? AUTH_PORT_OFFSET : fresh ? FRESH_PORT_OFFSET : extraSeeds.length > 0 ? EXTRA_SEEDS_PORT_OFFSET : 0);
  const url = `http://127.0.0.1:${port}`;
  const tag = `[till:${port}]`;

  if (ownTill && (await isHealthy(url))) {
    throw new Error(`${tag} something is already listening on ${url}; a fresh, extra-seeded or auth till never reuses one`);
  }
  if (!ownTill && (await isHealthy(url))) {
    // Same semantics as the `webServer` entries' `reuseExistingServer:
    // !process.env.CI`: locally, a till a developer left running on this
    // worker's port is reused as-is (fast edit/test loop, single-spec
    // runs); in CI nothing should ever be listening there, so a busy port
    // is a leaked process from an earlier worker and gets reported rather
    // than silently shared.
    if (process.env.CI) {
      throw new Error(`${tag} something is already listening on ${url} in CI — a leaked till from an earlier worker?`);
    }
    await applyWorkerTillDefaults(url);
    return { url, stop: async () => {} };
  }

  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ut-e2e-worker-'));
  // ut-docs#2704: the till opens the OS default browser on boot unless told
  // not to -- every worker would pop a real tab on the developer's desktop.
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    UT_OPEN_BROWSER: process.env.UT_OPEN_BROWSER ?? '0',
    UT_LAN_DISCOVERY: process.env.UT_LAN_DISCOVERY ?? '0', // ut-docs#3814
    UT_UPDATE_CHECK: process.env.UT_UPDATE_CHECK ?? '0', // ut-docs#5237
    UT_NEVER_REGISTER: '1', // ADR-0200: a throwaway till never registers itself in the cloud
    // ut-docs#7498: the seeds' `go run` work dirs land where global-setup sweeps.
    GOTMPDIR: E2E_GOTMPDIR,
    UT_DATA_DIR: dataDir,
    UT_AUTH: 'off',
    UT_LISTEN_ADDR: `127.0.0.1:${port}`,
    // ut-docs#2913: the report-only CSP logs violations as console errors
    // by design (watchConsole would fail every spec); only the `csp`
    // project's till (run-till-csp.sh) turns it on, never an inherited env.
    UT_CSP_REPORT_ONLY: '0',
    // ut-docs#4629: default-project tills only (webServer tills inherit
    // process.env, so a job-level UT_TEST_I18N_OVERLAY_DIR would reach every
    // project). Absolute because the till runs with cwd = a tmp data dir.
    // Unset: a developer's own UT_TEST_I18N_OVERLAY_DIR still flows through.
    ...(process.env.UT_E2E_I18N_OVERLAY_DIR
      ? { UT_TEST_I18N_OVERLAY_DIR: path.resolve(process.env.UT_E2E_I18N_OVERLAY_DIR) }
      : {}),
  };
  if (auth) delete env.UT_AUTH; // removed, not '' -- auth.Disabled reads it
  const goOpts: ExecFileSyncOptions = { cwd: REPO_ROOT, env, stdio: ['ignore', 'ignore', 'inherit'] };

  let child: ChildProcess | undefined;
  let onExit: (() => void) | undefined;
  const cleanup = () => fs.rmSync(dataDir, { recursive: true, force: true });

  try {
    // Same two seeds run-till.sh runs, against this worker's data dir.
    if (!fresh) {
      execFileSync('go', ['run', './e2e/seed_faq'], goOpts);
      execFileSync('go', ['run', './e2e/seed_demo'], goOpts);
    }
    for (const seed of extraSeeds) {
      execFileSync('go', ['run', seed], goOpts);
    }

    let bin = PREBUILT_BIN;
    if (!fs.existsSync(bin)) {
      bin = path.join(dataDir, '.ut-e2e-bin');
      execFileSync('go', ['build', '-o', bin, '.'], goOpts);
    }

    child = spawn(bin, [], { cwd: dataDir, env, stdio: ['ignore', 'ignore', 'pipe'] });
    // internal/server.listenWithFallback treats UT_LISTEN_ADDR as a
    // PREFERENCE, not a binding: a busy port silently walks to the next
    // one (base+1..+20), then port 0. If this worker's requested port is
    // busy, that fallback could land it on a SIBLING worker's own port
    // (e.g. 9091 busy -> 9092), which is exactly the cross-worker sharing
    // this design exists to remove — and, locally, a later worker's own
    // isHealthy() reuse check would then silently treat that till as
    // "already there," restoring it for real. Rather than let that binding
    // drift silently, fail the boot the moment the server itself reports
    // it: `bootFellBack` latches so the async healthz-poll loop below (a
    // separate tick from this synchronous listener) can throw from a
    // stable check rather than racing the loop for the log line.
    let bootFellBack: string | undefined;
    child.stderr!.on('data', (chunk: Buffer) => {
      const text = chunk.toString();
      if (!bootFellBack && text.includes('was busy')) bootFellBack = text.trim();
      process.stderr.write(`${tag} ${text.replace(/\n(?!$)/g, `\n${tag} `)}`);
    });
    // Belt and braces for a worker that exits without running fixture
    // teardown (Playwright's own worker restart DOES run it — see the
    // fixture in fixtures.ts — this covers an unexpected process.exit).
    // `fs.rmSync` is synchronous, so it's legal to call from an 'exit'
    // handler (unlike the async `stop()` path above/below).
    onExit = () => {
      try {
        child?.kill('SIGKILL');
      } catch {
        /* already gone */
      }
      cleanup();
    };
    process.once('exit', onExit);

    const deadline = Date.now() + BOOT_TIMEOUT_MS;
    while (!(await isHealthy(url))) {
      if (bootFellBack) {
        throw new Error(`${tag} server did not bind ${url} — it fell back to a different port: ${bootFellBack}`);
      }
      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error(`${tag} server exited during boot (code ${child.exitCode}, signal ${child.signalCode})`);
      }
      if (Date.now() > deadline) {
        throw new Error(`${tag} server did not answer /healthz within ${BOOT_TIMEOUT_MS}ms`);
      }
      await sleep(250);
    }
    const cookie = auth ? await completeFirstBoot(url) : undefined;
    await applyWorkerTillDefaults(url, cookie);

    const proc = child;
    const removeExitHook = onExit;
    return {
      url,
      dataDir,
      ...(auth ? { adminPin: WORKER_TILL_ADMIN_PIN } : {}),
      stop: async () => {
        process.removeListener('exit', removeExitHook);
        if (proc.exitCode === null && proc.signalCode === null) {
          proc.kill('SIGTERM');
          if (!(await waitForExit(proc, STOP_GRACE_MS))) {
            proc.kill('SIGKILL');
            await waitForExit(proc, STOP_GRACE_MS);
          }
        }
        cleanup();
      },
    };
  } catch (err) {
    // `onExit` (registered above, right before the boot-poll loop that
    // can throw) already SIGKILLs the child and cleans up the data dir on
    // process exit — but it's only ever SET after spawn(), so a throw
    // from an earlier step (the two seeds, or the build fallback) reaches
    // here with it still undefined. Remove it if it exists, so a later,
    // unrelated process exit doesn't fire a stale reference; `cleanup()`
    // (fs.rmSync with force:true) is safe to call twice either way.
    if (onExit) process.removeListener('exit', onExit);
    if (child && child.exitCode === null && child.signalCode === null) {
      child.kill('SIGKILL');
      await waitForExit(child, STOP_GRACE_MS);
    }
    cleanup();
    throw err;
  }
}
