#!/usr/bin/env bash
#
# Every build that stamps internal/buildinfo.MarketplacePublicKey must stamp
# internal/buildinfo.FirstPartyPublisherKey in the same build command, on the
# same line (ut-docs#8428). Without it plugins.IsFirstPartyRelease answers
# false for every plugin, so Tap to Pay and the cloud:records grant silently
# never work on a released till, and `go build` never complains about a
# missing -X. Same shape as guard-release-key-stamped.sh.
#
# Scans the same build definitions as guard-builddate-stamped.sh. A line that
# only mentions the symbol (comment, echo, a grep that verifies it) is not a
# stamp: only `-X <pkg>/buildinfo.MarketplacePublicKey=` is.
# Usage: guard-publisher-key-stamped.sh [repo-root]
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
cd "${ROOT}"

files=()
for f in Makefile .goreleaser.yaml android/app/build.gradle.kts; do
  [ -f "$f" ] && files+=("$f")
done
while IFS= read -r -d '' f; do files+=("$f"); done < <(find .github/workflows packaging -type f \( -name '*.yml' -o -name '*.yaml' -o -name '*.sh' \) -print0 2>/dev/null)

fail=0
stamps=0
for f in "${files[@]}"; do
  while IFS=: read -r line text; do
    case "${text#"${text%%[![:space:]]*}"}" in
      '#'* | '//'*) continue ;;
    esac
    stamps=$((stamps + 1))
    if ! grep -qF 'internal/buildinfo.FirstPartyPublisherKey=' <<<"$text"; then
      echo "::error file=${f},line=${line}::stamps buildinfo.MarketplacePublicKey without buildinfo.FirstPartyPublisherKey on the same line (ut-docs#8428)"
      fail=1
    fi
  done < <(grep -nE -- '-X[[:space:]]+github\.com/universaltill/universal-till/internal/buildinfo\.MarketplacePublicKey=' "$f" || true)
done

if [ "$stamps" -eq 0 ]; then
  echo "::error::guard-publisher-key-stamped: found no buildinfo.MarketplacePublicKey stamp at all under ${ROOT} — the scan is broken"
  exit 1
fi
if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "✓ guard-publisher-key-stamped: all ${stamps} MarketplacePublicKey stamps also stamp FirstPartyPublisherKey"
