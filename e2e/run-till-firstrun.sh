#!/usr/bin/env bash
# Boots a throwaway till that stays at first boot, for
# osk-first-run-system-keyboard.spec.ts (owner 2026-12-16: two keyboards
# during first-run setup on an Android tablet). Same shape as
# run-till-auth.sh (real setup wizard, no UT_AUTH=off), but its own server:
# login.spec.ts completes the wizard on the auth till, and this spec needs
# /setup to keep rendering for every test. It never submits the wizard.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
trap 'rm -rf "$DATA_DIR"' EXIT
PORT="${UT_E2E_FIRSTRUN_PORT:-8112}"
export UT_DATA_DIR="$DATA_DIR" UT_LISTEN_ADDR="127.0.0.1:${PORT}"
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER     # ut-docs#2704
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY   # ut-docs#3814
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK     # ut-docs#5237
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200
# Run the binary from inside the fresh data dir, never the repo root (see
# run-till-auth.sh: a CWD-relative legacy-data migration would pull in a
# real local dev database and the till would not be at first boot).
BIN="$DATA_DIR/.ut-e2e-firstrun-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
