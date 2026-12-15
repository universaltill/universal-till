#!/usr/bin/env bash
# Test for store-health.sh and its workflow (ut-docs#6406). gh and curl are
# stubs; nothing reaches a network.
# Fixture and `A && ok || fail` assertion style used throughout this test.
# shellcheck disable=SC2015,SC2317,SC2016
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
S="${ROOT_DIR}/scripts/ci/store-health.sh"
WF="${ROOT_DIR}/.github/workflows/store-health.yml"
THR="${ROOT_DIR}/scripts/ci/store-health.thresholds.json"
W="$(mktemp -d)"
cleanup() { rm -rf -- "${W:?}"; }
trap cleanup EXIT
fails=0
ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1" >&2; fails=$((fails + 1)); }

# gh stub: logs every call; `issue list` answers from $W/open.json.
cat >"$W/gh" <<'G'
#!/usr/bin/env bash
echo "$*" >>"$CALLS"
case "$1 $2" in
  "issue list") cat "$OPEN_JSON" ;;
esac
exit 0
G
chmod +x "$W/gh"
export STORE_HEALTH_GH="$W/gh" CALLS="$W/calls" OPEN_JSON="$W/open.json" GITHUB_REPOSITORY=example/repo
calls() { grep -c "^issue $1" "$W/calls" 2>/dev/null || true; }
run() { : >"$W/calls"; rc=0; bash "$S" "$@" >"$W/out" 2>&1 || rc=$?; }
echo '[]' >"$W/open.json"

echo '{"msstore":{"listing_http":200,"release_assets_present":true}}' >"$W/m-good.json"
run --metrics "$W/m-good.json" --thresholds "$THR" --open-issue
[ "$rc" = 0 ] && ok "healthy metrics: exit 0" || bad "healthy metrics want exit 0, got $rc"
[ "$(calls create)" = 0 ] && ok "healthy: gh issue create called 0 times" || bad "healthy: create called"

echo '{"msstore":{"listing_http":404,"release_assets_present":true}}' >"$W/m-404.json"
run --metrics "$W/m-404.json" --thresholds "$THR" --open-issue
grep -qF 'BREACH msstore listing_http got=404 want=200' "$W/out" && ok "breach line printed" || bad "want 'BREACH msstore listing_http got=404 want=200'"
[ "$(calls create)" = 1 ] && ok "breach: gh issue create called 1 time" || bad "breach want 1 create, got $(calls create)"
grep -qF 'issue create --repo example/repo --title store-health: msstore listing_http' "$W/calls" && ok "issue title is 'store-health: msstore listing_http'" || bad "issue title wrong: $(cat "$W/calls")"
grep -q 'issue create.*--label store-health' "$W/calls" && grep -q 'issue create.*--label p1' "$W/calls" && ok "labels store-health and p1" || bad "labels missing"
[ "$rc" = 1 ] && ok "breach: exit 1" || bad "breach want exit 1, got $rc"

# Same breach with the issue already open: comment, do not open a second.
echo '[{"number":77,"title":"store-health: msstore listing_http"}]' >"$W/open.json"
run --metrics "$W/m-404.json" --thresholds "$THR" --open-issue
[ "$(calls create)" = 0 ] && [ "$(calls comment)" = 1 ] && ok "dedupe: 0 create, 1 comment" || bad "dedupe want 0 create 1 comment, got $(calls create)/$(calls comment)"
grep -q 'issue comment 77' "$W/calls" && ok "comment goes to the open issue #77" || bad "comment target wrong"
echo '[]' >"$W/open.json"

# Without --open-issue nothing is filed.
run --metrics "$W/m-404.json" --thresholds "$THR"
[ "$(calls create)" = 0 ] && [ "$rc" = 1 ] && ok "no --open-issue: breach reported, nothing filed" || bad "no --open-issue filed something"

# Missing release assets is a breach too.
echo '{"msstore":{"listing_http":200,"release_assets_present":false}}' >"$W/m-noassets.json"
run --metrics "$W/m-noassets.json" --thresholds "$THR"
grep -qF 'BREACH msstore release_assets got=false want=true' "$W/out" && ok "missing release assets is a breach" || bad "missing assets not reported"

# Malformed thresholds: exit 2, no issue.
echo '{not json' >"$W/bad.json"
run --metrics "$W/m-404.json" --thresholds "$W/bad.json" --open-issue
[ "$rc" = 2 ] && [ "$(calls create)" = 0 ] && ok "malformed thresholds: exit 2, no issue" || bad "malformed thresholds want exit 2 and no issue (rc $rc)"

# Collect: stub curl and gh, metrics JSON out.
cat >"$W/curl" <<'C'
#!/usr/bin/env bash
echo "$*" >>"$W_CURL_CALLS"
printf '%s' "${STUB_HTTP:-200}"
C
chmod +x "$W/curl"
cat >"$W/gh-rel" <<'G'
#!/usr/bin/env bash
echo '{"tagName":"v1.2.3","assets":[{"name":"unitill-pos-setup-1.2.3.exe"},{"name":"checksums.txt"}]}'
G
chmod +x "$W/gh-rel"
export W_CURL_CALLS="$W/curl.calls"; : >"$W_CURL_CALLS"
STORE_HEALTH_CURL="$W/curl" STORE_HEALTH_GH="$W/gh-rel" bash "$S" --collect "$W/m-new.json" >/dev/null 2>&1 || true
[ "$(jq -r '.msstore.listing_http' "$W/m-new.json")" = 200 ] && [ "$(jq -r '.msstore.release_assets_present' "$W/m-new.json")" = true ] && ok "collect: listing 200, assets present" || bad "collect output wrong: $(cat "$W/m-new.json" 2>/dev/null)"
grep -q -- "--proto =https" "$W/curl.calls" && ok "collect curl is https-only" || bad "collect curl lacks --proto =https"
grep -q 'XP8M2DCXWBVSC3' "$W/curl.calls" && ok "collect probes the public Store listing" || bad "collect does not probe the listing"
STORE_HEALTH_CURL="$W/curl" STORE_HEALTH_GH="$W/gh-rel" bash "$S" --collect "$W/m3.json" >"$W/out3" 2>&1 || true
grep -q 'no identity' "$W/out3" && ok "Play and App Store sources are named as skipped: no identity" || bad "skipped sources not named"

# Workflow text.
job="$(awk '/^jobs:/{on=1;next} on{print}' "$WF")"
grep -qE '^permissions: \{\}$' "$WF" && ok "top-level permissions are empty" || bad "top-level permissions"
grep -qF "if: \${{ vars.STORE_HEALTH_ENABLED == 'true' }}" "$WF" && ok "job gated on vars.STORE_HEALTH_ENABLED == 'true'" || bad "missing STORE_HEALTH_ENABLED gate"
! grep -qF 'secrets.' <<<"$(sed 's/secrets\.GITHUB_TOKEN//' "$WF")" && ok "no secret but the job token" || bad "workflow names a secret"
! grep -qF 'environment:' "$WF" && ok "no environment" || bad "environment present"
! grep -qF 'id-token' "$WF" && ok "no OIDC" || bad "id-token present"
grep -qF 'runs-on: ubuntu-latest' <<<"$job" && ! grep -qF 'self-hosted' "$WF" && ok "GitHub-hosted ubuntu-latest" || bad "runner"
grep -qF 'issues: write' <<<"$job" && grep -qF 'contents: read' <<<"$job" && ok "job permissions: contents read, issues write" || bad "job permissions"
grep -qE '^    - cron: ' "$WF" || grep -qE "cron: '15 6 \* \* \*'" "$WF" && ok "daily 06:15 UTC schedule" || bad "schedule"
grep -qF 'workflow_dispatch' "$WF" && ok "manual dispatch" || bad "no workflow_dispatch"

[ "$fails" = 0 ] || { echo "store-health_test: $fails failure(s)" >&2; exit 1; }
echo "✓ store-health_test: all cases passed"
