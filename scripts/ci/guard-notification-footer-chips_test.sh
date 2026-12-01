#!/usr/bin/env bash
#
# Self-test for guard-notification-footer-chips.sh (ut-docs#6386, guard 1).
# Runs in a throwaway copy of the files the guard reads (ut-docs#4311):
#   a) a new class="sb-item sb-new-thing" chip fails;
#   b) a listed chip that was removed from base.html fails;
#   c) a line added to the allow-list versus the base ref fails;
#   d) the unchanged tree passes.
set -euo pipefail

# shellcheck source=scripts/ci/guard-test-sandbox.sh
source "$(dirname "${BASH_SOURCE[0]}")/guard-test-sandbox.sh"
enter_guard_test_sandbox web/ui/layouts/base.html scripts/ci/footer-chip-allowlist.txt

GUARD="scripts/ci/guard-notification-footer-chips.sh"
TPL="web/ui/layouts/base.html"
LIST="scripts/ci/footer-chip-allowlist.txt"
FAILS=0
g() { git -c user.name=t -c user.email=t@example.invalid -c core.hooksPath=/dev/null -c commit.gpgsign=false "$@"; }
g commit -qm base
g tag base
reset_to_base() { g reset -q --hard base; }

expect() {
  local want="$1" label="$2" got=0
  FOOTER_CHIPS_BASE=base bash "${GUARD}" >out.txt 2>&1 || got=1
  if [[ "${got}" == "${want}" ]]; then
    echo "✓ ${label}"
  else
    echo "❌ FAIL: ${label} (exit ${got}, want ${want})" >&2
    cat out.txt >&2
    FAILS=$((FAILS + 1))
  fi
}

expect 0 "d) unchanged tree passes"

# a) a new chip
printf '<div class="sb-item sb-new-thing">x</div>\n' >>"${TPL}"
expect 1 "a) a new sb-item chip fails"
grep -q 'sb-new-thing' out.txt || { echo "❌ FAIL: rejection does not name the chip" >&2; FAILS=$((FAILS + 1)); }
reset_to_base

# b) a listed chip no longer in the template
sed -i.bak 's/class="sb-item sb-ver/class="sb-itemX sb-ver/' "${TPL}" && rm -f "${TPL}.bak"
expect 1 "b) a listed chip missing from base.html fails"
reset_to_base

# c) a line added to the allow-list (with its chip, so a/b pass) versus base
printf '<div class="sb-item sb-new-thing">x</div>\n' >>"${TPL}"
printf 'sb-new-thing\n' >>"${LIST}"
expect 1 "c) a line added to the allow-list versus the base ref fails"
grep -q 'may only shrink' out.txt || { echo "❌ FAIL: rejection does not say the list may only shrink" >&2; FAILS=$((FAILS + 1)); }
reset_to_base

# shrinking is fine: remove chip and line together
sed -i.bak '/^sb-ver$/d' "${LIST}" && rm -f "${LIST}.bak"
sed -i.bak 's/class="sb-item sb-ver/class="sb-itemX sb-ver/' "${TPL}" && rm -f "${TPL}.bak"
expect 0 "removing a chip and its line together passes"
reset_to_base

if [[ ${FAILS} -ne 0 ]]; then
  echo "${FAILS} footer-chip guard test(s) failed" >&2
  exit 1
fi
echo "✓ footer-chip guard regression tests passed"
