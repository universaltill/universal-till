#!/usr/bin/env bash
# The till of the `terms-window` project (terms-window.spec.ts, ut-docs#9081): as
# run-till-terms.sh, but with sign-in (a manager and a cashier), so that Lock is
# there and every test is an opening of its own. The spec puts the question back
# through the data dir, whose path is handed over in e2e/.terms-window-dir.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
export UT_E2E_TERMS_USERS=1 UT_E2E_TERMS_AUTH=on UT_E2E_TERMS_DIR_FILE="$HERE/.terms-window-dir"
export UT_E2E_TERMS_PORT="${UT_E2E_TERMS_WINDOW_PORT:-8121}"
exec bash "$HERE/run-till-terms.sh"
