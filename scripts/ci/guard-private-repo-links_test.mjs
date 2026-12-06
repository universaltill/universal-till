import test from "node:test";
import assert from "node:assert/strict";
import { findings, scan, loadConfig, ALLOWED_PUBLIC_REPOS } from "./guard-private-repo-links.mjs";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { execFileSync, spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

// Assembled so this file holds no literal private-repo URL (it is scanned too).
const GH = "github.com/" + "universaltill/";
const HERE = path.dirname(fileURLToPath(import.meta.url));

function tmpRepo(t, files, { track = true } = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "prl-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  execFileSync("git", ["init", "-q", root]);
  for (const [rel, body] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(root, rel)), { recursive: true });
    fs.writeFileSync(path.join(root, rel), body);
  }
  if (track) execFileSync("git", ["-C", root, "add", "-A"]);
  return root;
}

test("flags a private ut-docs link with file:line", (t) => {
  const root = tmpRepo(t, { "README.md": `a\nb [x](https://${GH}ut-docs/blob/main/a.md)\n` });
  const bad = scan(root);
  assert.equal(bad.length, 1);
  assert.match(bad[0], /^README\.md:2:/);
});
test("flags raw, .git, other private repos and mixed case", () => {
  assert.equal(findings(`https://raw.githubusercontent.com/` + "universaltill/" + `ut-cloud/main/x`, "a").length, 1);
  assert.equal(findings(`https://${GH}ut-cloud`, "a").length, 1);
  assert.equal(findings(`https://${GH}ut-infra.git`, "a").length, 1);
  assert.equal(findings(`https://github.com/Universal` + `Till/ut-docs/blob/main/adr`, "a").length, 1);
  assert.equal(findings(`git@github.com:` + `universaltill/ut-docs.git`, "a").length, 1);
});
test("allows public repos, plugin repos, other orgs and bare mentions", () => {
  assert.deepEqual(findings(`https://${GH}universal-till/blob/main/x.md`, "a"), []);
  assert.deepEqual(findings(`https://${GH}ut-plugin-faq https://github.com/other/ut-docs`, "a"), []);
  assert.deepEqual(findings(`see https://${GH}universal-till.`, "a"), []);
  assert.deepEqual(findings(`see https://github.com/universaltill/Universal-Till/issues`, "a"), []);
  assert.deepEqual(findings("ut-docs#4320 and ut-docs `reference/x.md`", "a"), []);
});
test("same-line marker with a reason passes; without a reason fails", () => {
  assert.deepEqual(findings(`https://${GH}ut-docs <!-- private-repo-link:allow stale example -->`, "a"), []);
  assert.deepEqual(findings(`https://${GH}ut-docs // private-repo-link:allow stale example`, "a"), []);
  assert.equal(findings(`https://${GH}ut-docs <!-- private-repo-link:allow -->`, "a").length, 1);
  assert.equal(findings(`https://${GH}ut-docs private-repo-link:allow`, "a").length, 1);
  assert.equal(findings(`https://${GH}ut-docs private-repo-link:allowx`, "a").length, 1);
  assert.equal(findings(`ok <!-- private-repo-link:allow r -->\nhttps://${GH}ut-docs`, "a").length, 1);
});
test("config excludes: prefix and exact file pass, other paths fail, empty reason errors", (t) => {
  const body = `https://${GH}ut-docs`;
  const root = tmpRepo(t, { "docs/code-reviews/x.md": body, "config/surfaces.json": body, "docs/other.md": body });
  const exclude = [{ path: "docs/code-reviews/", reason: "r" }, { path: "config/surfaces.json", reason: "r" }];
  const bad = scan(root, exclude);
  assert.equal(bad.length, 1);
  assert.match(bad[0], /^docs\/other\.md:1:/);
  const cfgDir = fs.mkdtempSync(path.join(os.tmpdir(), "prlc-"));
  t.after(() => fs.rmSync(cfgDir, { recursive: true, force: true }));
  fs.writeFileSync(path.join(cfgDir, "private-repo-links.config.json"),
    JSON.stringify({ root: ".", exclude: [{ path: "a/", reason: " " }] }));
  assert.throws(() => loadConfig(cfgDir), /reason/);
});
test("scan throws on a root that is not the repo top level, and on no tracked files", (t) => {
  const root = tmpRepo(t, { "sub/README.md": "clean\n" });
  assert.throws(() => scan(path.join(root, "sub")), /top level|toplevel/i);
  const empty = tmpRepo(t, {}, { track: false });
  assert.throws(() => scan(empty), /no tracked files/i);
  const plain = fs.mkdtempSync(path.join(os.tmpdir(), "prlp-"));
  t.after(() => fs.rmSync(plain, { recursive: true, force: true }));
  assert.throws(() => scan(plain));
});
test("untracked files and .go/.py/.sh files are ignored", (t) => {
  const body = `https://${GH}ut-docs/issues/999`;
  const root = tmpRepo(t, { "x_test.go": body, "t.py": body, "s.sh": body });
  assert.deepEqual(scan(root), []);
  const root2 = tmpRepo(t, { "README.md": body, "ok.txt": "clean\n" }, { track: false });
  execFileSync("git", ["-C", root2, "add", "ok.txt"]);
  assert.deepEqual(scan(root2), []);
});
test("CLI: exit 1 with file:line on a bad tree, exit 0 and ok on a clean tree", (t) => {
  const run = (files) => {
    const root = tmpRepo(t, { ...files, "scripts/ci/private-repo-links.config.json": JSON.stringify({ root: "../..", exclude: [] }) });
    for (const f of ["guard-private-repo-links.mjs"]) fs.copyFileSync(path.join(HERE, f), path.join(root, "scripts/ci", f));
    execFileSync("git", ["-C", root, "add", "-A"]);
    return spawnSync("node", [path.join(root, "scripts/ci/guard-private-repo-links.mjs")], { encoding: "utf8" });
  };
  const bad = run({ "README.md": `x\n[a](https://${GH}ut-docs)\n` });
  assert.equal(bad.status, 1);
  assert.match(bad.stderr, /README\.md:2:/);
  const ok = run({ "README.md": "clean\n" });
  assert.equal(ok.status, 0);
  assert.match(ok.stdout, /ok/);
});
test("allow-list holds no known private repo", () => {
  for (const r of ["ut-docs", "ut-cloud", "ut-infra", "ut-my-shop", "ut-admin-app", "bug-reports", "plugin-sdk", "ut-market-place"]) {
    assert.ok(!ALLOWED_PUBLIC_REPOS.has(r), r);
  }
});
