#!/usr/bin/env bash
# Cloud-floor guard (ut-docs#7436, review M6): ut-cloud sends per-till plugin
# settings and plugin actions only to a till at or above a version floor. A
# release at or above that floor without the code would take directives it
# cannot apply. release.yml runs this before a tag is created or built.
#
# Usage: guard-cloud-floors.sh <vX.Y.Z>
# UT_CLOUD_FLOORS (the table) and UT_REPO_ROOT (where files are) override for tests.
set -euo pipefail

[ "$#" -eq 1 ] || { echo "usage: $0 <vX.Y.Z>" >&2; exit 2; }
TAG="$1"
if ! [[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "::error::tag '${TAG}' must be vMAJOR.MINOR.PATCH"
    exit 1
fi
ROOT="${UT_REPO_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
TABLE="${UT_CLOUD_FLOORS:-${ROOT}/scripts/ci/cloud-floors.txt}"
VERSION="${TAG#v}"

# at_least A B: A >= B by MAJOR.MINOR.PATCH.
at_least() {
    local a b
    IFS=. read -r -a a <<<"$1"
    IFS=. read -r -a b <<<"$2"
    for i in 0 1 2; do
        if ((10#${a[i]} != 10#${b[i]})); then
            ((10#${a[i]} > 10#${b[i]}))
            return
        fi
    done
    return 0
}

fail=0
while read -r floor file marker _; do
    case "$floor" in '' | '#'*) continue ;; esac
    if ! [[ "$floor" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || [ -z "${marker:-}" ]; then
        echo "::error::bad line in ${TABLE}: ${floor} ${file} ${marker:-}"
        exit 1
    fi
    at_least "$VERSION" "$floor" || continue
    if ! grep -qF -- "$marker" "${ROOT}/${file}" 2>/dev/null; then
        echo "::error::${TAG} is at or above the cloud floor ${floor}, but ${file} does not carry '${marker}'. Merge that work first or release below ${floor} (scripts/ci/cloud-floors.txt)."
        fail=1
    fi
done <"$TABLE"
exit "$fail"
