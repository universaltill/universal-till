#!/usr/bin/env bash
# Reads a list of changed file paths on stdin; exits 0 when any of them can
# change the iOS app or its CI (so ios-ci must run on a macOS runner), 1 when
# none can. The one definition of "touches iOS", used (through
# scripts/ci/ios-ci-gate.sh, ut-docs#8169) by the Linux `changes` job and by the
# in-job gate in .github/workflows/ios-ci.yml (ut-docs#8082).
set -euo pipefail
grep -qE '^(ios|mobile)/|^\.github/workflows/ios-(ci|testflight)\.yml$|^scripts/ci/ios-|^scripts/ci/fetch-bundled-plugins\.sh$|^internal/plugins/bundled/|^web/public/assets/logo/unitill-logo\.svg$'
