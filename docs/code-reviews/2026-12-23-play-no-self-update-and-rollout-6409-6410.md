# 2026-12-23 Google Play: no self-update fence and the staged production rollout, built but shut (ut-docs#6409, ut-docs#6410)

Branch `feat/6380-store-release` (epic ut-docs#6380, ADR-0194). Independent
review of the uncommitted change; the reviewer did not write it.

## What shipped

A. ut-docs#6409, fence before ut-docs#8494 (no-tap sideload updates):

- `android/scripts/check-aab.sh` fails a bundle whose manifest declares
  `REQUEST_INSTALL_PACKAGES`, `UPDATE_PACKAGES_WITHOUT_USER_ACTION`,
  `INSTALL_PACKAGES` or `DELETE_PACKAGES`, each matched by its exact
  `android.permission.` name (both dump formats: aapt2 xmltree and bundletool
  XML).
- `android/app/src/play/AndroidManifest.xml` removes the three new
  permissions (`tools:node="remove"`), next to the existing
  `REQUEST_INSTALL_PACKAGES` removal.
- New `scripts/ci/guard-android-play-no-self-update.sh` (+ test, in ci.yml):
  no install API or permission in any source set except `src/sideload` and
  the test sets; the play manifest keeps the four removals; Gradle wires
  `src/sideload` only into arm64, armv7 and universal.
- `PlayBuildHasNoSelfUpdateTest` extended with the same tokens.

B. ut-docs#6410:

- `.github/workflows/play-publish.yml`: inputs `production_action`
  (none/start/increase/halt/resume/complete, default none) and
  `production_fraction` (0.05/0.2/0.5); a fifth job `production` in
  environment `play-production` (Google WIF as the production service
  account, `id-token: write` there only). The internal jobs are skipped when
  an action is set; the production job is skipped when none is set.
- New Go program `scripts/play-rollout` (standard library only): one run is
  one Play edit (insert, read internal and production tracks, decide, update
  production, commit; edit deleted otherwise). Refuses everything, a dry run
  included, until `store-release/play.opened` exists and names a card.
- `scripts/ci/guard-store-private.sh` rule `play-production-switch`: the
  opening file cannot exist without `store-release:allow <card>` in
  play-publish.yml; the program must test the file.
- `scripts/ci/play-version-code.sh`: the one derivation of the Play
  versionCode (base*10+5) for the build job and the production job.
- Docs: `android/README.md`, `RELEASING.md`, the workflow header.

## Findings

| # | Severity | Where | Finding | Status |
|---|---|---|---|---|
| 1 | Medium | `.github/workflows/play-publish.yml` production job | The Google login (`google-github-actions/auth`) ran BEFORE the program's shut check. With Google Play shut, an approved dispatch still minted a production access token, and only then was refused. Same for an API dispatch with an action outside the choice list: validated only after the login. | Fixed |
| 2 | Medium | `scripts/ci/guard-android-play-no-self-update.sh` TOKENS | The raw intent action string `Intent("android.intent.action.INSTALL_PACKAGE")` (and the uninstall twin) and Kotlin's property form `packageManager.packageInstaller` passed the guard in `src/main`. | Fixed |
| 3 | Medium | same file, Gradle check | The source-set name was taken from the nearest `for (x in listOf(...))` within 8 lines above, not from the enclosing block. A `getByName("play") { java.srcDir("src/sideload/java") }` block placed right under the sideload loop passed (credited to arm64/armv7/universal). | Fixed |
| 4 | Low | `scripts/ci/play-version-code.sh` | Bash arithmetic wraps at 2^64: `18446744073709551617.0.0` gave `1000000 10000005`, `9223372036854775808.0.0` gave `0 5`. The old inline code wrapped the same way. Only a dry run could reach it (an upload needs a release tag on main), but the script is now the one derivation. | Fixed |
| 5 | Low | `scripts/play-rollout/main_test.go` | "Writes are never retried" was proved only for HTTP 500 answers; mutating `attempts = 3` onto writes survived because a network error on PUT/commit was untested. | Fixed (test) |
| 6 | Low | `scripts/play-rollout/main.go` commit | `edits.commit` is sent with no `changesInReviewBehavior`; Google's default is `CANCEL_IN_REVIEW_AND_SUBMIT`, so a production action would silently cancel anything the owner has in review in Play Console. `ERROR_IF_IN_REVIEW` for start/increase/resume/complete (keep the default for halt) is the safer choice. | Left for the opening card ut-docs#6411 (path is shut; owner's call) |
| 7 | Low | workflow header / ut-infra | `GOOGLE_PLAY_WIF_PROVIDER` and `GOOGLE_PLAY_PRODUCTION_SA` in `play-production` exist only on the ut-infra branch `feat/6380-store-envs`, not on ut-infra main. Until applied the login fails closed. | Left: merge and apply the ut-infra branch before ut-docs#6411 |
| 8 | Low | production job | Every action, halt included, and every dry run waits for the owner's approval. Halting from CI is therefore not instant; Play Console stays the first halt path (RELEASING.md says so). | Accepted |
| 9 | Low | production job auth step | `google-github-actions/auth` writes its credentials file into the workspace by default (same as the existing upload job). Only the prebuilt binary runs after it. `create_credentials_file: false` would be tighter for both jobs. | Left (consistency with the internal job; separate change) |
| 10 | Low | source guard | A string built at runtime (`"...INSTALL_" + "PACKAGE"`, the APK MIME type split across lines) is not seen. Now written in the guard header; `PlayBuildHasNoSelfUpdateTest` (classpath) and `check-aab.sh` (built manifest) are the other fences. | Accepted, documented |
| 11 | Low | `PlayBuildHasNoSelfUpdateTest.kt` | Its token list does not carry the forms added in finding 2. | Left (the shell guard runs on every PR without the SDK) |

### Fixes (red first)

1. `TestPreflight_ChecksWithoutTokenAndSendsNothing` (new). Red:
   `bad arguments: flag provided but not defined: -preflight`. Then
   `-preflight` in `realMain`: after the shut check and every input check it
   prints one line and exits 0 without reading the token or building a
   client. Workflow step "Preflight, Google Play opened and inputs valid (no
   token yet)" runs it between the build step and the login.
   `play-publish-workflow_test.sh` red first (`no token-free preflight step`,
   `step order: ... Build the rollout program | - id: auth`), then green;
   new mutants `prod-no-preflight`, `prod-preflight-holds-token`,
   `prod-preflight-step-renamed`. The existing mutant `prod-no-pipefail` was
   re-anchored on the run step (`... play-rollout" -package`), because the new
   preflight step is now the first `set -euo pipefail` match. A mutant that
   removes the preflight's exit is killed by the Go test (`exit 2 ...
   PLAY_ACCESS_TOKEN is not set`).
2. Guard test: four new cases, red (`exit 0, want 1`) for the raw install
   action, `packageInstaller` and the raw uninstall action. Patterns now
   `[Pp]ackageInstaller` and
   `(?:ACTION_|android\.intent\.action\.)(?:UN)?INSTALL_PACKAGE`. The real
   tree still passes (only KDoc mentions in `src/main`).
3. Guard test: a `getByName("play")` block under the loop, red (`exit 0`).
   The Gradle check now walks out through the enclosing blocks by brace
   depth; the first header that names a literal set (a `${...}` name is not
   literal) or loops over `listOf(...)` decides. The real
   `build.gradle.kts` (loop + `getByName(f)` + the `test${...}` set) passes.
4. `play-version-code_test.sh`: three wrap cases, red (`accepted (1000000
   10000005)`). Each part is now limited to 9 digits.
5. `TestWritesAreNeverRetried_ReadsAre`: the fake closes the connection on
   PUT and on commit; each is sent once. Mutant `attempts = 3` for writes now
   fails (`sent 3 times after a network error`).

## Extra verification

- Shut path: no opening file, empty file, file without `ut-docs#N`, a
  directory at that path: refused before any request (Go tests). Path is a
  constant, cwd-relative to the checkout root (the job's default working
  directory); no flag or env var can move it; unknown flags are refused. A
  symlink `store-release/play.opened` pointing at a file that names a card is
  caught by `guard-store-private.sh` (it reports the missing workflow
  marker), checked by hand.
- `play-production-switch` is real: with `store-release/play.opened`
  present, the real guard fails; with the marker check mutated to `elif
  false`, the guard passes (restored afterwards; the tracked
  `store-release/microsoft.opened` untouched).
- The four `store-release:allow ut-docs#6411` markers in `main.go` are
  same-line exemptions, exactly the `scripts/asc-submit` pattern (four marked
  constants for ut-docs#6414 while the App Store is shut). The guard tests
  show another script, a workflow `--track production` and a Gradle promote
  still fail next to the tool. The workflow carries no marker, so the opening
  file cannot land without a workflow change.
- Play Developer API, checked against Google's pages:
  `edits.tracks.update` is `PUT .../applications/{packageName}/edits/{editId}/tracks/{track}`
  with a `Track` body
  (https://developers.google.com/android-publisher/api-ref/rest/v3/edits.tracks/update);
  `edits.commit` is `POST .../edits/{editId}:commit` with an empty body
  (https://developers.google.com/android-publisher/api-ref/rest/v3/edits/commit);
  `versionCodes` are int64 strings, `userFraction` is `0 < fraction < 1` and
  may be set only for `inProgress` or `halted`
  (https://developers.google.com/android-publisher/api-ref/rest/v3/edits.tracks);
  the staged-rollout bodies (start, increase, halt, complete) carry only the
  release being changed, and resume is "setting its status back to
  inProgress" (https://developers.google.com/android-publisher/tracks).
  The program matches: complete drops `userFraction`, halt keeps it (allowed),
  resume keeps it.
- First production release: Play Console Help says "Staged rollouts can only
  be used for app updates, not when publishing an app for the first time"
  (https://support.google.com/googleplay/android-developer/answer/6346149).
  `start` refuses with "this would be the first production release ... the
  owner publishes the first production release in Play Console".
- Redirects are not followed (3xx is an error), so the bearer header never
  reaches another host; the token is never printed (it is replaced in any
  echoed body; the summary gets stdout only).
- Workflow: every `uses:` SHA-pinned; hosted runners only; inputs reach
  scripts by `env:` only; `id-token: write` only in sign, upload and
  production; `persist-credentials: false`; Go built with `GOPROXY=off`,
  `GOTOOLCHAIN=local`, no cache, before the login.
- release.yml dispatches with `version` and `dry_run` only: the input default
  `none` applies, so only the internal jobs run; the concurrency group and
  run-name expressions also treat an empty value as none.
- versionCode: old inline code (`git show HEAD:.github/workflows/play-publish.yml`)
  vs `play-version-code.sh`, run in bash: identical for 0.45.0, 0.44.3,
  1.0.0, 1.02.003, 12.34.56, 0.0.1, 209.999.999 and the refusals 210.0.0,
  1.1000.0, 99999.0.0, v1.2.3, 1.2, empty. They differ only where the old code
  was wrong: `0.045.0` (old: octal, 37000), `1.08.0` and `1.0.09` (old: bash
  error, empty base), and the 2^64 wrap (finding 4). The build job writes the
  same four outputs (`version`, `version_base`, `version_code`,
  `source_sha`) that sign and upload read.
- Run name: for the internal path it is unchanged; `promote-stores.sh` matches
  `play-publish X.Y.Z dry_run=false` exactly, so a production run
  (`... production=start`) is never taken for the internal upload.
- Play manifest goldens: `tools:node="remove"` for a permission that nothing
  merges in leaves the merged manifest, and so
  `android/app/golden/playRelease-manifest.txt`, unchanged (the existing
  `REQUEST_INSTALL_PACKAGES` removal is the precedent). Not rebuilt locally.

## Gates (this worktree, after the fixes)

- `gofmt -l scripts/play-rollout`: no output. `go vet ./scripts/play-rollout`: clean.
  `go test -race -count=1 ./scripts/play-rollout`: ok.
- `shellcheck scripts/ci/*.sh`: 0 issues. `android/scripts/check-aab.sh` has
  six info-level notes, identical on the base commit.
- `actionlint .github/workflows/play-publish.yml`: clean (release.yml and
  ci.yml report four older warnings on lines this change does not touch).
- `play-publish-workflow_test.sh`, `play-publish-workflow_mutation_test.sh`,
  `play-upload_test.sh`, `play-version-code_test.sh`,
  `guard-store-private_test.sh`, `guard-android-play-no-self-update_test.sh`,
  `android/scripts/check-aab_test.sh`: pass.
- `guard-store-private.sh`, `guard-android-play-no-self-update.sh` on the real tree: pass.
- Every guard in ci.yml's `build` job run on this tree: 75 of 76 pass;
  `guard-sdk-hostfns.sh` fails only because it reads the sibling
  `../ut-docs` checkout, which is on another branch here (unrelated).
- Every `scripts/ci/*_test.sh` and `android/scripts/*_test.sh`, run on two
  clean temporary worktrees of `028332cc3` (one as is, one with the author's
  change applied, before these fixes): the same 10 fail on both, all macOS
  BSD `sed -i` / `date -d` problems (checked by hand on several):
  guard-android-backup-rules, guard-android-i18n, guard-apt-ubuntu-sources,
  guard-competitor-naming, guard-help-breadcrumbs, guard-help-terms,
  guard-never-register, guard-pipefail-grep-q, ios-screenshot-bridge,
  release-orphan-tag-sweep. The author named eight; the last two fail on the
  base commit too. No test fails only with the change.
- `git diff --stat` + untracked files: no Go package other than
  `scripts/play-rollout` changed, so `go test ./internal/plugins` was not run.

## Not verified

- That `tracks.update` with only the changed release keeps the completed
  release on the production track. Google's examples use exactly this form,
  but the reference page does not state replacement semantics.
- `PlayBuildHasNoSelfUpdateTest` and the manifest goldens were not run (they
  need the Android SDK and the gomobile `.aar`); android-ci runs them.
- Whether a production run waiting for the owner's approval holds the job's
  concurrency group (so that a later dispatch waits or replaces it).

Pre-flight: Platform/capability claim: `android/README.md` updated (who
updates which build, the three checks), `universal-till/README.md` n/a (no
claim changed), ut-website n/a (no public claim); till user-visible
behaviour n/a (CI and build only, no screen, no `web/help/` topic); en.json
n/a; ADR n/a (implements ADR-0194, no amendment); release docs:
`RELEASING.md` updated; follow-ups: findings 6 and 7 belong to the opening
card ut-docs#6411; review record: this file.

## Verdict

Safe to push after the fixes above. The production path cannot reach Google
while `store-release/play.opened` is absent: the preflight refuses before the
login and the program refuses again before any request, and the opening file
cannot appear without the workflow marker. The internal upload path is
unchanged.
