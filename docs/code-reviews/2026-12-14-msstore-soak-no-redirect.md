# Review: Store soak fails on any redirect (2026-12-14)

## What shipped
Partner Center rejects a package URL that redirects. The submit and verify scripts already use the direct `unitillinstallers` blob URL; `scripts/ci/msstore-soak.sh` still followed redirects and only failed if the target changed, so a stable redirect would have passed. It now fails the check on any redirect (`%{num_redirects}` above 0, named in the error) and no longer follows redirects on the ranged GET and download. The dead "redirect target changed" comparison was removed. `msstore-soak_test.sh` now serves directly (like the blob) and has a stable-redirect-fails case.

## Review
Independent reviewer (Opus; code written by Sonnet): all soak cases pass, shellcheck clean, mutations (drop the check, fake num_redirects, remove `-L` on HEAD) are caught, msstore-verify/submit/workflow/promote tests pass. Live check: soak against the v0.42.0 blob passes (200, 104430232 bytes, sha256 equals signed checksums.txt).

## Findings
- Nit (fixed): dead redirect-target comparison in the script and the unreachable branch in the test server.

Pre-flight: shell only, no Go/SQL/money/i18n/UI/file-write surface; no secrets. dry_run=false was not run.

## Verdict
Approve.
