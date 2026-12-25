# Review: first-party publisher key compiled into every release build (ut-docs#8428)

Date: 2026-12-23, updated 2026-12-25 (merged origin/main, pushed, PR opened). Status: awaiting the independent review (Reviewer
role, different model). No release run.

Author: Claude Opus 5.5 (Dev). Reviewer: not yet assigned.

Branch: universal-till `feat/8428-publisher-key-ldflags` against `origin/main`.
This record covers the universal-till part only. The key pair (Terraform in
ut-infra, Key Vault secret), ut-cloud signing first-party releases at
approval and serving `/ui/api/publisher-key` are other parts of the same
card (owner decision on ut-docs#8428, 2026-12-23).

## What changed

1. `scripts/ci/resolve-publisher-key.sh` (+ `_test.sh`): resolves the key for
   `internal/buildinfo.FirstPartyPublisherKey` from the repository variable
   `UT_FIRST_PARTY_PUBLISHER_KEY`, cross-checked against
   `https://cloud.universaltill.com/ui/api/publisher-key` (bare or
   `{"data":...}` envelope; URL overridable by
   `UT_FIRST_PARTY_PUBLISHER_KEY_URL`). Same rules and output as
   `resolve-marketplace-key.sh`, plus: fails when the key equals the
   marketplace key (`UT_MARKETPLACE_KEY_HEX`, resolved earlier in the job).
2. `scripts/ci/guard-publisher-key-stamped.sh` (+ `_test.sh`): fails any
   build definition that stamps `MarketplacePublicKey` without
   `FirstPartyPublisherKey` on the same line. Copy of
   `guard-release-key-stamped.sh`.
3. Wiring: all 11 `MarketplacePublicKey` stamps now also stamp the publisher
   key; every job that resolves the marketplace key resolves the publisher
   key right after it; `release.yml` `verify-versions` (server binaries,
   Android `.so`) and the `.dmg` check fail a release whose `unitill-pos`
   lacks the resolved key.
4. Docs: `RELEASING.md` ("Compiled plugin keys"), `README.md`, comments in
   `internal/buildinfo/buildinfo.go`, `.goreleaser.yaml`, `Makefile`,
   `build-app.sh`, `build.gradle.kts`.

## TDD evidence

- `resolve-publisher-key_test.sh`: red before the script existed ("does not
  exist"); after the script, 14 behaviour checks green and 8 wiring checks
  red; all green after the wiring commit.
- `guard-publisher-key-stamped.sh`: red on the real tree before wiring (11
  unpaired stamps); green after (all 11 paired). Its `_test.sh` fixtures:
  Makefile, workflow, goreleaser, gradle and packaging-script stamps without
  the key fail; comments pass; an empty tree fails.
- `release-marketplace-key_test.sh`: new case, a server binary with the
  marketplace key but no publisher key fails `check()`.
- A local `go build -trimpath -tags release` with both `-X` values: both key
  strings are present in the binary, so the `verify-versions` byte check
  can find them.

## Checks run

`shellcheck scripts/ci/*.sh` (0 issues); the new and touched `_test.sh`
files; `guard-ci-tests-sandboxed.sh`; `guard-release-key-stamped.sh`,
`guard-builddate-stamped.sh`, `guard-channel-stamped.sh`;
`ios-testflight-workflow_test.sh`; `actionlint` on the five touched
workflows (0 findings, same as main; CI does not run actionlint);
`go test ./packaging/`, `./internal/plugins/marketplace/` (Makefile tests),
`./internal/buildinfo/`; gofmt/build/vet on `internal/buildinfo`.

## Not verified

- No release, nightly, TestFlight or Play run (cannot be run from a branch
  without publishing). The Android and iOS gomobile binds were not built
  locally; the gradle change was only read.
- On 2026-12-23 `https://cloud.universaltill.com/ui/api/publisher-key`
  answered HTTP 401 (the marketplace `signing-key` answered 200). Until
  ut-cloud serves it unauthenticated or the variable is set, every release,
  nightly, TestFlight and Play run fails at "Resolve first-party publisher
  key". The owner's decision wants that, but this branch must not merge
  before one of the two is in place.

## Findings

Independent review (separate agent, 2026-12-23): no blocker; guard and
scripts bite. Recorded and fixed so far:

- Should-fix, fixed: the build files accepted an EMPTY publisher key
  whenever the marketplace key was set (`build.gradle.kts`, `build-app.sh`,
  `Makefile`), and `play-publish.yml` / `ios-testflight.yml` have no
  post-build check. Now the Makefile `$(error)`s, `build-app.sh` exits 1, the
  gradle build `require`s it, and the iOS bind step refuses before
  `gomobile bind`. Red first, then green:
  `TestMakefile_MarketplaceKeyNeedsPublisherKey` (internal/plugins/marketplace,
  runs `make -n`), `TestMacosBuildApp_MarketplaceKeyNeedsPublisherKey`
  (packaging, runs the script's key block), a gradle check in
  `release-marketplace-key_test.sh`, a bind-step check in
  `ios-testflight-workflow_test.sh`.
- Not changed, by decision: no "pin required" rule; the release relies on
  the live key until ut-docs#8676 manages the variable through ut-infra.
  `RELEASING.md` states the consequence (a cloud outage blocks every
  release; a changed live key ships with only a warning).

(Reviewer to complete the full record.)

## 2026-12-25: updated to main, pushed

Merged `origin/main` (no conflict). Run again after the merge, all green:
`resolve-publisher-key_test.sh`, `guard-publisher-key-stamped_test.sh`,
`release-marketplace-key_test.sh`, `ios-testflight-workflow_test.sh`, the
guards `guard-publisher-key-stamped` (11 stamps paired),
`guard-release-key-stamped`, `guard-builddate-stamped`,
`guard-channel-stamped`, `guard-ci-tests-sandboxed`, shellcheck on the two
new scripts, `go test ./packaging/ ./internal/plugins/marketplace/
./internal/buildinfo/`. Not run: actionlint, a release or nightly run.

Merge condition, unchanged: on 2026-12-25 the endpoint still answers 401
(ut-cloud#1456 is not deployed) and the variable is not set, so merging now
breaks the nightly and every release at "Resolve first-party publisher key".
Merge after ut-cloud#1456 is live and the endpoint answers 200.

## 2026-12-25: test of the pin format check (branch `test/8428-publisher-key-pin-format`)

The security review found the pin format check in `scripts/ci/resolve-publisher-key.sh` (`is not 64 lowercase hex characters`) untested: case (f) used an uppercase pin while the live endpoint served the lowercase key, so the mismatch error fired and a missing format check would not have been seen.

Added `bad_pin` cases to `scripts/ci/resolve-publisher-key_test.sh`: uppercase, 63, 65 and 128 characters, not hex, `0x` prefix, a space before and after, and three pins with a line break (one carrying a second `NAME=value` line, which would otherwise be written to `$GITHUB_ENV`). Each is run with the live endpoint unreachable, serving the same text, and serving garbage, with and without `$GITHUB_ENV`: the script must end with the format error, print nothing and export nothing. Also: the refusal does not print the value, no request is made before the check, and a well-formed mixed pin is accepted.

No red against the script (the check was right and untested). Proof that the tests bite, each applied by hand and then restored:

| Mutant | Failing cases |
|---|---|
| format check removed | 68 |
| `^[0-9a-f]{64}` (no end anchor) | 25 |
| `[0-9a-f]{64}$` (no start anchor) | 19 |
| `^[0-9a-fA-F]{64}$` | 7 |
| `^[0-9a-f]{63,}$` | 19 |
| `^[0-9a-f]{64,}$` | 13 |
| `^[0-9a-z]{64}$` | 12 |
| `^.{64}$` | 31 |

Checks: `resolve-publisher-key_test.sh` all passed, shellcheck clean, guard ci-tests-sandboxed passes. Test only: no script or workflow change.

## 2026-12-25 (later): variable set, main merged, one guard finding fixed

- ut-cloud #1456 is live; `https://cloud.universaltill.com/ui/api/publisher-key` answers 200. The repository variable `UT_FIRST_PARTY_PUBLISHER_KEY` is set to the served public key and read back equal.
- Running the script steps of the CI `build` job locally found one real failure of this branch: `guard-pipefail-grep-q.sh` flagged `scripts/ci/ios-testflight-workflow_test.sh` (two `grep ... | head -1 | cut` lines added here). Red: `guard-pipefail-grep-q: 1 script(s)/step(s) pipe into an early-exit reader under pipefail`. Fixed with `sed -n 1p`; the guard and the iOS workflow test pass.
- Merged origin/main (with #3171, the vendored order schema).
