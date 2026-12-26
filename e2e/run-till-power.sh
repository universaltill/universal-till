#!/usr/bin/env bash
# Boots a throwaway till for power-panel-update-8701.spec.ts (ut-docs#8701):
# sign-in ON (the Power button needs a session), built as v1.0.0 and pointed at
# the local fake releases API, which offers v1.1.0. Its release source is a
# local port that takes the connection and never answers, as a dead internet
# line does: nothing is ever downloaded, and "Update and close" fails for real,
# so the spec can see the till sell and survive.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
FAKE_PORT=8115
DEAD_PORT=8116
FAKE_PID=""
cleanup() {
  if [ -n "$FAKE_PID" ]; then kill "$FAKE_PID" 2>/dev/null || true; wait "$FAKE_PID" 2>/dev/null || true; fi
  rm -rf "$DATA_DIR"
}
trap cleanup EXIT
trap 'exit 143' INT TERM
export UT_DATA_DIR="$DATA_DIR" UT_LISTEN_ADDR=127.0.0.1:8114
export UT_UPDATE_RELEASES_URL="http://127.0.0.1:${FAKE_PORT}/latest"
export UT_UPDATE_CHECK=1 # forced: this till needs the check, against the fake above
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud
# Under systemd (a CI runner passes INVOCATION_ID on) Close app is not offered.
unset INVOCATION_ID

node "$ROOT/e2e/fake-release-server.mjs" "$FAKE_PORT" /dev/null 1.0.0 1.1.0 1.0.1 "$DEAD_PORT" &
FAKE_PID=$!

cd "$ROOT"
BIN="$DATA_DIR/.ut-e2e-power-bin"
PKG=github.com/universaltill/universal-till/internal/buildinfo
go build -ldflags "-X ${PKG}.Version=1.0.0 -X ${PKG}.ReleasesBaseURL=https://127.0.0.1:${DEAD_PORT}" -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
