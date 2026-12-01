// ut-docs#7498: the e2e global-setup sweep of stale throwaway dirs.
// Run: node --test e2e/unit/sweep-stale_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { sweepStale, E2E_GOTMPDIR } = require('../sweep-stale.js');

const HOUR = 3600e3;
const NOW = Date.UTC(2026, 11, 1, 12, 0, 0); // fixed clock, no Date.now() in the tests
const OLD = new Date(NOW - 7 * HOUR); // older than the 6 h floor
const YOUNG = new Date(NOW - 1 * HOUR);

const made = [];
test.after(() => { for (const r of made) fs.rmSync(r, { recursive: true, force: true }); });
function mkroot() {
  const r = fs.mkdtempSync(path.join(os.tmpdir(), 'sweep-test-'));
  made.push(r);
  return r;
}
function mkdir(root, name, { marker, when, children = [] } = {}) {
  const dir = path.join(root, name);
  fs.mkdirSync(dir, { recursive: true });
  if (marker) fs.writeFileSync(path.join(dir, marker), 'x');
  for (const c of children) fs.writeFileSync(path.join(dir, c.name), 'x');
  // children first, then the dir, so the dir's own mtime is the one set last
  for (const c of children) fs.utimesSync(path.join(dir, c.name), c.when || when, c.when || when);
  if (marker) fs.utimesSync(path.join(dir, marker), when, when);
  fs.utimesSync(dir, when, when);
  return dir;
}
const run = (root, extra = {}) => sweepStale({ root, now: NOW, log: () => {}, ...extra });

test('an old tmp.X with the launcher marker is removed', () => {
  const root = mkroot();
  const d = mkdir(root, 'tmp.AbC123', { marker: '.ut-e2e-move-bin', when: OLD });
  assert.deepStrictEqual(run(root), [d]);
  assert.ok(!fs.existsSync(d));
});

test('a young tmp.X with the marker is kept (a run in another worktree may own it)', () => {
  const root = mkroot();
  const d = mkdir(root, 'tmp.AbC123', { marker: '.ut-e2e-bin', when: YOUNG });
  assert.deepStrictEqual(run(root), []);
  assert.ok(fs.existsSync(d));
});

test('an old tmp.X without the marker is kept (not ours)', () => {
  const root = mkroot();
  const d = mkdir(root, 'tmp.AbC123', { when: OLD, children: [{ name: 'notes.txt' }] });
  assert.deepStrictEqual(run(root), []);
  assert.ok(fs.existsSync(d));
});

test('an old ut-e2e-worker-X is removed', () => {
  const root = mkroot();
  const d = mkdir(root, 'ut-e2e-worker-9f3a', { when: OLD });
  assert.deepStrictEqual(run(root), [d]);
  assert.ok(!fs.existsSync(d));
});

test('an old dir with a fresh -wal child is kept (a live till is still writing)', () => {
  const root = mkroot();
  const d = mkdir(root, 'ut-e2e-worker-live', { when: OLD, children: [{ name: 'unitill-pos.db-wal', when: YOUNG }] });
  fs.utimesSync(d, OLD, OLD);
  assert.deepStrictEqual(run(root), []);
  assert.ok(fs.existsSync(d));
});

test('a symlink named ut-e2e-worker-link to an old marker dir is not followed', (t) => {
  const root = mkroot();
  const outside = mkroot();
  const target = mkdir(outside, 'tmp.Target', { marker: '.ut-e2e-bin', when: OLD });
  try {
    fs.symlinkSync(target, path.join(root, 'ut-e2e-worker-link'), 'dir');
  } catch {
    t.skip('cannot create symlinks here');
    return;
  }
  assert.deepStrictEqual(run(root), []);
  assert.ok(fs.existsSync(target), 'the link target survives');
});

test('gocache-x (the owner\'s tool cache) is never swept', () => {
  const root = mkroot();
  const d = mkdir(root, 'gocache-x', { marker: '.ut-e2e-bin', when: OLD });
  assert.deepStrictEqual(run(root), []);
  assert.ok(fs.existsSync(d));
});

test('go-build123 directly under the root is kept (other Go tooling uses it too)', () => {
  const root = mkroot();
  const d = mkdir(root, 'go-build123', { when: OLD });
  assert.deepStrictEqual(run(root), []);
  assert.ok(fs.existsSync(d));
});

test('go-build123 inside ut-e2e-gotmp is removed', () => {
  const root = mkroot();
  const gotmp = path.join(root, path.basename(E2E_GOTMPDIR));
  fs.mkdirSync(gotmp);
  const d = mkdir(gotmp, 'go-build123', { when: OLD });
  const young = mkdir(gotmp, 'go-build456', { when: YOUNG });
  assert.deepStrictEqual(run(root, { gotmp }), [d]);
  assert.ok(fs.existsSync(young));
});

test('a dir owned by another user is skipped', { skip: typeof process.getuid !== 'function' }, () => {
  const root = mkroot();
  const d = mkdir(root, 'ut-e2e-worker-theirs', { when: OLD });
  assert.deepStrictEqual(run(root, { uid: process.getuid() + 1 }), []);
  assert.ok(fs.existsSync(d));
});

test('a removal error is logged and never thrown', { skip: process.platform === 'win32' || (process.getuid && process.getuid() === 0) }, () => {
  const root = mkroot();
  const inner = mkdir(root, 'ut-e2e-worker-ro', { when: OLD, children: [{ name: 'a' }] });
  fs.chmodSync(inner, 0o500); // cannot unlink children
  const logged = [];
  let removed;
  assert.doesNotThrow(() => { removed = run(root, { log: (m) => logged.push(m) }); });
  fs.chmodSync(inner, 0o700);
  assert.deepStrictEqual(removed, []);
  assert.ok(logged.length > 0, 'the failure is logged');
});
