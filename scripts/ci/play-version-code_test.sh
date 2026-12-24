#!/usr/bin/env bash
# Self-test for play-version-code.sh (ut-docs#6410): the ONE place the Play
# versionCode is derived from a release version, used by the build job and by
# the production job of play-publish.yml so both always name the same bundle.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
S="$ROOT/scripts/ci/play-version-code.sh"
fails=0
ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1"; fails=$((fails + 1)); }
eq() { # <version> <want "base code">
  local got
  got="$(bash "$S" "$1" 2>/dev/null)" || got="exit $?"
  if [ "$got" = "$2" ]; then ok "$1 -> $2"; else bad "$1 -> '$got', want '$2'"; fi
}
refuse() { # <version> <text in stderr>
  local out
  if out="$(bash "$S" "$1" 2>&1)"; then bad "'$1' accepted ($out)"; return; fi
  case "$out" in *"$2"*) ok "'$1' refused: $2" ;; *) bad "'$1' refused with the wrong message: $out" ;; esac
}
# base = MA*1000000 + MI*1000 + PA (release.yml's formula); code = base*10+5 (ADR-0194: the play flavor's suffix)
eq 0.45.0 "45000 450005"
eq 7.77.0 "7077000 70770005"
eq 1.2.3 "1002003 10020035"
eq 0.0.1 "1 15"
eq 209.999.999 "209999999 2099999995"
eq 1.02.003 "1002003 10020035" # leading zeros are decimal, never octal
eq 1.08.009 "1008009 10080095" # 08 and 09 are not valid octal: must still be 8 and 9
refuse 210.0.0 "exceed Play's maximum 2100000000"
refuse 1.1000.0 "minor/patch above 999"
refuse 1.0.1000 "minor/patch above 999"
refuse v1.2.3 "is not X.Y.Z"
refuse 1.2 "is not X.Y.Z"
refuse 1.2.3-rc1 "is not X.Y.Z"
refuse "1.2.3 4" "is not X.Y.Z"
refuse "" "is not X.Y.Z"
# Review 2026-12-23: bash arithmetic wraps at 2^64; a huge part must not wrap into a valid code.
refuse 18446744073709551617.0.0 "is not X.Y.Z"
refuse 9223372036854775808.0.0 "is not X.Y.Z"
refuse 1.0.18446744073709551616 "is not X.Y.Z"
# The Gradle flavor multiplies the same way (base*10+5): the script and the build must not drift.
if grep -q 'versionCode = baseVersionCode \* 10 + 5' "$ROOT/android/app/build.gradle.kts"; then
  ok "build.gradle.kts play flavor: base*10+5"
else
  bad "build.gradle.kts play flavor formula changed; update play-version-code.sh with it"
fi
[ "$fails" = 0 ]
