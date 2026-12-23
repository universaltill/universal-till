#!/usr/bin/env bash
# The Google Play versionCode of a release (ut-docs#6410, ADR-0194 §2.4).
#   play-version-code.sh X.Y.Z   -> prints "<base> <code>"
# base = MA*1000000 + MI*1000 + PA (release.yml's formula, the value Gradle
# gets as -PversionCode); code = base*10+5 (the play flavor's suffix, which
# Gradle derives itself). One script for both users in play-publish.yml: the
# build job (what is built) and the production job (what is rolled out), so the
# two can never name different bundles.
# Fails on anything that is not plain X.Y.Z, on a minor/patch above 999 (it
# would collide with the next minor/major) and above Play's maximum.
set -euo pipefail
v="${1:-}"
# At most 9 digits a part: bash arithmetic wraps at 2^64, and a wrapped part
# could pass the range checks below as a small, valid-looking number.
[[ "$v" =~ ^[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$ ]] || { echo "::error::'$v' is not X.Y.Z" >&2; exit 1; }
IFS=. read -r MA MI PA <<<"$v"
# 10#: a leading zero is decimal, never octal.
MA=$((10#$MA)) MI=$((10#$MI)) PA=$((10#$PA))
if [ "$MI" -gt 999 ] || [ "$PA" -gt 999 ]; then
  echo "::error::minor/patch above 999 would collide in versionCode (release.yml formula)" >&2
  exit 1
fi
if [ "$MA" -ge 210 ]; then
  echo "::error::versionCode would exceed Play's maximum 2100000000" >&2
  exit 1
fi
base=$((MA * 1000000 + MI * 1000 + PA))
printf '%s %s\n' "$base" "$((base * 10 + 5))"
