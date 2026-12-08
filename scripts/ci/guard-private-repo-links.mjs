#!/usr/bin/env node
// Fails when a tracked doc, page or string of a PUBLIC repo links to a
// github.com/universaltill/<repo> that is not on the public allow-list below
// (ut-docs#7841: public READMEs linked the PRIVATE ut-docs repo, so visitors
// got a 404 and an internal repo name leaked). A repo that is not listed is
// treated as private, so a new link needs a deliberate allow-list edit.
//
//   node scripts/ci/guard-private-repo-links.mjs            scan the tree
//   node scripts/ci/guard-private-repo-links.mjs --verify   also check every
//       allow-listed repo is really public (needs `gh`; run by hand, not in CI)
//
// This file and guard-private-repo-links_test.mjs are byte-identical in
// universal-till/scripts/ci and ut-translations/scripts/ci; only the
// per-repo private-repo-links.config.json differs. The canonical copy is
// universal-till (public, so any repo can fetch it). ut-website/scripts
// carries the predecessor until its follow-up card lands. Reference page:
// ut-docs `reference/public-repo-links.md`.
//
// Keep ALLOWED_PUBLIC_REPOS to repos whose visibility is PUBLIC: change it
// only after a --verify run, and edit every copy in the same session.
//
// Config (private-repo-links.config.json, next to this script):
//   root     repo root, relative to this directory
//   exclude  [{ "path": "dir/" | "file", "reason": "..." }] — a path ending
//            in "/" is a repo-relative prefix, otherwise an exact file; an
//            empty reason is an error.
// Reviewed exception: same-line `private-repo-link:allow <reason>`.
// Only git-tracked files are scanned; .go/.py/.sh are never scanned.
//
// --verify deliberately uses `gh api` (REST): `gh repo view` is GraphQL and
// is refused in agent sessions.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { execFileSync } from "node:child_process";

export const ALLOWED_PUBLIC_REPOS = new Set([
  "universal-till", "universal-core", "ut-website", "ut-translations", "ut-uptime", "modernc-libc",
  "ut-plugin-button-nosale", "ut-plugin-channel-demo", "ut-plugin-channel-demo-delivery",
  "ut-plugin-channel-shopify", "ut-plugin-export-mtd-uk", "ut-plugin-faq", "ut-plugin-import-eposnow",
  "ut-plugin-integration-ai", "ut-plugin-integration-webhook", "ut-plugin-language-de",
  "ut-plugin-language-es", "ut-plugin-language-pt", "ut-plugin-page-appointments",
  "ut-plugin-page-service-logbook", "ut-plugin-payment-demo", "ut-plugin-payment-eposnow",
  "ut-plugin-payment-qrpay", "ut-plugin-payment-stripe", "ut-plugin-payment-sumup",
  "ut-plugin-payment-zvt", "ut-plugin-tax-de", "ut-plugin-tax-uk", "ut-plugin-theme-buttons-left",
  "ut-plugin-theme-midnight", "ut-plugin-theme-screen-top", "ut-plugin-themes",
]);

const EXT = /\.(md|mdx|markdown|html|htm|tmpl|json|txt|yml|yaml|xml|toml|js|mjs|cjs|ts|css)$/i;
// github.com/<org>/<repo> and the raw/api hosts that name the same repo.
const LINK = /(?:github\.com[/:]|raw\.githubusercontent\.com\/|api\.github\.com\/repos\/)universaltill\/([A-Za-z0-9._-]+)/gi;
const MARKER = /private-repo-link:allow\s+(\S.*)$/;

function allowedByMarker(lineText) {
  const m = MARKER.exec(lineText);
  if (!m) return false;
  return m[1].replace(/-->|\*\//g, "").trim().length > 0;
}

export function findings(text, file, allowed = ALLOWED_PUBLIC_REPOS) {
  const out = [];
  const lines = text.split("\n");
  for (const m of text.matchAll(LINK)) {
    const repo = m[1].replace(/\.+$/, "").replace(/\.git$/i, "").toLowerCase();
    if (allowed.has(repo)) continue;
    const line = text.slice(0, m.index).split("\n").length;
    if (allowedByMarker(lines[line - 1])) continue;
    out.push(`${file}:${line}: links to non-allow-listed (private?) repo universaltill/${repo}`);
  }
  return out;
}

export function loadConfig(dir) {
  const cfg = JSON.parse(fs.readFileSync(path.join(dir, "private-repo-links.config.json"), "utf8"));
  const exclude = cfg.exclude || [];
  for (const e of exclude) {
    if (!e.path || !e.reason || !String(e.reason).trim()) {
      throw new Error(`private-repo-links.config.json: exclude ${JSON.stringify(e.path)} needs a non-empty reason`);
    }
  }
  return { root: path.resolve(dir, cfg.root || "../.."), exclude };
}

function excluded(rel, exclude) {
  return exclude.some((e) => (e.path.endsWith("/") ? rel.startsWith(e.path) : rel === e.path));
}

export function scan(root, exclude = []) {
  const top = execFileSync("git", ["-C", root, "rev-parse", "--show-toplevel"]).toString().trim();
  if (fs.realpathSync(root) !== fs.realpathSync(top)) {
    throw new Error(`root ${root} is not the git top level (${top}); fix "root" in private-repo-links.config.json`);
  }
  const files = execFileSync("git", ["-C", root, "ls-files", "-z", "--cached"], { maxBuffer: 1 << 28 })
    .toString().split("\0").filter(Boolean);
  if (!files.length) throw new Error(`no tracked files under ${root}; fix "root" in private-repo-links.config.json`);
  const bad = [];
  for (const rel of files) {
    if (!EXT.test(rel) || excluded(rel, exclude)) continue;
    const abs = path.join(root, rel);
    if (!fs.existsSync(abs) || !fs.statSync(abs).isFile()) continue;
    bad.push(...findings(fs.readFileSync(abs, "utf8"), rel));
  }
  return bad;
}

if (fs.realpathSync(process.argv[1]) === fs.realpathSync(fileURLToPath(import.meta.url))) {
  let bad;
  try {
    const cfg = loadConfig(path.dirname(fileURLToPath(import.meta.url)));
    bad = scan(cfg.root, cfg.exclude);
  } catch (e) {
    console.error("guard-private-repo-links: ERROR " + e.message);
    process.exit(2);
  }
  let unverified = false;
  if (process.argv.includes("--verify")) {
    for (const r of ALLOWED_PUBLIC_REPOS) {
      try {
        const v = execFileSync("gh", ["api", `repos/universaltill/${r}`, "--jq", ".visibility"], { stdio: ["ignore", "pipe", "pipe"] }).toString().trim();
        if (v !== "public") bad.push(`allow-list: universaltill/${r} is ${v}, not public`);
      } catch (e) {
        unverified = true;
        console.error(`guard-private-repo-links: could not verify universaltill/${r}: ${String(e.message).split("\n")[0]}`);
      }
    }
  }
  if (bad.length) {
    console.error("guard-private-repo-links: FAIL\n" + bad.join("\n") +
      "\nA public repo must not link a private repo (404 for visitors). Write the record as plain text (ADR-0047, ut-docs#3046), or add a reviewed same-line `private-repo-link:allow <reason>`.");
    process.exit(unverified ? 2 : 1);
  }
  if (unverified) process.exit(2);
  console.log("guard-private-repo-links: ok");
}
