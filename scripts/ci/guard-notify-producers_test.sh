#!/usr/bin/env bash
#
# Self-test for guard-notify-producers.sh (ut-docs#6386, guard 3). Plants
# fixtures in a throwaway copy of the tree (ut-docs#4311):
#   - SQL on the notifications table in internal/pages        -> red
#   - svc.Raise( in internal/catalogpull (not a producer)      -> red
#   - cloud_notices in a new Go file                           -> red
#   - the clean tree, and Raise( in a listed producer          -> green
set -euo pipefail

# shellcheck source=scripts/ci/guard-test-sandbox.sh
source "$(dirname "${BASH_SOURCE[0]}")/guard-test-sandbox.sh"
enter_guard_test_sandbox internal/pages internal/data internal/notify internal/cloudsync internal/db/migrations internal/catalogpull

GUARD="scripts/ci/guard-notify-producers.sh"
FAILS=0

expect() {
  local want="$1" label="$2" got=0
  bash "${GUARD}" >out.txt 2>&1 || got=1
  if [[ "${got}" == "${want}" ]]; then
    echo "✓ ${label}"
  else
    echo "❌ FAIL: ${label} (exit ${got}, want ${want})" >&2
    cat out.txt >&2
    FAILS=$((FAILS + 1))
  fi
}
plant() { mkdir -p "$(dirname "$1")"; printf '%s\n' "$2" >"$1"; git add -f "$1"; }
unplant() { git rm -qf --cached "$1"; rm -f "$1"; }

expect 0 "clean tree passes"

plant internal/pages/zz_planted.go 'package pages
func zz() { _, _ = db.Exec("INSERT INTO notifications (id) VALUES (1)") }'
expect 1 "(a) SQL on notifications outside the repository fails"
unplant internal/pages/zz_planted.go

plant internal/catalogpull/zz_planted.go 'package catalogpull
func zz() { _, _ = svc.Raise(ctx, item) }'
expect 1 "(b) Raise( outside the listed producers fails"
unplant internal/catalogpull/zz_planted.go

plant internal/pages/zz_planted.go 'package pages
func zz() { _, _ = n.Raise(ctx, item) }'
expect 0 "Raise( inside a listed producer package passes"
unplant internal/pages/zz_planted.go

plant internal/pages/zz_planted.go 'package pages
const q = "x"
// reads cloud_notices'
expect 1 "(c) cloud_notices in a new Go file fails"
unplant internal/pages/zz_planted.go

if [[ ${FAILS} -ne 0 ]]; then
  echo "${FAILS} notify-producers guard test(s) failed" >&2
  exit 1
fi
echo "✓ notify-producers guard regression tests passed"
