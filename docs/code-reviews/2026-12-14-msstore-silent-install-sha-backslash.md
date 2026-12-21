# Review: silent-install-check digest on Windows backslash paths (2026-12-14)

## What shipped
`scripts/ci/silent-install-check.sh` hashes the installer via stdin and strips
backslash and CR from the digest. Cause: on the Windows runner the path is
`D:\a\_temp\setup.exe`; GNU sha256sum prefixes the digest with `\` when the
file name contains one, so every msstore-submit silent-install run failed
before the installer ran.

## Review
Independent reviewer (Opus; code written by Sonnet), run in a throw-away worktree.
- Existing `silent-install-check_test.sh`: 10/10 pass. shellcheck clean.
- Old code reproduced failing: GNU sha256sum on a file named `a\b` prints a
  leading backslash; via stdin it does not.
- Normal paths unchanged; `tr -d '\\\r'` cannot alter a hex digest; shasum fallback fine.

## Findings
- Low (accepted, deferred): the test has no backslash-path case (only meaningful on GNU coreutils).
- Info (pre-existing): an uppercase expected SHA would not match.

Pre-flight: shell-only change, no Go/SQL/money/i18n/UI/file-write surface; no secrets.

## Verdict
Approve.
