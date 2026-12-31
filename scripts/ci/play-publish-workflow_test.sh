#!/usr/bin/env bash
# shellcheck disable=SC2015,SC2016
# Wiring guard for .github/workflows/play-publish.yml (ut-docs#6410): pins the
# properties its safety rests on.
set -eu # no pipefail: the checks pipe a captured text into grep -q, whose early exit would SIGPIPE the writer on Linux
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WF="${1:-$ROOT/.github/workflows/play-publish.yml}"
fails=0
ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1"; fails=$((fails + 1)); }
code() { sed -E 's/(^|[[:space:]])#.*$//' "$WF"; }
has() { code | grep -qE "$1"; }  # pipefail-reader:allow small bounded text, writer exits before the pipe fills

# only trigger: workflow_dispatch
# the inline form (`on: [workflow_dispatch, push]`) must not slip past: the only
# accepted `on:` is the block form with workflow_dispatch as its one key.
if has '^on:[[:space:]]*[^[:space:]]'; then bad "inline on: form"; else ok "on: is the block form"; fi
onkeys="$(code | awk '/^on:/{f=1;next} f&&/^[^[:space:]]/{exit} f&&/^  [A-Za-z_]+:/{print $1}')"
[ "$onkeys" = "workflow_dispatch:" ] && ok "on: has exactly workflow_dispatch" || bad "on: keys: $onkeys"
if has '^[[:space:]]*(push|pull_request|pull_request_target|release|schedule|workflow_run):'; then bad "extra trigger"; else ok "workflow_dispatch is the only trigger"; fi
has '^[[:space:]]+workflow_dispatch:' && ok "workflow_dispatch present" || bad "no workflow_dispatch"
# dry_run input defaults to true
code | awk '/dry_run:/{f=1} f&&/default:/{print $2; exit}' | grep -qx true && ok "dry_run defaults to true" || bad "dry_run default"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# every uses: is SHA-pinned
unpinned="$(code | grep -E '^\s*-?\s*uses:' | grep -vE '@[0-9a-f]{40}( |$)' || true)"
[ -z "$unpinned" ] && ok "all actions pinned to SHAs" || bad "unpinned: $unpinned"
# top-level permissions read-only, id-token only in the two gated jobs
has '^permissions:' && ok "top-level permissions block" || bad "no permissions block"
[ "$(code | grep -c 'id-token: write')" = 3 ] && ok "id-token: write in exactly 3 jobs (sign, upload, production)" || bad "id-token count"
# no stored credential, no self-hosted
code | grep -qE 'secrets\.|credentials_json|self-hosted' && bad "secret/credentials_json/self-hosted used" || ok "no secrets., credentials_json or self-hosted"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# environments
[ "$(code | grep -c 'environment: play-internal')" = 1 ] && [ "$(code | grep -c 'environment: play-sign')" = 1 ] && ok "upload runs in play-internal (reviewed), sign in play-sign (no reviewer)" || bad "environments"
[ "$(code | grep -c 'play-production')" = 2 ] && [ "$(code | grep -cE '^    environment: play-production$')" = 1 ] && ok "play-production is named twice: the production job's environment and its concurrency group" || bad "play-production count"
code | grep -qE 'environment:.*google-play' && bad "references an unknown production environment" || ok "no other production environment"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# dry-run gates every job that signs or uploads
[ "$(code | grep -cE '^    if: \$\{\{ !inputs.dry_run')" = 2 ] && ok "sign/upload skipped on dry_run" || bad "dry_run gating"

# --- H3: the exact interface of the flavor PR (#6409) -----------------------
gr="$(code | grep -E 'gradlew' -A3 | tr '\n' ' ')"
echo "$gr" | grep -q -- '-PinstallChannel=play' && ok "gradle passes -PinstallChannel=play" || bad "gradle lacks -PinstallChannel=play"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$gr" | grep -qE -- '-PversionCode="\$VERSION_BASE"' && ok "gradle gets the BASE versionCode (flavor multiplies)" || bad "gradle versionCode is not the base"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$gr" | grep -q -- '-PversionCode="\$VERSION_CODE"' && bad "gradle gets the multiplied versionCode (would build base*100+55)" || ok "gradle is not given the multiplied code"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
chk="$(code | grep -E 'bash .*check-aab\.sh' -A1 | grep -vE '^--$' || true)"
[ "$(echo "$chk" | grep -c -- '--allow-unsigned')" = 1 ] && ok "build check: --allow-unsigned (once, unsigned bundle only)" || bad "check-aab --allow-unsigned count"
[ "$(echo "$chk" | grep -c -- '--expect-version-code')" = 2 ] && ok "both checks pin --expect-version-code" || bad "check-aab --expect-version-code count"
[ "$(echo "$chk" | grep -c -- '--expect-cert-sha256')" = 1 ] && ok "signed check pins --expect-cert-sha256" || bad "check-aab --expect-cert-sha256 count"
echo "$chk" | grep -qE 'check-aab\.sh +"[^"]+" +"?\$' && bad "check-aab positional second argument" || ok "no positional versionCode to check-aab"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# every flag the workflow passes exists in the script (interface drift catcher)
CHK="$ROOT/android/scripts/check-aab.sh"
if [ -f "$CHK" ]; then
  for f in $(echo "$chk" | grep -oE -- '--[a-z0-9-]+' | sort -u); do
    grep -qE "^[[:space:]]+$f\)" "$CHK" && ok "check-aab.sh accepts $f" || bad "check-aab.sh has no flag $f"
  done
else bad "android/scripts/check-aab.sh missing (flavor PR not merged)"; fi
grep -q 'installChannel' "$ROOT/android/app/build.gradle.kts" && ok "flavor build.gradle.kts has installChannel" || bad "flavor not merged"

# --- H1: privileged jobs run from main, the tag is only checked out ----------
# (the build job's own check: the production job carries a second one, pinned further down)
code | awk '/^  build:/{f=1;next} f&&/^  [a-z_-]+:/{exit} f' | grep -qF '"$REF" != "refs/heads/main"' && ok "non-dry runs require ref main" || bad "no main-ref requirement"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
has 'verify-release-tag\.sh' && ok "tag verified by scripts/ci/verify-release-tag.sh (from main)" || bad "tag check not in a script"
code | grep -qE 'REF_TYPE|ref_type|ref_name|startsWith' && bad "workflow still trusts a tag ref / inline tag check" || ok "no tag-ref trust or inline tag check in the workflow"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
code | grep -qE 'ref: \$\{\{ steps\.v\.outputs\.source_sha' && ok "tag checked out by verified SHA" || bad "no checkout of the verified SHA"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# sign + upload jobs must not execute tag-controlled code: checkouts there use the default (main) ref
sign_up="$(code | awk '/^  sign:/{f=1} /^  cleanup:/{f=0} f')"
echo "$sign_up" | grep -qE 'source_sha|refs/tags' && bad "sign/upload jobs check out the tag" || ok "sign/upload jobs only run main code"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# release.yml dispatches from main with the version input (never --ref "$TAG")
REL="${REL:-$ROOT/.github/workflows/release.yml}"
if [ -f "$REL" ]; then
  d="$(grep -E 'gh workflow run play-publish\.yml' "$REL" || true)"
  echo "$d" | grep -q -- '--ref main' && echo "$d" | grep -q -- '-f version=' && ! echo "$d" | grep -q -- '--ref "\$TAG"' && ok "release.yml dispatches play-publish from main with a version" || bad "release.yml dispatch: $d"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
fi

# --- F11 (hardening): structural allow-lists, per job ------------------------
job_names="$(code | awk '/^jobs:/{f=1;next} f&&/^  [a-z_-]+:/{gsub(":","",$1);print $1}' | tr '\n' ' ')"
[ "$job_names" = "build sign upload cleanup production " ] && ok "jobs are exactly build sign upload cleanup production" || bad "jobs: $job_names"
job_text() { code | awk -v j="  $1:" '/^jobs:/{f=1;next} f&&$0==j{g=1;next} f&&g&&/^  [a-z_-]+:/{exit} g'; }
for j in build sign upload cleanup production; do
  ro="$(job_text "$j" | grep -E '^    runs-on:' | sed -E 's/^    runs-on:[[:space:]]*//')"
  [ "$ro" = "ubuntu-latest" ] && ok "$j runs on ubuntu-latest" || bad "$j runs-on is '$ro'"
  envs="$(job_text "$j" | grep -cE '^[[:space:]]*environment:' || true)"
  idt="$(job_text "$j" | grep -c 'id-token:' || true)"
  case "$j" in
    sign|upload|production)
      want_env=play-internal; [ "$j" = sign ] && want_env=play-sign; [ "$j" = production ] && want_env=play-production
      job_text "$j" | grep -qE "^    environment: $want_env\$" && [ "$envs" = 1 ] && ok "$j: environment $want_env (string form)" || bad "$j: environment not exactly '$want_env'"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
      [ "$idt" = 1 ] && ok "$j: id-token once" || bad "$j: id-token count $idt" ;;
    *)
      [ "$envs" = 0 ] && ok "$j: no environment" || bad "$j has an environment"
      [ "$idt" = 0 ] && ok "$j: no id-token" || bad "$j has id-token" ;;
  esac
done
# Amendment 2026-12-14: the sign job has no approval, so it may hold ONLY the Azure
# identity and the upload job ONLY the Google one (a signed bundle alone reaches nobody;
# the upload job, behind the owner's approval, never holds the key).
job_text sign | grep -q 'azure/login@' && ! job_text sign | grep -qE 'google-github-actions|GOOGLE_PLAY|PLAY_ACCESS_TOKEN|play-upload\.sh' && ok "sign: Azure only, no Google identity or upload" || bad "sign holds a Google identity / uploads"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
job_text upload | grep -q 'google-github-actions/auth@' && ! job_text upload | grep -qE 'azure/login|az keyvault|AZURE_|jarsigner|keystore' && ok "upload: Google only, no Azure identity or key" || bad "upload holds Azure/key material"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
co="$(code | grep -c 'actions/checkout@')"; pc="$(code | grep -c 'persist-credentials: false')"
[ "$co" -ge 4 ] && [ "$co" = "$pc" ] && ok "every checkout has persist-credentials: false ($co)" || bad "checkouts $co vs persist-credentials false $pc"
code | awk '/^concurrency:/{f=1;next} f&&/^[^[:space:]]/{exit} f' | grep -q 'group:.*inputs.dry_run' && ok "concurrency group includes dry_run" || bad "concurrency group lacks dry_run"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# the tag verification lives in the script, which must keep both halves
VT="${VT:-$ROOT/scripts/ci/verify-release-tag.sh}"
grep -q '\^\[0-9\]+\\.\[0-9\]+\\.\[0-9\]+\$' "$VT" && ok "verify-release-tag.sh: X.Y.Z regex" || bad "verify-release-tag.sh lost the semver regex"
grep -q 'merge-base --is-ancestor' "$VT" && ok "verify-release-tag.sh: ancestor-of-main check" || bad "verify-release-tag.sh lost the ancestor check"
# versionCode bounds (Play max 2100000000; minor/patch <= 999)
# ... in the ONE script both the build job and the production job derive the versionCode with
VC="${VC:-$ROOT/scripts/ci/play-version-code.sh}"
grep -q 'MI" -gt 999' "$VC" && grep -q 'PA" -gt 999' "$VC" && grep -q '2100000000' "$VC" && grep -q 'base \* 10 + 5' "$VC" && ok "play-version-code.sh: bounds and base*10+5" || bad "play-version-code.sh lost a bound or the formula"
for j in build production; do
  job_text "$j" | grep -qE '^          read -r base code <<<"\$\(bash scripts/ci/play-version-code\.sh "\$version"\)"$' && ok "$j: versionCode from scripts/ci/play-version-code.sh" || bad "$j: versionCode not derived by play-version-code.sh"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
done
code | grep -qE '\* *1000000|\* *10 *\+ *5' && bad "an inline versionCode formula is back in the workflow (two derivations can drift)" || ok "no inline versionCode formula in the workflow"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# release.yml: dispatch gated by the repository variable set only after the apply
if [ -f "$REL" ]; then
  code_rel() { sed -E 's/(^|[[:space:]])#.*$//' "$REL"; }
  code_rel | grep -B12 'gh workflow run play-publish' | grep -q "vars.PLAY_PUBLISH_ENABLED == 'true'" && ok "release.yml dispatch gated by vars.PLAY_PUBLISH_ENABLED" || bad "release.yml dispatch not gated"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
fi
# the bundle artifacts are deleted again by a cleanup job holding only GITHUB_TOKEN
code | grep -q '^  cleanup:' && code | grep -q 'actions: write' && ok "cleanup job removes the signed bundle artifacts" || bad "no artifact cleanup job"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# --- M3: upload cert pinned, and never the release cert --------------------
has 'play-upload-cert-sha256\.txt' && ok "upload cert pin file used" || bad "no upload-cert pin"
has 'apk-signer-sha256\.txt' && ok "release cert list compared" || bad "release cert not compared"
# --- low: artifact retention, gomobile pin ---------------------------------
[ "$(code | grep -c 'retention-days: 7$')" = 2 ] && ok "artifacts kept 7 days (an owner approval may come days later; cleanup deletes them after the upload)" || bad "retention-days not 7"
code | grep -qE '(gomobile|gobind)@latest' && bad "gomobile/gobind unpinned" || ok "gomobile/gobind pinned"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# --- N5: the pins are checked BEFORE the key is fetched; missing list fails closed
code | grep -q 'Check the pins before any key is touched' && ok "pin pre-check step exists" || bad "no pin pre-check step"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
pre="$(code | grep -n 'Check the pins before any key is touched' | head -1 | cut -d: -f1)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
login="$(code | grep -n 'Azure login' | head -1 | cut -d: -f1)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
[ -n "$pre" ] && [ -n "$login" ] && [ "$pre" -lt "$login" ] && ok "pin pre-check runs before the Azure login" || bad "pin pre-check is not before the Azure login"
has '\[ -s android/app/apk-signer-sha256\.txt \]' && ok "missing/empty apk-signer-sha256.txt fails closed" || bad "no -s check on apk-signer-sha256.txt"
code | grep -qE 'AZURE_SIGNING_VAULT_NAME' && bad "old shared vault variable still used" || ok "no shared-vault variable"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
has 'AZURE_PLAY_UPLOAD_VAULT_NAME' && ok "upload vault variable used" || bad "no AZURE_PLAY_UPLOAD_VAULT_NAME"

# --- review fix round 2 (findings 4, 5) ---------------------------------------
# top-level permissions are exactly contents: read (the build job runs the tag's Gradle build)
tp="$(code | awk '/^permissions:/{f=1;next} f&&/^[^[:space:]]/{exit} f{print}' | sed -E 's/^[[:space:]]+//' | tr '\n' '|')"
[ "$tp" = "contents: read|" ] && ok "top-level permissions are exactly contents: read" || bad "top-level permissions: $tp"
# sign and upload never choose a ref (default = the dispatched main), and run no code from the artifact
for j in sign upload; do
  job_text "$j" | grep -qE '^[[:space:]]+ref:' && bad "$j job sets a checkout ref" || ok "$j: no checkout ref (main code only)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
  job_text "$j" | grep -qE '(^|[[:space:];&|(])(bash|sh|source|\.)[[:space:]]+"?\$?\{?(RUNNER_TEMP|AAB|\{\{)' && bad "$j runs a script out of RUNNER_TEMP/artifact" || ok "$j: no script run from RUNNER_TEMP/artifact"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
  job_text "$j" | grep -qE '&&[[:space:]]*(true|false)\b|(^|[[:space:]])(if|while)[[:space:]]+(true|false)\b|(^|[[:space:]])(true|false)[[:space:]]*(\|\||&&)' && bad "$j has a neutered condition (true/false short-circuit)" || ok "$j: no true/false short-circuit"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
done
job_text upload | grep -qE '^        run: bash scripts/ci/play-upload\.sh$' && ok "upload runs exactly scripts/ci/play-upload.sh from the checkout" || bad "upload run line changed"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# the sign job's cert checks are live, unconditional lines
job_text sign | grep -qF -- '--expect-version-code "$VERSION_CODE" --expect-cert-sha256 "$pin")"' && ok "sign: check-aab pins version code and upload cert" || bad "sign: check-aab pin line changed"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
job_text sign | grep -qF 'grep -E '"'"'^[0-9a-f]{64}$'"'"' android/app/apk-signer-sha256.txt | grep -qx "$signer"' && ok "sign: signer compared against the release certs" || bad "sign: release-cert comparison missing"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
job_text sign | grep -qE '^          if grep -E .*apk-signer-sha256|^          if \[ -n "\$signer" \] && grep' && ok "sign: release-cert comparison is a plain if" || bad "sign: release-cert comparison not a plain if"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
job_text sign | grep -qF 'Check the pins before any key is touched' && ok "sign: pin pre-check step present" || bad "sign: pin pre-check step missing"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills

# --- ut-docs#6410: pin pre-check script, exact owner-command fail messages ------
CP="${CP:-$ROOT/scripts/ci/check-play-pins.sh}"
job_text sign | grep -qE '^        run: bash scripts/ci/check-play-pins\.sh$' && ok "sign: pre-check is the shared script, no --warn-only" || bad "sign: pre-check not the shared script"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
job_text build | grep -qF 'bash scripts/ci/check-play-pins.sh --warn-only' && ok "build: pin pre-check warns only on a dry run" || bad "build: no warn-only pin pre-check"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
pre_step="$(job_text build | awk '/- name: Pin pre-check/{f=1;next} f&&/^      - /{exit} f')"
echo "$pre_step" | grep -qE '^          DRY_RUN: \$\{\{ inputs\.dry_run \}\}$' && echo "$pre_step" | tr '\n' ' ' | grep -qE 'if \[ "\$DRY_RUN" = "true" \]; then +bash scripts/ci/check-play-pins\.sh --warn-only +else +bash scripts/ci/check-play-pins\.sh +fi' && ok "build: --warn-only only in the dry_run branch" || bad "build: pre-check not gated on dry_run"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
bpre="$(code | grep -n 'Pin pre-check (warn only on a dry run)' | head -1 | cut -d: -f1)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
bndk="$(code | grep -n 'sdkmanager' | head -1 | cut -d: -f1)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
[ -n "$bpre" ] && [ -n "$bndk" ] && [ "$bpre" -lt "$bndk" ] && ok "build: pin pre-check runs before the NDK/SDK install" || bad "build: pin pre-check not before the SDK install"
# the three owner-facing errors name the script (the script holds two, the verify step one)
grep -q "android/app/play-upload-cert-sha256.txt holds no upload-cert pin. Owner: run 'bash scripts/ci/set-play-upload-pin.sh <upload.keystore>'" "$CP" && ok "script: empty-pin error names set-play-upload-pin.sh" || bad "script: empty-pin message"
grep -q "::error::the upload-cert pin equals a release signer.*set-play-upload-pin.sh --replace <upload.keystore>" "$CP" && ok "script: release-equal error names set-play-upload-pin.sh --replace" || bad "script: release-equal message"
grep -q "apk-signer-sha256.txt is missing or empty; it is committed in the repo, restore it" "$CP" && ok "script: missing-list error says restore" || bad "script: missing-list message"
grep -q "holds no upload-cert pin. Owner: run 'bash scripts/ci/set-play-upload-pin.sh <upload.keystore>'" "$WF" && ok "verify step: empty-pin error names set-play-upload-pin.sh" || bad "verify step: empty-pin message"
grep -q 'RELEASE cert, not the upload key; load the upload keystore under the play-upload-\* vault secrets' "$WF" && ok "verify step: release-cert error says how to fix" || bad "verify step: release-cert message"
grep -q 'is missing or empty; it is committed in the repo, restore it' "$WF" && ok "verify step: missing-list error says restore" || bad "verify step: missing-list message"
# Amendment 2026-12-14: play-sign has no reviewer, so NO other workflow may name it (a merged
# workflow that did would reach the upload key unseen). Scan every workflow; release.yml via $REL.
other=""
for f in "$ROOT"/.github/workflows/*.yml; do
  case "$(basename "$f")" in play-publish.yml) continue ;; release.yml) f="${REL:-$f}" ;; esac
  sed -E 's/(^|[[:space:]])#.*$//' "$f" | grep -qE 'play-sign' && other="$other $(basename "$f")"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
done
[ -z "$other" ] && ok "play-sign is named by no workflow except play-publish.yml" || bad "play-sign named outside play-publish.yml:$other"
[ "$(code | grep -c 'play-sign')" = 1 ] && ok "play-sign appears once in play-publish.yml (the sign job)" || bad "play-sign count in play-publish.yml"

# --- ut-docs#6410: staged production rollout job, built but shut ------------------
# Inputs: choice-typed, exactly these values, safe defaults.
input_block() { code | awk -v k="      $1:" '$0==k{f=1;next} f&&/^      [a-z_]+:/{exit} f&&/^[^ ]/{exit} f'; }
opts() { input_block "$1" | awk '/^        options:/{f=1;next} f&&/^          - /{sub(/^          - /,"");gsub(/"/,"");printf "%s ",$0;next} f{exit}'; }
ib="$(input_block production_action)"
echo "$ib" | grep -qE '^        type: choice$' && ok "production_action is a choice" || bad "production_action is not choice-typed"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
[ "$(opts production_action)" = "none start increase halt resume complete " ] && ok "production_action options are exactly none start increase halt resume complete" || bad "production_action options: $(opts production_action)"
echo "$ib" | grep -qE '^        default: none$' && ok "production_action defaults to none" || bad "production_action default"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
fb="$(input_block production_fraction)"
echo "$fb" | grep -qE '^        type: choice$' && ok "production_fraction is a choice" || bad "production_fraction is not choice-typed"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
[ "$(opts production_fraction)" = "0.05 0.2 0.5 " ] && ok "production_fraction options are exactly 0.05 0.2 0.5" || bad "production_fraction options: $(opts production_fraction)"
echo "$fb" | grep -qE '^        default: "0\.05"$' && ok "production_fraction defaults to the smallest step" || bad "production_fraction default"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
inputs_seen="$(code | awk '/^    inputs:/{f=1;next} f&&/^[^ ]/{exit} f&&/^      [a-z_]+:/{gsub(":","",$1);printf "%s ",$1}')"
[ "$inputs_seen" = "version dry_run production_action production_fraction " ] && ok "inputs are exactly version dry_run production_action production_fraction (no track, no package, no host)" || bad "inputs: $inputs_seen"

# The two paths exclude each other: an action runs ONLY the production job, no action never runs it.
NONE="\(inputs\.production_action == 'none' \|\| inputs\.production_action == ''\)"
for j in build sign upload cleanup; do
  n="$(job_text "$j" | grep -cE '^    if: ' || true)"
  job_text "$j" | grep -qE "^    if: .*${NONE} && .*github\.repository == 'universaltill/universal-till'" && [ "$n" = 1 ] && ok "$j: runs only when no production action is set" || bad "$j is not gated off by a production action"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
done
P="$(job_text production)"
pif="$(echo "$P" | grep -E '^    if: ' || true)"
[ "$pif" = "    if: \${{ inputs.production_action != 'none' && inputs.production_action != '' && github.repository == 'universaltill/universal-till' }}" ] && ok "production: runs only when an action is set" || bad "production if: $pif"
echo "$P" | grep -qE '^    needs:' && bad "production depends on another job (it must never build, sign or upload)" || ok "production: no needs (independent of build/sign/upload)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '^    timeout-minutes: [0-9]+$' && ok "production: timeout set" || bad "production: no timeout"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# Never builds, signs or uploads; no stored secret, no Azure, no artifact, not the internal account.
echo "$P" | grep -qE 'gradlew|gomobile|sdkmanager|setup-android|setup-java|jarsigner|keystore|check-aab|play-upload\.sh|download-artifact|upload-artifact|bundlePlay' && bad "production builds, signs or uploads" || ok "production: no build, sign or upload step"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE 'azure/login|az keyvault|AZURE_|secrets\.' && bad "production holds an Azure identity or a secret" || ok "production: no Azure identity, no secrets."  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '^[[:space:]]+ref:|source_sha' && bad "production checks out another ref" || ok "production: main code only (no checkout ref)"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '(^|[[:space:];&|(])(bash|sh|source|\.)[[:space:]]+"?\$?\{?(RUNNER_TEMP|\{\{)' && bad "production runs a script out of RUNNER_TEMP" || ok "production: no script run from RUNNER_TEMP"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '&&[[:space:]]*(true|false)\b|(^|[[:space:]])(if|while)[[:space:]]+(true|false)\b|(^|[[:space:]])(true|false)[[:space:]]*(\|\||&&)' && bad "production has a neutered condition" || ok "production: no true/false short-circuit"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# Google identity: the production service account, by exactly these variable names, and only here.
echo "$P" | grep -qE '^          workload_identity_provider: \$\{\{ vars\.GOOGLE_PLAY_WIF_PROVIDER \}\}$' && echo "$P" | grep -qE '^          service_account: \$\{\{ vars\.GOOGLE_PLAY_PRODUCTION_SA \}\}$' && ok "production: WIF as vars.GOOGLE_PLAY_PRODUCTION_SA" || bad "production: Google identity variables"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '^          access_token_scopes: https://www\.googleapis\.com/auth/androidpublisher$' && ok "production: token scoped to androidpublisher only" || bad "production: token scope"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -q 'GOOGLE_PLAY_RELEASER_SA' && bad "production uses the internal-track service account" || ok "production: not the internal-track account"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
[ "$(code | grep -c 'GOOGLE_PLAY_PRODUCTION_SA')" = 1 ] && ok "the production service account is named once (the production job)" || bad "GOOGLE_PLAY_PRODUCTION_SA count"
job_text upload | grep -qE '^          service_account: \$\{\{ vars\.GOOGLE_PLAY_RELEASER_SA \}\}$' && ok "upload: still the internal-track account" || bad "upload: service account changed"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# Dispatched from main, for a release tag that is on main: unconditional, a dry run included.
ref_step="$(echo "$P" | awk '/- name: Resolve the release/{f=1;next} f&&/^      - /{exit} f')"
echo "$ref_step" | grep -qE '^          if \[ "\$REF" != "refs/heads/main" \]; then$' && ok "production: main required, not behind a dry_run condition" || bad "production: main-ref check missing or conditional"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$ref_step" | grep -q 'DRY_RUN' && bad "production: the ref / tag check looks at dry_run" || ok "production: ref and tag checks ignore dry_run"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$ref_step" | grep -qE '^          bash scripts/ci/verify-release-tag\.sh "\$version" >/dev/null$' && ok "production: the version's tag is verified to be on main" || bad "production: no verify-release-tag.sh"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$ref_step" | grep -qE '^          \[ -n "\$INPUT_VERSION" \] \|\| \{' && ok "production: the version input is required" || bad "production: version not required"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# The program is BUILT in a step that holds no token and RUN, by fixed arguments, in the only step that does.
[ "$(echo "$P" | grep -c 'PLAY_ACCESS_TOKEN')" = 1 ] && ok "production: the token reaches exactly one step" || bad "production: PLAY_ACCESS_TOKEN count"
build_step="$(echo "$P" | awk '/- name: Build the rollout program/{f=1;next} f&&/^      - /{exit} f')"
echo "$build_step" | grep -qE '^          GOPROXY: "off"$' && echo "$build_step" | grep -qE '^          GOFLAGS: -mod=readonly$' && echo "$build_step" | grep -qE '^          GOTOOLCHAIN: local$' && ok "production: the program is built offline (no module or toolchain download)" || bad "production: build step may download code"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$build_step" | grep -qE '^        run: go build -o "\$RUNNER_TEMP/play-rollout" \./scripts/play-rollout$' && ! echo "$build_step" | grep -qE 'access_token|PLAY_ACCESS' && ok "production: build step holds no token" || bad "production: build step"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '^          cache: false$' && ok "production: setup-go restores no cache into the privileged job" || bad "production: setup-go cache not disabled"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
run_step="$(echo "$P" | awk '/- name: Roll out/{f=1;next} f&&/^      - /{exit} f' | tr '\n' ' ' | sed -e 's/[\\]//g' -e 's/  */ /g')"
echo "$run_step" | grep -qF '"$RUNNER_TEMP/play-rollout" -package com.universaltill.pos -version-code "$VERSION_CODE" -version-name "$VERSION_NAME" -action "$ACTION" -fraction "$FRACTION" -dry-run="$DRY_RUN" | tee -a "$GITHUB_STEP_SUMMARY"' && ok "production: runs the rollout program with fixed arguments" || bad "production: rollout command changed: $run_step"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$run_step" | grep -qF 'set -euo pipefail' && ok "production: pipefail on (a refusal fails the step through tee)" || bad "production: no pipefail before tee"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -qE '^          ACTION: \$\{\{ inputs\.production_action \}\}$' && echo "$P" | grep -qE '^          FRACTION: \$\{\{ inputs\.production_fraction \}\}$' && echo "$P" | grep -qE '^          DRY_RUN: \$\{\{ inputs\.dry_run \}\}$' && ok "production: inputs reach the program through env, never spliced into the script" || bad "production: inputs not passed by env"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
echo "$P" | grep -F '${{' | grep -vE '^    if: ' | grep -qvE '^ +[A-Za-z_]+: \$\{\{ [a-z_.A-Z]+ \}\}$' && bad "production: a \${{ }} expression outside a plain key: value (spliced into a script?)" || ok "production: every expression is a plain key: value, none inside a run script"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
# Review 2026-12-23: the switch file and the inputs are checked BEFORE the Google login, so a
# shut store (or an API dispatch with a bad action) never obtains a production token.
pre_step="$(echo "$P" | awk '/- name: Preflight/{f=1;next} f&&/^      - /{exit} f' | tr '\n' ' ' | sed -e 's/[\\]//g' -e 's/  */ /g')"
echo "$pre_step" | grep -qF '"$RUNNER_TEMP/play-rollout" -preflight -package com.universaltill.pos -version-code "$VERSION_CODE" -version-name "$VERSION_NAME" -action "$ACTION" -fraction "$FRACTION" -dry-run="$DRY_RUN"' && ! echo "$pre_step" | grep -qE 'access_token|PLAY_ACCESS' && ok "production: preflight (switch file + inputs) runs the program with no token" || bad "production: no token-free preflight step: $pre_step"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
order="$(echo "$P" | grep -nE '^      - name: (Build the rollout program|Preflight)|^      - id: auth$' | cut -d: -f2- | tr -s ' ' | tr '\n' '|')"
[ "$order" = " - name: Build the rollout program (no token, no download)| - name: Preflight, Google Play opened and inputs valid (no token yet)| - id: auth|" ] && ok "production: build, then preflight, then the Google login" || bad "production: step order: $order"
# The program is the shut one: it tests the opening file (the guard pins the rest).
RT="${RT:-$ROOT/scripts/play-rollout/main.go}"
grep -qF 'const openedPath = "store-release/play.opened"' "$RT" && grep -qF 'checkOpened(cfg.OpenedPath)' "$RT" && ok "play-rollout checks store-release/play.opened" || bad "play-rollout does not check the opening file"
# Built but shut: while the owner's opening file is absent this workflow carries NO allow marker.
OPENED="${OPENED:-$ROOT/store-release/play.opened}"
if [ -e "$OPENED" ]; then
  ok "store-release/play.opened exists (Play opened by its card; guard-store-private.sh pins the marker)"
else
  grep -qE 'store-release:allow +(ut-docs)?#[0-9]+' "$WF" && bad "play-publish.yml carries a store-release:allow marker but store-release/play.opened is absent" || ok "no store-release:allow marker while Play is shut"
fi
# Concurrency: two production actions never run at the same time; the internal path keeps its own lane.
pc_block="$(echo "$P" | awk '/^    concurrency:/{f=1;next} f&&/^    [a-z-]+:/{exit} f')"
echo "$pc_block" | grep -qE '^      group: play-production$' && echo "$pc_block" | grep -qE '^      cancel-in-progress: false$' && ok "production: one concurrency group for every action, never cancelled mid-run" || bad "production: job concurrency"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
code | awk '/^concurrency:/{f=1;next} f&&/^[^[:space:]]/{exit} f' | grep -qF "group: play-publish-\${{ inputs.dry_run }}-\${{ (inputs.production_action == 'none' || inputs.production_action == '') && 'internal' || 'production' }}" && ok "workflow concurrency separates the internal lane from production" || bad "workflow concurrency group"  # pipefail-reader:allow small bounded text, writer exits before the pipe fills
cip="cancel-in-progress: \${{ !inputs.dry_run && (inputs.production_action == 'none' || inputs.production_action == '') }}"
[ "$(code | grep -c 'cancel-in-progress:')" = 2 ] && [ "$(code | grep -cF "  $cip")" = 1 ] && ok "a newer internal upload replaces one parked at the approval; production is never cancelled" || bad "cancel-in-progress"
# A production run must not look like the internal upload to promote-stores.sh (it matches the run name exactly).
rn="$(grep -E '^run-name:' "$WF")"
[ "$rn" = "run-name: play-publish \${{ inputs.version }} dry_run=\${{ inputs.dry_run }}\${{ inputs.production_action != 'none' && inputs.production_action != '' && format(' production={0}', inputs.production_action) || '' }}" ] && ok "run-name: unchanged for the internal path, marked for a production action" || bad "run-name: $rn"
PS="${PS:-$ROOT/scripts/ci/promote-stores.sh}"
grep -qF '.displayTitle == \"play-publish ${version} dry_run=false\"' "$PS" && ok "promote-stores.sh matches the internal run name exactly" || bad "promote-stores.sh run-name match changed"
# ci.yml runs the program's tests and the version-code self-test
CI="${CI_WF:-$ROOT/.github/workflows/ci.yml}"
grep -qE '^ +go test -race -count=1 \./scripts/play-rollout$' "$CI" && grep -qE '^ +bash scripts/ci/play-version-code_test\.sh$' "$CI" && ok "ci.yml runs the play-rollout tests and play-version-code_test.sh" || bad "ci.yml does not run the new tests"
[ "$fails" = 0 ]
