#!/usr/bin/env bash
# The till of the `terms-locked` project (terms-locked.spec.ts, ADR-0289): as
# run-till-terms.sh, but the named day has passed and the cloud service of the
# shop is locked.
set -euo pipefail
export UT_E2E_TERMS_LOCKED=1 UT_E2E_TERMS_PORT="${UT_E2E_TERMS_LOCKED_PORT:-8120}"
exec bash "$(dirname "$0")/run-till-terms.sh"
