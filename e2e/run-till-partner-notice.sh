#!/usr/bin/env bash
# Boots a throwaway till for bugreport-partner-notice-8757.spec.ts
# (ut-docs#8757): the same fresh-DB, demo-catalogue, auth-off till as
# run-till.sh, built from e2e/partner_notice_till, which turns the support
# partner notice on. The shipped build has it compiled off.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
trap 'rm -rf "$DATA_DIR"' EXIT
export UT_DATA_DIR="$DATA_DIR" UT_AUTH=off UT_LISTEN_ADDR=127.0.0.1:8113
# ut-docs#2704: never open the developer's browser on boot (the server's
# default); Playwright drives its own headless one. Overridable.
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
# ut-docs#3814: no LAN discovery (mDNS) from a throwaway till. Overridable.
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
# ut-docs#5237: never poll the real GitHub releases from a throwaway till —
# a new release would show "Update now" mid-run and move the status bar. Overridable.
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud

cd "$ROOT"
# The demo catalogue the sale screen and Items page render (ut-docs#539
# made it opt-in; same catalogue the import page's "Load sample data" seeds). Talks to the
# DB directly (internal/db.Open), unaffected by the CWD concern below.
go run ./e2e/seed_demo

# Build once, then run the BINARY (not `go run`) from INSIDE the fresh data
# dir, not the repo root: the app's one-time legacy-data migration
# (internal/paths.migrateLegacyDB) looks for ./data/unitill-pos.db relative
# to CWD, so running from the repo root would silently copy a real local
# dev database into this throwaway till. From the empty temp dir that path
# can never resolve to anything. Full story: the matching comment in
# run-till.sh.
BIN="$DATA_DIR/.ut-e2e-partner-notice-bin"
go build -o "$BIN" ./e2e/partner_notice_till
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
