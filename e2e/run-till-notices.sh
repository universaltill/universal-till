#!/usr/bin/env bash
# Boots a throwaway till for the notices spec (notices-5366.spec.ts, ADR-0176,
# ut-docs#5366): same idea as run-till-move.sh -- store credentials in the
# environment and UT_MARKETPLACE_ENDPOINT_URL pointed at fake-notices-cloud.mjs,
# so the till pulls notices through the REAL cloudsync path (request, re-
# validation, mirror, acks), not a mocked route. UT_TEST_CLOUDSYNC_TICK_MS
# makes it check in every second so a spec can watch a notice arrive.
#
# Its own server + Playwright project: a registered till talking to a fake
# cloud changes what every cloudsync tick does, which must not leak into the
# shared default till.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
# The e2e spec uses 8103 (till) / 8104 (fake cloud). The manual's docs-shots run
# (playwright.docs.config.ts) sets NOTICES_TILL_PORT / NOTICES_FAKE_PORT to its own
# pair and NOTICES_FIXTURE=docs, which preloads the fixed screenshot set.
TILL_PORT="${NOTICES_TILL_PORT:-8103}"
FAKE_PORT="${NOTICES_FAKE_PORT:-8104}"
FIXTURE="${NOTICES_FIXTURE:-}"
FAKE_PID=""
cleanup() {
  # Waited for too: the fake may still read $DATA_DIR. The till itself is stopped
  # and waited for by ut_e2e_serve before this trap runs (ut-docs#7498).
  if [ -n "$FAKE_PID" ]; then kill "$FAKE_PID" 2>/dev/null || true; wait "$FAKE_PID" 2>/dev/null || true; fi
  rm -rf "$DATA_DIR"
}
trap cleanup EXIT
trap 'exit 143' INT TERM
export UT_DATA_DIR="$DATA_DIR" UT_AUTH=off UT_LISTEN_ADDR="127.0.0.1:${TILL_PORT}"
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud
export UT_TEST_CLOUDSYNC_TICK_MS=1000
export UT_MARKETPLACE_ENDPOINT_URL="http://127.0.0.1:${FAKE_PORT}"
export UT_MARKETPLACE_STORE_ID=notices-store
export UT_MARKETPLACE_DEVICE_ID=notices-device
export UT_MARKETPLACE_MERCHANT_TOKEN=notices-token

cd "$ROOT"
node "$ROOT/e2e/fake-notices-cloud.mjs" "$FAKE_PORT" "$FIXTURE" &
FAKE_PID=$!

go run ./e2e/seed_demo

BIN="$DATA_DIR/.ut-e2e-notices-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
