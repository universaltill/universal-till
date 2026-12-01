#!/usr/bin/env bash
# Boots a throwaway till for photo-cutout-3127.spec.ts (ut-docs#3127): the
# same fresh-DB, demo-catalogue, auth-off till as run-till.sh, with
# background removal configured (UT_AI_IMAGE_ENDPOINT + an allowed model)
# against a local fake rembg server (fake-rembg-server.mjs), so the item,
# category and variant photo pickers offer "Remove background".
#
# Its own server + Playwright project: the shared default till must keep
# rendering the pickers as a shop with no rembg service sees them — the
# built-in engine (photo-cutout-builtin-4137.spec.ts pins that).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
FAKE_PORT=8102
FAKE_PID=""
cleanup() {
  # Waited for too: the fake may still read $DATA_DIR. The till itself is stopped
  # and waited for by ut_e2e_serve before this trap runs (ut-docs#7498).
  if [ -n "$FAKE_PID" ]; then kill "$FAKE_PID" 2>/dev/null || true; wait "$FAKE_PID" 2>/dev/null || true; fi
  rm -rf "$DATA_DIR"
}
trap cleanup EXIT
trap 'exit 143' INT TERM
export UT_DATA_DIR="$DATA_DIR" UT_AUTH=off UT_LISTEN_ADDR=127.0.0.1:8101
export UT_AI_IMAGE_ENDPOINT="http://127.0.0.1:${FAKE_PORT}" UT_AI_IMAGE_MODEL=u2netp
# ut-docs#2704: never open the developer's browser on boot (the server's
# default); Playwright drives its own headless one. Overridable.
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
# ut-docs#3814: no LAN discovery (mDNS) from a throwaway till. Overridable.
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
# ut-docs#5237: never poll the real GitHub releases from a throwaway till —
# a new release would show "Update now" mid-run and move the status bar. Overridable.
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud

node "$ROOT/e2e/fake-rembg-server.mjs" "$FAKE_PORT" &
FAKE_PID=$!

cd "$ROOT"
# The demo catalogue the Items page renders (same as run-till.sh).
go run ./e2e/seed_demo

# Build then run the BINARY from inside the fresh data dir, not the repo
# root — see the matching comment in run-till.sh for why.
BIN="$DATA_DIR/.ut-e2e-cutout-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
