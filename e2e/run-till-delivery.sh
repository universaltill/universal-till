#!/usr/bin/env bash
# Boots a throwaway till with delivery orders for
# delivery-board-geometry-6988.spec.ts (ut-docs#6988 Tester D1).
#
# Its own server + Playwright project: a till with delivery orders shows the
# delivery strip on EVERY screen, which would move the ground under every
# other spec on the shared default till. Dummy cloud credentials pointed at a
# closed port make this till's delivery Accept buttons render (the till acts
# only where it can reach the cloud); nothing is ever sent anywhere.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
trap 'rm -rf "$DATA_DIR"' EXIT
TILL_PORT="${DELIVERY_TILL_PORT:-8108}"
export UT_DATA_DIR="$DATA_DIR" UT_AUTH=off UT_LISTEN_ADDR="127.0.0.1:${TILL_PORT}"
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud
export UT_MARKETPLACE_ENDPOINT_URL="http://127.0.0.1:1/api"
export UT_MARKETPLACE_STORE_ID=e2e-delivery-store
export UT_MARKETPLACE_DEVICE_ID=e2e-delivery-device
export UT_MARKETPLACE_MERCHANT_TOKEN=e2e-delivery-token

cd "$ROOT"
go run ./e2e/seed_demo
go run ./e2e/seed_delivery

BIN="$DATA_DIR/.ut-e2e-delivery-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
