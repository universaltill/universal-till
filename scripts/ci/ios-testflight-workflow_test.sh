#!/usr/bin/env bash
#
# Wiring guard for .github/workflows/ios-testflight.yml (ut-docs#3069): the
# job that signs the iOS/iPadOS app and uploads it to TestFlight holds the
# App Store Connect API key, in a PUBLIC repo. Pins:
#   - the only trigger is workflow_dispatch — never push, release (never
#     fires from release.yml's GITHUB_TOKEN publish) or any pull_request*
#     (a fork PR must never reach the signing secrets); release.yml's
#     publish-release job dispatches it with the release version;
#   - every action pinned to a 40-hex commit SHA;
#   - the archive is unsigned (no -allowProvisioningUpdates, CODE_SIGNING_
#     ALLOWED=NO) so only the export cloud-signs — a signed archive mints a
#     new development certificate on every fresh runner;
#   - the job is guarded to universaltill/universal-till (forks skip);
#   - GitHub-hosted xcode-27, never self-hosted; a job timeout; App Store
#     Connect refuses builds made with an iOS SDK older than 27, so a step
#     fails fast (before the 20-minute build) when the runner's iphoneos SDK
#     is older, and ios-ci.yml builds on the same image so a PR sees the
#     new SDK's compile errors first;
#   - permissions: contents: read; one concurrency group, where a newer
#     release replaces a run still parked at the approval;
#   - the .p8 key is written under $RUNNER_TEMP with umask 077 / chmod 600
#     and removed (with ExportOptions.plist) in an `if: always()` step;
#   - secrets reach scripts only through env: — no `${{ secrets.` inside
#     a run: block (script injection / accidental echo);
#   - gomobile bind stamps buildinfo.Version=$MARKETING_VERSION, resolved
#     before the bind, so the app never reports "dev" (ut-docs#3221);
#   - the upload is TestFlight only: export method app-store-connect,
#     destination upload, and no App Store submission tooling.
#   - after the upload, scripts/asc-testflight-check waits for the build to
#     be VALID and fails unless an internal group with testers can see it
#     (ut-docs#3217: a green upload once reached nobody for 6 h); it runs
#     before the key is removed and is pinned to the app's bundle ID.
# Self-tested against broken fixtures so each check can actually fail.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"

fails=0
pass() { echo "ok   - $1"; }
fail() { echo "FAIL - $1" >&2; fails=$((fails + 1)); }

# The top-level `on:` block (up to the next top-level key).
on_block() { awk '/^on:/{f=1; print; next} f && /^[a-z]/{f=0} f{print}' "$1"; }

# Lines inside `run:` scripts: a `run: |` block is every following line
# indented deeper than the `run:` key; a one-line `run: x` is itself.
run_lines() {
  awk '
    inrun { match($0, /^ */); if ($0 ~ /^ *$/ || RLENGTH > ind) { print; next } inrun=0 }
    /^ *(- )?run: *[|>]/ { match($0, /^ */); ind=RLENGTH; if ($0 ~ /- run:/) ind+=2; inrun=1; next }
    /^ *(- )?run: / { print }
  ' "$1"
}

# check_wf <file> -- prints one "FAIL:<reason>" line per violation.
check_wf() {
  local wf="$1" on runs
  on="$(on_block "$wf")"
  runs="$(run_lines "$wf")"
  grep -qE '^  workflow_dispatch:' <<<"$on" || echo "FAIL:no workflow_dispatch trigger"
  if grep -qE '^  (push|release|pull_request|pull_request_target|workflow_run|issue_comment|schedule):' <<<"$on"; then
    echo "FAIL:forbidden trigger (push/release/pull_request*/workflow_run/issue_comment/schedule)"
  fi
  local uses
  uses="$(grep -E '^ *(- )?uses: ' "$wf" || true)"
  if [ -n "$uses" ] && grep -vqE 'uses: [^@ ]+@[0-9a-f]{40}( |$)' <<<"$uses"; then
    echo "FAIL:an action is not pinned to a commit SHA"
  fi
  # The archive step (from its `- name:` to the next) must be unsigned.
  local archive
  archive="$(awk '/^      - name: /{p = ($0 ~ /^      - name: Archive/)} p' "$wf")"
  if [ -z "$archive" ] || ! grep -qF 'CODE_SIGNING_ALLOWED=NO' <<<"$archive" || grep -qF -- '-allowProvisioningUpdates' <<<"$archive"; then
    echo "FAIL:archive step is not unsigned (CODE_SIGNING_ALLOWED=NO, no -allowProvisioningUpdates)"
  fi
  if grep -qE '^on: *\[|^on: *[a-z]' "$wf"; then echo "FAIL:inline on: form not allowed"; fi
  grep -qF "if: github.repository == 'universaltill/universal-till'" "$wf" || echo "FAIL:no repository guard"
  grep -qE '^    runs-on: xcode-27$' "$wf" || echo "FAIL:job does not run on GitHub-hosted xcode-27"
  # The SDK step (from its `- name:` to the next) must actually refuse an
  # old SDK, and come before the archive.
  local sdkstep
  sdkstep="$(awk '/^      - name: /{p = ($0 ~ /^      - name: Refuse an iOS SDK/)} p' "$wf")"
  if [ -z "$sdkstep" ] || ! grep -qF 'xcrun --sdk iphoneos --show-sdk-version' <<<"$sdkstep" \
    || ! grep -qE -- '-lt 27 \]' <<<"$sdkstep" || ! grep -qF 'exit 1' <<<"$sdkstep" \
    || [ "$(awk '/^      - name: Refuse an iOS SDK/{print NR; exit}' "$wf")" -gt "$(awk '/^      - name: Archive/{print NR; exit} END{print 999999}' "$wf" | sed -n 1p)" ]; then
    echo "FAIL:no iOS SDK version check (refusing < 27) before the archive"
  fi
  if grep -qiE 'runs-on:.*(self-hosted|homelab)' "$wf"; then echo "FAIL:self-hosted runner in a public repo"; fi
  grep -qE '^    timeout-minutes: [0-9]+$' "$wf" || echo "FAIL:no job timeout-minutes"
  if ! grep -qE '^permissions:$' "$wf" || ! grep -qE '^  contents: read$' "$wf"; then
    echo "FAIL:permissions is not contents: read"
  fi
  if grep -qE '^  [a-z-]+: write$' "$wf"; then echo "FAIL:a write permission is granted"; fi
  if ! grep -qE '^  group: ios-testflight$' "$wf" || ! grep -qE '^  cancel-in-progress: true$' "$wf"; then
    echo "FAIL:ios-testflight concurrency group must let a newer release replace a run parked at the approval"
  fi
  # shellcheck disable=SC2016
  if grep -qF '${{ secrets.' <<<"$runs"; then echo "FAIL:secrets expanded inside a run: script"; fi
  # shellcheck disable=SC2016
  grep -qF 'RUNNER_TEMP/private_keys/AuthKey_' <<<"$runs" || echo "FAIL:API key not written under RUNNER_TEMP/private_keys"
  grep -qE 'umask 077' <<<"$runs" || echo "FAIL:no umask 077 before writing the key"
  grep -qE 'chmod 600' <<<"$runs" || echo "FAIL:key file not chmod 600"
  # The key's only writer is `printf … | base64 --decode > file`; any other
  # echo/printf/cat/tee of it could land it in the log.
  local p8
  p8="$(grep -E '(echo|printf|cat|tee)[^#]*\$\{?ASC_KEY_P8' <<<"$runs" || true)"
  if [ -n "$p8" ] && grep -vqE '\| *base64 (-d|--decode) *>' <<<"$p8"; then
    echo "FAIL:ASC_KEY_P8 printed other than piped into base64 --decode"
  fi
  # A step (from its `- name:` to the next) that runs if: always() and
  # removes both the key directory and ExportOptions.plist.
  local cleanup
  cleanup="$(awk '
    function done() { if (blk ~ /\n        if: always\(\)/ && blk ~ /rm -/ && blk ~ /private_keys/ && blk ~ /ExportOptions/) ok=1 }
    /^      - name: / { done(); blk=$0; next }
    { blk = blk "\n" $0 }
    END { done(); if (ok) print "yes" }
  ' "$wf")"
  [ -n "$cleanup" ] || echo "FAIL:no if: always() step removing the key and ExportOptions.plist"
  grep -qF -- '-allowProvisioningUpdates' <<<"$runs" || echo "FAIL:no -allowProvisioningUpdates"
  grep -qF -- '-authenticationKeyPath' <<<"$runs" || echo "FAIL:no -authenticationKeyPath"
  grep -qF -- '-exportArchive' <<<"$runs" || echo "FAIL:no xcodebuild -exportArchive"
  grep -qF 'app-store-connect' "$wf" || echo "FAIL:export method is not app-store-connect"
  if ! grep -qE '<key>destination</key>' "$wf" || ! grep -qE '<string>upload</string>' "$wf"; then
    echo "FAIL:export destination is not upload"
  fi
  if grep -qiE 'altool|fastlane|deliver |submit-for-review|submitForReview' "$wf"; then
    echo "FAIL:App Store submission tooling present (TestFlight upload only)"
  fi
  for s in ASC_KEY_ID ASC_KEY_P8 ASC_ISSUER_ID MACOS_NOTARY_TEAM_ID; do
    grep -qF "secrets.${s} }}" "$wf" || echo "FAIL:secret ${s} not passed via env"
  done
  # ut-docs#3221: the bind step must stamp buildinfo.Version with the
  # resolved marketing version, or the app's footer and updater read "dev".
  # ADR-0158: the same -ldflags also compiles the marketplace key in.
  # ADR-0160 §6 (ut-docs#4369): and stamps BuildDate from build-date.sh.
  local bind
  bind="$(awk '/^      - name: /{p = ($0 ~ /^      - name: Bind the Go till server/)} p' "$wf")"
  # shellcheck disable=SC2016
  if [ -z "$bind" ] || ! grep -qF -- '-ldflags "-X github.com/universaltill/universal-till/internal/buildinfo.Channel=appstore -X github.com/universaltill/universal-till/internal/buildinfo.ChannelStamp=ut-channel:appstore -X github.com/universaltill/universal-till/internal/buildinfo.Version=${MARKETING_VERSION} -X github.com/universaltill/universal-till/internal/buildinfo.BuildDate=${BUILD_DATE} -X github.com/universaltill/universal-till/internal/buildinfo.MarketplacePublicKey=${UT_MARKETPLACE_KEY_HEX} -X github.com/universaltill/universal-till/internal/buildinfo.FirstPartyPublisherKey=${UT_FIRST_PARTY_PUBLISHER_KEY_HEX} -X github.com/universaltill/universal-till/internal/buildinfo.ReleasePublicKeys=${UT_RELEASE_KEYS_HEX}"' <<<"$bind"; then
    echo "FAIL:gomobile bind does not stamp buildinfo.Version with MARKETING_VERSION (expected exactly -ldflags \"-X github.com/universaltill/universal-till/internal/buildinfo.Channel=appstore -X github.com/universaltill/universal-till/internal/buildinfo.ChannelStamp=ut-channel:appstore -X github.com/universaltill/universal-till/internal/buildinfo.Version=\${MARKETING_VERSION} -X github.com/universaltill/universal-till/internal/buildinfo.BuildDate=\${BUILD_DATE} -X github.com/universaltill/universal-till/internal/buildinfo.MarketplacePublicKey=\${UT_MARKETPLACE_KEY_HEX} -X github.com/universaltill/universal-till/internal/buildinfo.FirstPartyPublisherKey=\${UT_FIRST_PARTY_PUBLISHER_KEY_HEX} -X github.com/universaltill/universal-till/internal/buildinfo.ReleasePublicKeys=\${UT_RELEASE_KEYS_HEX}\")"
  fi
  # ut-docs#8428: no post-build check reads the iOS framework, so the bind
  # step itself refuses to run without the first-party publisher key.
  local refuse_at gomobile_at
  # shellcheck disable=SC2016
  refuse_at="$(grep -nF '[ -n "${UT_FIRST_PARTY_PUBLISHER_KEY_HEX:-}" ] || {' <<<"$bind" | sed -n 1p | cut -d: -f1)"
  gomobile_at="$(grep -nE '^[[:space:]]+gomobile bind -target=ios' <<<"$bind" | sed -n 1p | cut -d: -f1)"
  if [ -z "$refuse_at" ] || [ -z "$gomobile_at" ] || [ "$refuse_at" -ge "$gomobile_at" ] \
    || ! grep -qE 'exit 1' <<<"$(sed -n "${refuse_at},$((refuse_at + 3))p" <<<"$bind")"; then
    echo "FAIL:the gomobile bind step does not refuse an empty UT_FIRST_PARTY_PUBLISHER_KEY_HEX before binding (ut-docs#8428)"
  fi
  # ut-docs#3217 / ut-docs#6413: the audience check (waits up to 40 minutes for
  # App Store Connect) runs in its OWN ubuntu-latest job after the upload, so
  # no macOS minutes are billed while Apple processes. Only the upload job is in
  # the reviewed environment (a second would need a second approval); the check
  # job removes its key.
  if grep -qE '^    environment:' <<<"$(awk '/^  processing-check:/{f=1; print; next} f && /^  [a-z-]+:$/{f=0} f' "$wf")"; then
    echo "FAIL:processing-check sits in a reviewed environment (second approval)"
  fi
  local tf pc
  tf="$(awk '/^  testflight:/{f=1; print; next} f && /^  [a-z-]+:$/{f=0} f' "$wf")"
  pc="$(awk '/^  processing-check:/{f=1; print; next} f && /^  [a-z-]+:$/{f=0} f' "$wf")"
  grep -qE '^    environment: app-store-upload$' <<<"$tf" || echo "FAIL:upload job is not in the app-store-upload environment"
  if [ -z "$pc" ] || ! grep -qE '^    runs-on: ubuntu-latest$' <<<"$pc" || ! grep -qE '^    needs: testflight$' <<<"$pc" \
    || ! grep -qE '^    timeout-minutes: [0-9]+$' <<<"$pc" \
    || ! grep -qF 'go run ./scripts/asc-testflight-check' <<<"$pc" \
    || ! grep -qF -- '-bundle-id com.universaltill.pos' <<<"$pc" \
    || ! grep -qF -- '-timeout 40m' <<<"$pc"; then
    echo "FAIL:no TestFlight audience check (scripts/asc-testflight-check) in an ubuntu-latest job that needs the upload job"
  fi
  if grep -qF 'asc-testflight-check' <<<"$tf"; then
    echo "FAIL:the 40-minute processing wait still runs on the macOS job"
  fi
  if [ -n "$pc" ] && ! awk '/^      - name: /{ if (blk ~ /if: always\(\)/ && blk ~ /rm -/ && blk ~ /private_keys/) ok=1; blk=$0; next } {blk = blk "\n" $0} END{ if (blk ~ /if: always\(\)/ && blk ~ /rm -/ && blk ~ /private_keys/) ok=1; exit ok?0:1 }' <<<"$pc"; then
    echo "FAIL:the processing-check job does not remove its API key in an always() step"
  fi
  # ut-docs#6413: dSYM of the gomobile framework, uploaded as an artifact.
  grep -qF 'dsymutil' <<<"$tf" || echo "FAIL:no dsymutil dSYM step for the gomobile framework"
  grep -qE 'uses: actions/upload-artifact@[0-9a-f]{40}' <<<"$tf" || echo "FAIL:dSYM is not uploaded as an artifact"
  # ut-docs#6413: an expired Program License Agreement is named in one line.
  if ! grep -qF 'PLA Update available' <<<"$tf" || ! grep -qF 'if: failure()' <<<"$tf"; then
    echo "FAIL:no failure step that names 'PLA Update available'"
  fi
  grep -qF 'run_number' <<<"$(sed -n '1,/^on:/p' "$wf")" && grep -qiE 'renam' <<<"$(sed -n '1,/^on:/p' "$wf")" || echo "FAIL:header lacks the note that renaming the workflow resets run_number"
  # ut-docs#6565 (finding 19): before the bind, a step runs the App Store
  # no-code-fetch guard (which also runs the gate's tests) and the tagged
  # test that the embedded set equals the lock.
  local gate gate_at
  gate="$(awk '/^      - name: /{p = ($0 ~ /^      - name: App Store build gate/)} p' "$wf")"
  gate_at="$(awk '/^      - name: App Store build gate/{print NR; exit}' "$wf")"
  if [ -z "$gate" ] || ! grep -qF 'bash scripts/ci/guard-appstore-no-code-fetch.sh' <<<"$gate" \
    || ! grep -qF -- '-tags bundledplugins' <<<"$gate" || ! grep -qF 'TestEmbeddedSetMatchesLock' <<<"$gate" \
    || [ -z "${gate_at}" ] || [ -z "$(awk '/^      - name: Bind the Go till server/{print NR; exit}' "$wf")" ] \
    || [ "${gate_at}" -gt "$(awk '/^      - name: Bind the Go till server/{print NR; exit}' "$wf")" ]; then
    echo "FAIL:no App Store build gate step (guard + tagged embedded-set test) before the gomobile bind"
  fi
  # ...and the version must be resolved before the bind runs.
  local resolve_at bind_at
  resolve_at="$(awk '/^      - name: Resolve marketing and build versions/{print NR; exit}' "$wf")"
  bind_at="$(awk '/^      - name: Bind the Go till server/{print NR; exit}' "$wf")"
  if [ -z "$resolve_at" ] || [ -z "$bind_at" ] || [ "$resolve_at" -gt "$bind_at" ]; then
    echo "FAIL:MARKETING_VERSION is resolved after the gomobile bind"
  fi
}

# --- self-test: a broken workflow must trip the checks -----------------------
fixture="$(mktemp)"
trap 'rm -f "$fixture"' EXIT
cat >"$fixture" <<'YAML'
name: bad
on:
  pull_request_target:
  release:
    types: [published]
  workflow_dispatch:
permissions:
  contents: write
jobs:
  upload:
    runs-on: [self-hosted, homelab]
    steps:
      - uses: actions/checkout@v4
      - name: Archive
        run: xcodebuild archive -allowProvisioningUpdates
      - name: key
        run: |
          echo "${{ secrets.ASC_KEY_P8 }}" > /tmp/AuthKey.p8
          echo "$ASC_KEY_P8"
YAML
bad="$(check_wf "$fixture")"
for want in 'not pinned to a commit SHA' 'archive step is not unsigned' 'forbidden trigger' 'no repository guard' 'xcode-27' 'iOS SDK version check' 'self-hosted' \
  'timeout-minutes' 'write permission' 'concurrency' 'secrets expanded inside a run' 'RUNNER_TEMP' \
  'umask 077' 'if: always()' 'ASC_KEY_P8 printed' 'stamp buildinfo.Version' 'resolved after the gomobile bind' \
  'no TestFlight audience check' 'no App Store build gate' 'app-store-upload environment' 'no dsymutil' 'PLA Update available' 'renaming the workflow resets run_number'; do
  if grep -qF -- "$want" <<<"$bad"; then
    pass "self-test: broken fixture trips '${want}'"
  else
    fail "self-test: broken fixture did NOT trip '${want}'"
  fi
done

# --- the real workflow ------------------------------------------------------
WF=".github/workflows/ios-testflight.yml"
if [ ! -f "$WF" ]; then
  fail "${WF} does not exist"
else
  real="$(check_wf "$WF")"
  if [ -z "$real" ]; then
    pass "${WF} passes every check"
  else
    while IFS= read -r line; do fail "${WF}: ${line#FAIL:}"; done <<<"$real"
  fi
fi

# The upload runs on xcode-27 (Apple needs the iOS 27 SDK from April 2027,
# ITMS-90725); ios-ci.yml's xcode-27 job, checked below, builds on that same
# image. The macos-26 job stays as the check on the older SDK.
if grep -qE '^    runs-on: macos-26$' .github/workflows/ios-ci.yml; then
  pass "ios-ci.yml still builds on macos-26 (older SDK)"
else
  fail "ios-ci.yml does not build on macos-26 (older SDK)"
fi

# ut-docs#6652: the two jobs must upload differently named screenshot artifacts
# (upload-artifact v4+ rejects a second upload of one name). Evaluate the
# name expression for each job id.
art_expr=$(grep -E '^[[:space:]]*name: \$\{\{ github\.job == .simulator. &&' .github/workflows/ios-ci.yml || true)
art_a=$(sed -nE "s/.*&& '([^']+)' \|\| '([^']+)'.*/\1/p" <<<"$art_expr")
art_b=$(sed -nE "s/.*&& '([^']+)' \|\| '([^']+)'.*/\2/p" <<<"$art_expr")
if [ -n "$art_a" ] && [ -n "$art_b" ] && [ "$art_a" != "$art_b" ]; then
  pass "ios-ci.yml screenshot artifact names differ per job ($art_a / $art_b)"
else
  fail "ios-ci.yml screenshot artifact name must be two distinct non-empty names (an empty && operand is falsy)"
fi

# ut-docs#6652: a second, separate job builds on GitHub's Xcode 27 image (not
# a matrix: the macos-26 line above is pinned), and no ios-ci job may run on
# a self-hosted runner (universal-till is public: a fork PR would run code in
# the homelab).
if grep -qE '^    runs-on: xcode-27$' .github/workflows/ios-ci.yml; then
  pass "ios-ci.yml has a job on the Xcode 27 image (same image as the upload)"
else
  fail "ios-ci.yml has no job on runs-on: xcode-27 (ut-docs#6652)"
fi
runs_on_lines="$(grep -E '^[[:space:]]*runs-on:' .github/workflows/ios-ci.yml || true)"
if grep -qE 'self-hosted|homelab|winbox' <<<"$runs_on_lines"; then
  fail "ios-ci.yml has a job on a self-hosted runner (public repo: fork PRs must never reach one)"
else
  pass "ios-ci.yml uses no self-hosted runner"
fi

# release.yml's publish-release job is what starts the upload for a release.
publish_job="$(awk '/^  publish-release:/{f=1} f && /^  [a-z-]+:$/ && !/publish-release/{f=0} f' .github/workflows/release.yml)"
# shellcheck disable=SC2016
if grep -qE 'gh workflow run ios-testflight\.yml --ref main -f version=' .github/workflows/release.yml \
  && grep -qE '^      actions: write$' <<<"$publish_job"; then
  pass "release.yml publish-release dispatches ios-testflight.yml with the release version"
else
  fail "release.yml publish-release does not dispatch ios-testflight.yml (with actions: write)"
fi

# The workflow sets MARKETING_VERSION / CURRENT_PROJECT_VERSION on the
# xcodebuild command line; they only reach the bundle if Info.plist takes
# them from the build settings. XcodeGen otherwise writes literal "1.0" / "1",
# and every upload after the first would be rejected as a duplicate build.
# shellcheck disable=SC2016
for want in 'CFBundleShortVersionString: $(MARKETING_VERSION)' 'CFBundleVersion: $(CURRENT_PROJECT_VERSION)'; do
  if grep -qF -- "$want" ios/project.yml; then
    pass "ios/project.yml Info.plist: ${want}"
  else
    fail "ios/project.yml Info.plist lacks '${want}' (version overrides would not reach the bundle)"
  fi
done

if [ "$fails" -ne 0 ]; then
  echo "${fails} check(s) failed" >&2
  exit 1
fi
echo "all iOS TestFlight workflow checks passed"
