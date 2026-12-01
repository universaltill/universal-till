// ut-docs#7498: removes the throwaway dirs an interrupted e2e run left in the
// temp dir. Plain CommonJS so `node --test e2e/unit/sweep-stale_test.js` runs
// with no TypeScript loader. Called first by global-setup.ts; it never throws.
//
// What it may remove: only DIRECT children of `root` (lstat, a symlink is never
// followed), directories owned by this user, older than `minAgeMs` by the newest
// mtime of the dir or any direct child (a live till keeps touching its -wal, so a
// run in another worktree is never swept), and one of:
//   - ut-e2e-worker-*   the per-worker till dirs (tests/worker-till.ts);
//   - tmp.*             `mktemp -d` of the shell launchers, ONLY with a
//                       .ut-e2e-*bin marker file inside (the launchers' binary);
//   - go-build*         only inside E2E_GOTMPDIR, the GOTMPDIR global-setup gives
//                       `go build` and the worker seeds; never directly in root.
// /tmp/gocache-* (the owner's tooling) matches nothing here.
'use strict';
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const E2E_GOTMPDIR = path.join(os.tmpdir(), 'ut-e2e-gotmp');
const DEFAULT_MIN_AGE_MS = 6 * 3600e3;
const MARKER = /^\.ut-e2e-[a-z0-9-]*bin$/;

// ensureGotmp creates the e2e GOTMPDIR (0700) and refuses it unless it is a real
// directory owned by this user: in a shared /tmp another user could have made it
// first, as their own dir or a symlink (review of ut-docs#7498).
function ensureGotmp(dir = E2E_GOTMPDIR) {
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const st = fs.lstatSync(dir);
  if (st.isSymbolicLink() || !st.isDirectory()) throw new Error(`${dir} is not a real directory`);
  if (typeof process.getuid === 'function' && st.uid !== process.getuid()) throw new Error(`${dir} is not owned by this user`);
  return dir;
}

function lstat(p) {
  try { return fs.lstatSync(p); } catch { return null; }
}

// Newest mtime of the dir and its direct children, in ms; null if unreadable.
function newestMtime(dir, st) {
  let newest = st.mtimeMs;
  let names;
  try { names = fs.readdirSync(dir); } catch { return null; }
  for (const n of names) {
    const c = lstat(path.join(dir, n));
    if (c && c.mtimeMs > newest) newest = c.mtimeMs;
  }
  return newest;
}

function hasMarker(dir) {
  let names;
  try { names = fs.readdirSync(dir); } catch { return false; }
  return names.some((n) => MARKER.test(n) && lstat(path.join(dir, n))?.isFile());
}

function sweepDir(dir, pick, { now, minAgeMs, uid, log }, removed) {
  let names;
  try { names = fs.readdirSync(dir); } catch { return; } // missing or unreadable: nothing to sweep
  for (const name of names) {
    try {
      if (name.startsWith('gocache-') || !pick(name)) continue;
      const p = path.join(dir, name);
      const st = lstat(p);
      if (!st || st.isSymbolicLink() || !st.isDirectory()) continue;
      if (uid !== undefined && st.uid !== uid) continue;
      if (pick.needsMarker?.(name) && !hasMarker(p)) continue;
      const newest = newestMtime(p, st);
      if (newest === null || now - newest < minAgeMs) continue;
      fs.rmSync(p, { recursive: true, force: true, maxRetries: 2 });
      removed.push(p);
    } catch (err) {
      log(`e2e sweep: could not remove ${path.join(dir, name)}: ${err && err.message}`);
    }
  }
}

// sweepStale returns the removed paths. Options are for the unit test.
function sweepStale({
  root = os.tmpdir(),
  gotmp = E2E_GOTMPDIR,
  now = Date.now(),
  minAgeMs = DEFAULT_MIN_AGE_MS,
  uid = typeof process.getuid === 'function' ? process.getuid() : undefined,
  log = console.warn,
} = {}) {
  const removed = [];
  const o = { now, minAgeMs, uid, log };
  try {
    const rootPick = (n) => n.startsWith('ut-e2e-worker-') || n.startsWith('tmp.');
    rootPick.needsMarker = (n) => n.startsWith('tmp.');
    sweepDir(root, rootPick, o, removed);
    const g = lstat(gotmp);
    if (g && !g.isSymbolicLink() && g.isDirectory()) sweepDir(gotmp, (n) => n.startsWith('go-build'), o, removed);
  } catch (err) {
    log(`e2e sweep: skipped: ${err && err.message}`);
  }
  return removed;
}

module.exports = { sweepStale, ensureGotmp, E2E_GOTMPDIR };
