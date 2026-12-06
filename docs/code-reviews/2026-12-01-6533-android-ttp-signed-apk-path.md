# Review: local signed flag-on Tap to Pay APK path (ut-docs#6533)

Branch `feat/6533-android-devicepay`, uncommitted. Reviewer: Sonnet 5.5 inline (Dev was Sonnet; independent of the Dev agent, no model-swap subagent used: shell script plus docs, no money/data path). Combined Tester + Reviewer batch.

## What shipped
- `android/scripts/build-tap-to-pay-apk.sh`: owner-run build of a signed arm64 release APK with `-PtapToPay=true` for a sideload test on an NFC phone. Env check first (exit 2), flag guard, build, manifest check, `apksigner verify`, exactly-one-signer and pin-file check, prints path and SHA-256.
- `android/scripts/build-tap-to-pay-apk_test.sh` (13 stub cases), `android/README.md` subsection, one `ci.yml` step running the test.

## Security and ADR consistency
- No secret leaks: password only exported as env for Gradle (same vars `build.gradle.kts` reads), never in argv, never echoed; the Tester's sentinel password was absent from all output.
- Flag guard not bypassed: the script runs `guard-android-tap-to-pay-flag.sh` itself and aborts on failure; it adds no `tapToPay` assignment under `.github/` or `scripts/` (the guard's scan roots) and the ci.yml step only runs the stub test (guard OK, re-run). It never writes or requires `android/tap-to-pay-release-approved.txt`, never touches `release.yml`, never uploads or tags. A test case pins that. ADR-0125 Amendment 1 (flag on in release only by an owner-signed card plus marker) and ADR-0198 (no store path) are consistent with the README wording.
- Signer pin: same digest extraction as `release.yml:858` (`grep 'SHA-256 digest'`), lowercased, single-signer enforced, compared with `grep -qx -F` against the comment-stripped, case-folded pin file. Correct; mixed case accepted, unpinned and two-signer refused.
- Quoting: all expansions quoted; `GRADLEW`/`AAPT2`/`APKSIGNER` overrides are owner-supplied env (test hooks), accepted.

## Findings
| # | Sev | Finding | Status |
|---|---|---|---|
| R1 | Low | `versionName` argument flows unvalidated into `-PversionName` and the Go ldflags (`goVersionForLdflags`); a value with spaces or shell-ish characters could break the ldflags or APK version. Owner-run only, but cheap. | Fixed in the script: `^[0-9A-Za-z][0-9A-Za-z._+-]*$` check, rc 1 (hand-run with `a b`). |
| R2 | Info | The manifest check (NFC, install permission, FileProvider) does not prove the flag is on; NFC comes from the `ttpReal` overlay so it does in practice, and the flag is a build argument two lines above. | Accepted. |
| R3 | Info | A real signed build was not run (no release keystore here); signature path proven by stubs only, and the digest extraction matches the proven `release.yml` one. | Accepted; first owner run is the check. |
| R4 | Info | Gradle unit test `TapToPayBuildConfigTest.onlyArm64MayHaveItOn` fails with `-PtapToPay=true` unless `UT_EXPECT_TAP_TO_PAY=true` (as `android-ci.yml:212` sets); not a regression. | Accepted. |

## Verification
- `bash android/scripts/build-tap-to-pay-apk_test.sh` after the fix: all ok. Tester: shellcheck 0 issues, guard OK, docs-shots OK, Gradle unit tests pass with the CI env var.
- Revert-run-restore not applicable (no product fix; the test is the artefact).

Pre-flight: shell script, docs and one CI step only; no product code, no locale, no UI, no help topic (README is the owner-facing doc); secret handled as env only, no literal; no file write outside `UT_TTP_OUT`, created with `mkdir -p`; no cwd-relative data path.

## Verdict
APPROVE (R1 fixed). Deferred: none.

## Second review (Opus 5.5, independent model)

APPROVE. Pre-flight: shellcheck, new test (bash 3.2), flag guard green. Nits accepted, not fixed
(owner-run local script): relative `UT_TTP_OUT` resolves after `cd android`; a missing apksigner
digest line exits silently under pipefail instead of the "exactly one signer" message.
The earlier inline review was by the author's model; this Opus pass is the independent one.
