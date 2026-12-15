#!/usr/bin/env bash
# Store health watch (ut-docs#6406, M3). Collects a few public facts about our
# store listings, compares them with thresholds, and says so loudly. It NEVER
# halts, pauses or changes anything in a store: a breach is a line of output
# and (with --open-issue) one p1 issue a human reads.
#
#   store-health.sh --collect <metrics.json>
#   store-health.sh --metrics <metrics.json> --thresholds <thresholds.json> [--open-issue]
#   (both may be combined: --collect X --metrics X ...)
#
# Sources in this wave need no identity: the public Microsoft listing answers
# HTTP 200, and the latest GitHub release carries the installer and its
# checksum asset. Play vitals and App Store Connect need an identity that the
# owner / ut-infra provide: named below as skipped.
#
# Injectable for tests: STORE_HEALTH_CURL, STORE_HEALTH_GH.
# Exit: 0 healthy, 1 breach, 2 usage / bad input.
set -euo pipefail

curl_bin="${STORE_HEALTH_CURL:-curl}"
gh_bin="${STORE_HEALTH_GH:-gh}"
LISTING_URL='https://apps.microsoft.com/detail/XP8M2DCXWBVSC3?gl=GB&hl=en-gb'
LABELS=(store-health p1)

collect="" metrics="" thresholds="" open_issue=0
while [ $# -gt 0 ]; do
  case "$1" in
    --collect) collect="${2:-}"; shift 2 ;;
    --metrics) metrics="${2:-}"; shift 2 ;;
    --thresholds) thresholds="${2:-}"; shift 2 ;;
    --open-issue) open_issue=1; shift ;;
    *) echo "store-health: unknown argument: $1" >&2; exit 2 ;;
  esac
done
[ -n "$collect" ] || [ -n "$metrics" ] || { echo "usage: $0 --collect <out.json> | --metrics <m.json> --thresholds <t.json> [--open-issue]" >&2; exit 2; }

if [ -n "$collect" ]; then
  http="$("$curl_bin" -sS -o /dev/null -w '%{http_code}' --proto '=https' --proto-redir '=https' -L --max-time 30 "$LISTING_URL" 2>/dev/null || true)"
  [[ "$http" =~ ^[0-9]{3}$ ]] || http=0
  assets=false
  if rel="$("$gh_bin" release view --json tagName,assets 2>/dev/null)"; then
    ver="$(jq -r '.tagName | ltrimstr("v")' <<<"$rel")"
    if jq -e --arg exe "unitill-pos-setup-${ver}.exe" \
        '[.assets[].name] | (index($exe) != null) and (index("checksums.txt") != null)' <<<"$rel" >/dev/null; then assets=true; fi
  fi
  jq -n --argjson http "$http" --argjson a "$assets" '{msstore:{listing_http:$http, release_assets_present:$a}}' >"$collect"
  echo "skipped: google play vitals: no identity"
  echo "skipped: app store connect: no identity"
  [ -n "$metrics" ] || metrics="$collect"
fi
[ -n "$metrics" ] || exit 0
[ -n "$thresholds" ] || { echo "store-health: --thresholds is required with --metrics" >&2; exit 2; }
jq -e . "$metrics" >/dev/null 2>&1 || { echo "store-health: $metrics is not valid JSON" >&2; exit 2; }
jq -e 'type=="object"' "$thresholds" >/dev/null 2>&1 || { echo "store-health: $thresholds is not a valid thresholds JSON object" >&2; exit 2; }

breaches=()
add() { breaches+=("$1 $2 got=$3 want=$4"); }
got="$(jq -r '.msstore.listing_http // "missing"' "$metrics")"
want="$(jq -r '.msstore.listing_http // empty' "$thresholds")"
if [ -n "$want" ] && [ "$got" != "$want" ]; then add msstore listing_http "$got" "$want"; fi
if [ "$(jq -r '.msstore.release_assets_required // false' "$thresholds")" = true ]; then
  got="$(jq -r '(.msstore.release_assets_present | if . == null then "missing" else tostring end)' "$metrics")"
  [ "$got" = true ] || add msstore release_assets "$got" true
fi

[ "${#breaches[@]}" -eq 0 ] && { echo "store-health: all sources healthy"; exit 0; }

for b in "${breaches[@]}"; do echo "BREACH $b"; done
if [ "$open_issue" = 1 ]; then
  repo="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is needed with --open-issue}"
  for l in "${LABELS[@]}"; do "$gh_bin" label create "$l" --repo "$repo" --color B60205 >/dev/null 2>&1 || true; done
  for b in "${breaches[@]}"; do
    store="${b%% *}"; rest="${b#* }"; metric="${rest%% *}"
    title="store-health: ${store} ${metric}"
    body="Store health breach found by the daily store-health run: ${b}. Nothing was halted automatically. See RELEASING.md, \"Promote a release to a store, and halt one\"."
    open_n="$("$gh_bin" issue list --repo "$repo" --state open --label store-health --json number,title 2>/dev/null \
      | jq -r --arg t "$title" '[.[] | select(.title==$t)][0].number // empty')"
    if [ -n "$open_n" ]; then
      "$gh_bin" issue comment "$open_n" --repo "$repo" --body "$body" >/dev/null
    else
      "$gh_bin" issue create --repo "$repo" --title "$title" --label store-health --label p1 --body "$body" >/dev/null
    fi
  done
fi
exit 1
