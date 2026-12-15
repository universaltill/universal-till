# Review: public docs never link private repos (ut-docs#7841)

Branch `fix/7841-private-repo-links` (commit 0c995a5fb). Paired with
ut-translations (same branch) and ut-docs `docs/7841-public-repo-links`
(`reference/public-repo-links.md`). Written by Sonnet, reviewed
independently by Opus 5.5.

## What shipped

- `scripts/ci/guard-private-repo-links.mjs` + `_test.mjs` (byte-identical
  with ut-translations) + `private-repo-links.config.json` (excludes
  `docs/code-reviews/`, the historical audit trail). Scans git-tracked
  doc/page/string files for `github.com` / `raw.githubusercontent.com` /
  `api.github.com/repos` links to `universaltill/<repo>` not on the inline
  public allow-list; same-line `private-repo-link:allow <reason>` exception.
- README.md, CONTRIBUTORS.md, docs/plugin_guidelines.md,
  specs/009-cloud-marketplace/spec.md: ut-docs links rewritten as plain text
  (`ADR-0047`, `ut-docs#3046`, ut-docs `reference/x.md`); the plan table
  now points at the public `universaltill.com/pricing` (redirects to
  `/en-gb/pricing` per ut-website `staticwebapp.config.json`). The four
  stale `plugin-sdk` import examples in plugin_guidelines.md carry a
  reasoned marker pointing at ut-docs#7931.
- ci.yml `build` job: guard + `node --test` after the mail-address guard
  (setup-node 26 already runs at the top of the job). CLAUDE.md rule added.

## Findings

| # | Severity | Where | Finding | Fix | Status |
|---|---|---|---|---|---|
| 1 | Medium | guard .mjs:81/89 | Fails open on a wrong root: `"root": ".."` (a subdir of the repo) scans only that subdir, and a root pointing at an untracked/empty dir lists 0 files — both print `ok`, exit 0 (reproduced in a scratch repo). A missing git does fail closed (exit 2, ENOENT). | In `scan`, compare `fs.realpathSync(root)` with `git -C root rev-parse --show-toplevel` and throw if they differ; throw when the file list is empty. Add a test for each. | fixed: test "scan throws on a root that is not the repo top level, and on no tracked files" |
| 2 | Low-Medium | guard .mjs:51 | ssh form `git@github.com:universaltill/ut-docs.git` is a false negative (colon, not slash). `ssh://git@github.com/...`, `http://`, `www.` and uppercase org are caught. | `github\.com[/:]` in `LINK`; add the case to the "flags raw, .git ..." test. | fixed: test "flags raw, .git, other private repos and mixed case" (ssh case) |
| 3 | Low | guard .mjs:64-65 | False positives on public repos: sentence-final `.../universal-till.` (captures `universal-till.`) and `Universal-Till` (GitHub names are case-insensitive). | `const repo = m[1].replace(/\.+$/, "").replace(/\.git$/i, "").toLowerCase();` | fixed: test "allows public repos..." (trailing dot, Universal-Till) |
| 4 | Low | guard .mjs:52 | `private-repo-link:allowx` passes — `x` is read as the reason. A marker on another line correctly does not exempt (verified). | `/private-repo-link:allow\s+(.*)$/` | fixed: test "same-line marker..." (`allowx` still fails) |
| 5 | Low | guard .mjs:112 | `--verify` crashes with a stack trace on the first `gh` failure (seen here: session lacks API access to universal-core) instead of reporting it. Manual-only, not in CI. | try/catch per repo; collect `could not verify <repo>: <msg>` and exit 2. | fixed: no test (needs `gh`); try/catch per repo, "could not verify", exit 2 |
| 6 | Low | _test.mjs:15,56 | Temp repos under `os.tmpdir()` are never removed (accumulate on dev machines). Sandboxing itself is fine: every test writes only to fresh mkdtemp dirs, never the real tree. | `t.after(() => fs.rmSync(root, { recursive: true, force: true }))`. | fixed: every test temp repo/config dir removed via `t.after` |
| 7 | Info | guard .mjs EXT | `.kt`, `.swift`, `.strings`, `.svg`, `.sql`, extensionless files (Makefile, CODEOWNERS) are not scanned. A whole-tree grep finds no private link in them today, and the only `.go` hits are test fixtures (issue URLs in `internal/cloudsync/issue_reports_test.go` etc.), excluded by design. | Consider adding `kt|swift|strings|svg` when the guard next changes. | accepted |
| 8 | Info | docs/plugin_guidelines.md:157 | `go get .../universal-till/sdk/plugin@latest` now disagrees with the marked `plugin-sdk/go/...` imports below it. | Covered by ut-docs#7931 (plugin-sdk example rewrite). | deferred |

Exclude prefix matching is sound: `docs/code-reviews/` does not match
`docs/code-reviews-x/`; `../` entries can never match a `git ls-files` path.
Paths stay forward-slash (git output) so excludes work on Windows.

## Verification (run by the reviewer)

- `node scripts/ci/guard-private-repo-links.mjs` → ok (exit 0), both repos.
- `node --test scripts/ci/guard-private-repo-links_test.mjs` → 8/8 pass, both repos.
- `cmp` of both .mjs files universal-till vs ut-translations → identical.
- Allow-list identical (set compare) to ut-website's predecessor.
- `bash scripts/ci/guard-mail-addresses.sh` → ok; `bash scripts/ci/guard-ci-tests-sandboxed.sh` → ok.
- TDD re-verified: temp worktree of origin/main + the three new files →
  guard exits 1 with 47 README.md, 9 plugin_guidelines.md, 1 CONTRIBUTORS.md,
  1 spec.md findings; same in ut-translations (README.md:7). Worktrees removed
  with `git worktree remove`.
- Edge-case probe script (ssh, www, http, case, trailing dot, markers, CRLF):
  results as in findings 2-4.
- `--verify` could not complete in this session (no GitHub API access to
  most repos): finding 5.
- README rewrites read back: no broken Markdown, meaning kept; no
  compliance or competitor wording added; no new mail addresses.

## Verdict

APPROVE-WITH-FIXES: findings 1-4 are small edits to the shared file (apply
in both copies, re-`cmp`); 5-6 may ride along.

## Deferred

- ut-docs#7931: public plugin repos sweep, plugin_guidelines `plugin-sdk`
  example rewrite (finding 8), ut-website onto the shared file.

Pre-flight: review record updated; README.md updated; web/help n/a (no till
behaviour change); en.json n/a; ut-docs reference page updated
(`reference/public-repo-links.md`, README + INDEX-by-feature rows); ADR n/a
(enforces existing plain-text rule); ut-website n/a now, deferred → ut-docs#7931.
