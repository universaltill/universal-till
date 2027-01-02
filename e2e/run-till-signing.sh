#!/usr/bin/env bash
# The till of the `signing` project (fiscal-easy-connect.spec.ts, ADR-0298):
# sign-in on, a test cloud signer installed, and a fake cloud that offers the
# easy connection. Its own server: the spec makes it a German shop.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
TILL_PORT="${UT_E2E_SIGNING_PORT:-8122}"
FAKE_PORT="${UT_E2E_SIGNING_CLOUD_PORT:-8123}"
FAKE_PID=""
cleanup() {
  if [ -n "$FAKE_PID" ]; then kill "$FAKE_PID" 2>/dev/null || true; wait "$FAKE_PID" 2>/dev/null || true; fi
  rm -rf "$DATA_DIR"
}
trap cleanup EXIT
trap 'exit 143' INT TERM
export UT_DATA_DIR="$DATA_DIR" UT_LISTEN_ADDR="127.0.0.1:${TILL_PORT}"
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER     # ut-docs#2704
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY   # ut-docs#3814
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK     # ut-docs#5237
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200
export UT_MARKETPLACE_ENDPOINT_URL="http://127.0.0.1:${FAKE_PORT}"
export UT_MARKETPLACE_STORE_ID=signing-store
export UT_MARKETPLACE_DEVICE_ID=signing-device
export UT_MARKETPLACE_MERCHANT_TOKEN=signing-token
cd "$ROOT"
go run ./e2e/seed_cloud_signer
go build -o "$DATA_DIR/.ut-e2e-fake-cloud" ./e2e/fake_signing_cloud
"$DATA_DIR/.ut-e2e-fake-cloud" "$FAKE_PORT" &
FAKE_PID=$!
BIN="$DATA_DIR/.ut-e2e-signing-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
