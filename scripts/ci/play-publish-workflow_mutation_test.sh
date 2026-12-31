#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2181
# Proves play-publish-workflow_test.sh has teeth (review F11): each mutation
# removes one protection from a COPY of the workflow / release.yml /
# verify-release-tag.sh; the wiring test must then fail. Any mutant that still
# passes (or does not change the file) fails this script.
set -eu # no pipefail: the checks pipe a captured text into grep -q, whose early exit would SIGPIPE the writer on Linux
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
T="$ROOT/scripts/ci/play-publish-workflow_test.sh"
W="$ROOT/.github/workflows/play-publish.yml"; R="$ROOT/.github/workflows/release.yml"; V="$ROOT/scripts/ci/verify-release-tag.sh"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
fails=0
base() { WF="$W" bash "$T" "$W" >/dev/null 2>&1; }
base || { echo "FAIL - the unmutated files do not pass the wiring test"; exit 1; }
# mut <name> <file: W|R|V> <python expression on s>
mut() {
  local name="$1" which="$2" expr="$3" src out
  case "$which" in W) src="$W" ;; R) src="$R" ;; V) src="$V" ;; esac
  out="$tmp/$name"
  python3 -I - "$src" "$out" "$expr" <<'PY'
import sys
s = open(sys.argv[1]).read()
n = eval(sys.argv[3])
if n == s: print("NOCHANGE"); sys.exit(3)
open(sys.argv[2], "w").write(n)
PY
  [ $? = 0 ] || { echo "FAIL - mutation $name changed nothing"; fails=$((fails + 1)); return; }
  case "$which" in
    W) wf="$out"; rel="$R"; vt="$V" ;; R) wf="$W"; rel="$out"; vt="$V" ;; V) wf="$W"; rel="$R"; vt="$out" ;;
  esac
  if REL="$rel" VT="$vt" bash "$T" "$wf" >/dev/null 2>&1; then echo "FAIL - mutant survived: $name"; fails=$((fails + 1)); else echo "ok   - mutant killed: $name"; fi
}
mut extra-trigger-workflow_call W 's.replace("  workflow_dispatch:\n", "  workflow_call:\n  workflow_dispatch:\n",1)'
mut extra-trigger-repo-dispatch W 's.replace("  workflow_dispatch:\n", "  repository_dispatch:\n  workflow_dispatch:\n",1)'
mut extra-trigger-push W 's.replace("on:\n", "on:\n  push:\n",1)'
mut inline-on W 's.replace("on:\n  workflow_dispatch:", "on: [workflow_dispatch, push]\n_x:",1)'
mut no-persist-false W 's.replace("persist-credentials: false", "persist-credentials: true",1)'
mut idtoken-in-build W 's.replace("    timeout-minutes: 60\n", "    timeout-minutes: 60\n    permissions:\n      id-token: write\n",1)'
mut homelab-runner W 's.replace("runs-on: ubuntu-latest", "runs-on: homelab",1)'
mut object-env W 's.replace("    environment: play-sign\n", "    environment:\n      name: play-sign\n",1)'
mut sign-back-in-internal W 's.replace("    environment: play-sign\n", "    environment: play-internal\n",1)'
mut sign-no-environment W 's.replace("    environment: play-sign\n", "",1)'
mut upload-in-play-sign W 's.replace("    environment: play-internal\n", "    environment: play-sign\n",1)'
mut sign-gets-google W 's.replace("      - name: Sign the bundle with the upload key\n", "      - uses: google-github-actions/auth@7c6bc770dae815cd3e89ee6cdf493a5fab2cc093\n        with:\n          workload_identity_provider: x\n      - name: Sign the bundle with the upload key\n",1)'
mut upload-gets-azure W 's.replace("      - id: auth\n", "      - uses: azure/login@a641126d1b8aa4d1fa005f4f92df94a3a4c4c906\n      - id: auth\n",1)'
mut build-environment W 's.replace("    timeout-minutes: 60\n", "    timeout-minutes: 60\n    environment: play-internal\n",1)'
mut prod-env-upload W 's.replace("environment: play-internal", "environment: play-production",1)'
mut play-sign-in-release R 's.replace("    environment: release-signing\n", "    environment: play-sign\n",1)'
mut play-sign-second-use W 's.replace("    environment: play-internal\n", "    environment: play-internal\n    # x\n    env2: play-sign\n",1)'
mut prod-env-sign W 's.replace("environment: play-sign", "environment: play-production",1)'
mut dry-run-default-false W 's.replace("default: true", "default: false",1)'
mut tag-checkout-in-sign W 's.replace("      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1\n        with:\n          persist-credentials: false\n      - uses: actions/download-artifact", "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1\n        with:\n          ref: ${{ needs.build.outputs.source_sha }}\n          persist-credentials: false\n      - uses: actions/download-artifact",1)'
mut main-ref-check-removed W 's.replace("\"$REF\" != \"refs/heads/main\"", "false",1)'
mut tag-script-removed W 's.replace("verify-release-tag.sh", "true")'
mut gradle-no-channel W 's.replace("-PinstallChannel=play", "")'
mut gradle-multiplied-code W 's.replace("-PversionCode=\"$VERSION_BASE\"", "-PversionCode=\"$VERSION_CODE\"",1)'
mut unpinned-action W 's.replace("actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e", "actions/setup-go@v7",1)'
mut gomobile-latest W 's.replace("gomobile@v0.0.0-20260709172247-6129f5bee9d5", "gomobile@latest",1)'
mut concurrency-no-dry-run W 's.replace("play-publish-${{ inputs.dry_run }}", "play-publish",1)'
mut internal-parked-run-blocks W "s.replace(\"cancel-in-progress: \${{ !inputs.dry_run && (inputs.production_action == 'none' || inputs.production_action == '') }}\", \"cancel-in-progress: false\",1)"
mut workflow-cancels-production W "s.replace(\"cancel-in-progress: \${{ !inputs.dry_run && (inputs.production_action == 'none' || inputs.production_action == '') }}\", \"cancel-in-progress: true\",1)"
mut cert-pin-removed W 's.replace("play-upload-cert-sha256.txt", "x.txt")'
mut secrets-used W 's.replace("vars.AZURE_TENANT_ID", "secrets.AZURE_TENANT_ID",1)'
mut allow-unsigned-removed W 's.replace("--allow-unsigned", "")'
mut sign-checkout-tag-by-name W 's.replace("        with:\n          persist-credentials: false\n      - uses: actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333 # v8.0.2\n        with:\n          name: play-aab-unsigned", "        with:\n          ref: v${{ needs.build.outputs.version }}\n          persist-credentials: false\n      - uses: actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333 # v8.0.2\n        with:\n          name: play-aab-unsigned",1)'
mut upload-runs-artifact-script W 's.replace("run: bash scripts/ci/play-upload.sh", "run: bash \"$RUNNER_TEMP/in/up.sh\"",1)'
mut permissions-write-all W 's.replace("permissions:\n  contents: read\nconcurrency", "permissions: write-all\nconcurrency",1)'
mut permissions-extra-write W 's.replace("permissions:\n  contents: read\nconcurrency", "permissions:\n  contents: write\nconcurrency",1)'
mut release-cert-compare-disabled W 's.replace("if [ -n \"$signer\" ] && grep", "if false && grep",1)'
mut pin-precheck-neutered W 's.replace("        run: bash scripts/ci/check-play-pins.sh\n", "        run: \"true\"\n",1)'
mut build-precheck-hard-fails-dry-run W 's.replace("check-play-pins.sh --warn-only", "check-play-pins.sh",1)'
mut build-precheck-removed W 's.replace("Pin pre-check (warn only on a dry run)", "Pin note",1)'
mut sign-pin-message-loses-owner-command W 's.replace("Owner: run \x27bash scripts/ci/set-play-upload-pin.sh <upload.keystore>\x27 (runbook step E), merge", "merge",1)'
mut sign-check-without-cert-pin W 's.replace(" --expect-cert-sha256 \"$pin\")\"", ")\"",1)'
mut retention-1-day W 's.replace("retention-days: 7", "retention-days: 1")'
mut release-dispatch-on-tag R 's.replace("gh workflow run play-publish.yml --ref main", "gh workflow run play-publish.yml --ref \"$TAG\"",1)'
mut release-dispatch-ungated R "s.replace(\"if: \${{ vars.PLAY_PUBLISH_ENABLED == 'true' }}\", \"\",1)"
mut verify-ancestor-removed V 's.replace("git merge-base --is-ancestor", "true",1)'
mut verify-regex-removed V 's.replace("^[0-9]+\\.[0-9]+\\.[0-9]+$", "^.*$",1)'
# --- ut-docs#6410: the production job (built but shut) ---------------------------
PIF="inputs.production_action != 'none' && inputs.production_action != '' && github.repository"
NONE="(inputs.production_action == 'none' || inputs.production_action == '') && "
mut prod-if-ungated W "s.replace(\"if: \${{ $PIF\", \"if: \${{ github.repository\",1)"
mut prod-if-only-nonempty W "s.replace(\"inputs.production_action != 'none' && inputs.production_action != '' && github.repository\", \"inputs.production_action != '' && github.repository\",1)"
mut build-runs-with-action W "s.replace(\"  build:\n    if: \${{ $NONE\", \"  build:\n    if: \${{ \",1)"
mut sign-runs-with-action W "s.replace(\"    needs: build\n    if: \${{ !inputs.dry_run && $NONE\", \"    needs: build\n    if: \${{ !inputs.dry_run && \",1)"
mut upload-runs-with-action W "s.replace(\"    needs: [build, sign]\n    if: \${{ !inputs.dry_run && $NONE\", \"    needs: [build, sign]\n    if: \${{ !inputs.dry_run && \",1)"
mut cleanup-runs-with-action W "s.replace(\"always() && !inputs.dry_run && $NONE\", \"always() && !inputs.dry_run && \",1)"
mut action-default-start W 's.replace("        default: none\n", "        default: start\n",1)'
mut action-extra-option W 's.replace("          - complete\n", "          - complete\n          - promote\n",1)'
mut action-option-dropped-none W 's.replace("          - none\n", "",1)'
mut action-free-text W 's.replace("        type: choice\n        required: false\n        default: none\n", "        type: string\n        required: false\n        default: none\n",1)'
mut fraction-extra-option W 's.replace("          - \"0.5\"\n", "          - \"0.5\"\n          - \"1.0\"\n",1)'
mut fraction-free-text W 's.replace("        type: choice\n        required: false\n        default: \"0.05\"\n", "        type: number\n        required: false\n        default: \"0.05\"\n",1)'
mut extra-input-track W 's.replace("      production_fraction:\n", "      track:\n        default: production\n      production_fraction:\n",1)'
mut prod-env-internal W 's.replace("    environment: play-production\n", "    environment: play-internal\n",1)'
mut prod-no-environment W 's.replace("    environment: play-production\n", "",1)'
mut prod-object-env W 's.replace("    environment: play-production\n", "    environment:\n      name: play-production\n",1)'
mut prod-second-job-in-env W 's.replace("    environment: play-internal\n", "    environment: play-production\n",1)'
mut prod-homelab-runner W 's.replace("    runs-on: ubuntu-latest # public repo: GitHub-hosted only\n    timeout-minutes: 15\n", "    runs-on: homelab\n    timeout-minutes: 15\n",1)'
mut prod-needs-build W 's.replace("    timeout-minutes: 15\n    environment: play-production\n", "    timeout-minutes: 15\n    needs: build\n    environment: play-production\n",1)'
mut prod-main-check-removed W 's.replace("if [ \"$REF\" != \"refs/heads/main\" ]; then\n            echo \"::error::a production action", "if false; then\n            echo \"::error::a production action",1)'
mut prod-main-check-dry-run-only W 's.replace("if [ \"$REF\" != \"refs/heads/main\" ]; then\n            echo \"::error::a production action", "if [ \"$DRY_RUN\" != \"true\" ] && [ \"$REF\" != \"refs/heads/main\" ]; then\n            echo \"::error::a production action",1)'
mut prod-tag-verify-removed W 's.replace("bash scripts/ci/verify-release-tag.sh \"$version\" >/dev/null", "true",1)'
mut prod-version-optional W 's.replace("[ -n \"$INPUT_VERSION\" ] || { echo \"::error::a production action needs", "[ -n \"$INPUT_VERSION\" ] && { echo \"::error::a production action needs",1)'
mut prod-inline-version-code W 's.replace("          bash scripts/ci/verify-release-tag.sh \"$version\" >/dev/null\n          read -r base code <<<\"$(bash scripts/ci/play-version-code.sh \"$version\")\"", "          bash scripts/ci/verify-release-tag.sh \"$version\" >/dev/null\n          base=1; code=$((base * 10 + 5))",1)'
mut build-inline-version-code W 's.replace("read -r base code <<<\"$(bash scripts/ci/play-version-code.sh \"$version\")\"", "base=1; code=15",1)'
mut prod-internal-account W 's.replace("vars.GOOGLE_PLAY_PRODUCTION_SA", "vars.GOOGLE_PLAY_RELEASER_SA",1)'
mut upload-production-account W 's.replace("vars.GOOGLE_PLAY_RELEASER_SA", "vars.GOOGLE_PLAY_PRODUCTION_SA",1)'
mut prod-wider-scope W 's.replace("          service_account: ${{ vars.GOOGLE_PLAY_PRODUCTION_SA }}\n          token_format: access_token\n          access_token_scopes: https://www.googleapis.com/auth/androidpublisher", "          service_account: ${{ vars.GOOGLE_PLAY_PRODUCTION_SA }}\n          token_format: access_token\n          access_token_scopes: https://www.googleapis.com/auth/cloud-platform",1)'
mut prod-gets-azure W 's.replace("      - name: Build the rollout program (no token, no download)\n", "      - uses: azure/login@a641126d1b8aa4d1fa005f4f92df94a3a4c4c906\n      - name: Build the rollout program (no token, no download)\n",1)'
mut prod-uses-secret W 's.replace("          ACTION: ${{ inputs.production_action }}\n", "          ACTION: ${{ inputs.production_action }}\n          KEY: ${{ secrets.PLAY_KEY }}\n",1)'
mut prod-builds-bundle W 's.replace("      - name: Build the rollout program (no token, no download)\n", "      - run: cd android && ./gradlew :app:bundlePlayRelease -PinstallChannel=play\n      - name: Build the rollout program (no token, no download)\n",1)'
mut prod-uploads W 's.replace("      - name: Roll out on the production track", "      - run: bash scripts/ci/play-upload.sh\n      - name: Roll out on the production track",1)'
mut prod-downloads-artifact W 's.replace("      - name: Build the rollout program (no token, no download)\n", "      - uses: actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333\n      - name: Build the rollout program (no token, no download)\n",1)'
mut prod-build-with-proxy W 's.replace("          GOPROXY: \"off\"\n", "          GOPROXY: https://proxy.golang.org\n",1)'
mut prod-build-any-toolchain W 's.replace("          GOTOOLCHAIN: local\n", "          GOTOOLCHAIN: auto\n",1)'
mut prod-go-cache-restored W 's.replace("          cache: false\n", "          cache: true\n",1)'
mut prod-token-in-build-step W 's.replace("          GOTOOLCHAIN: local\n", "          GOTOOLCHAIN: local\n          PLAY_ACCESS_TOKEN: ${{ steps.auth.outputs.access_token }}\n",1)'
mut prod-go-run-instead W 's.replace("\"$RUNNER_TEMP/play-rollout\" -package com.universaltill.pos", "go run ./scripts/play-rollout -package com.universaltill.pos",1)'
mut prod-extra-argument W 's.replace("-dry-run=\"$DRY_RUN\" | tee", "-dry-run=\"$DRY_RUN\" -track beta | tee",1)'
mut prod-dry-run-hardwired W 's.replace("-dry-run=\"$DRY_RUN\" | tee", "-dry-run=false | tee",1)'
mut prod-other-package W 's.replace("-package com.universaltill.pos", "-package \"$PKG\"",1)'
mut prod-no-pipefail W 's.replace("          set -euo pipefail\n          \"$RUNNER_TEMP/play-rollout\" -package", "          \"$RUNNER_TEMP/play-rollout\" -package",1)'
mut prod-no-preflight W 's.replace("-preflight -package", "-package",1)'
mut prod-preflight-holds-token W 's.replace("(no token yet)\n        env:\n", "(no token yet)\n        env:\n          PLAY_ACCESS_TOKEN: ${{ steps.auth.outputs.access_token }}\n",1)'
mut prod-preflight-step-renamed W 's.replace("      - name: Preflight, Google Play opened and inputs valid (no token yet)", "      - name: Preflight after the login",1)'
mut prod-input-spliced W 's.replace("-action \"$ACTION\"", "-action \"${{ inputs.production_action }}\"",1)'
mut prod-checkout-other-ref W 's.replace("          fetch-depth: 0\n          persist-credentials: false\n      - name: Resolve the release", "          fetch-depth: 0\n          ref: ${{ inputs.version }}\n          persist-credentials: false\n      - name: Resolve the release",1)'
mut prod-concurrency-removed W 's.replace("    concurrency:\n      group: play-production\n      cancel-in-progress: false\n", "",1)'
mut prod-concurrency-per-action W 's.replace("      group: play-production\n", "      group: play-production-${{ inputs.production_action }}\n",1)'
mut prod-cancel-in-progress W 's.replace("      group: play-production\n      cancel-in-progress: false\n", "      group: play-production\n      cancel-in-progress: true\n",1)'
mut workflow-concurrency-shared-lane W "s.replace(\"-\${{ (inputs.production_action == 'none' || inputs.production_action == '') && 'internal' || 'production' }}\n\", \"\n\",1)"
mut run-name-looks-internal W "s.replace(\"\${{ inputs.production_action != 'none' && inputs.production_action != '' && format(' production={0}', inputs.production_action) || '' }}\n\", \"\n\",1)"
mut marker-added-while-shut W 's.replace("on:\n  workflow_dispatch:", "# store-release:allow ut-docs#6411 owner opened Google Play\non:\n  workflow_dispatch:",1)'
mut prod-id-token-dropped W 's.replace("      id-token: write # OIDC to Google only; no signing key, no Azure identity\n", "",1)'
[ "$fails" = 0 ]
