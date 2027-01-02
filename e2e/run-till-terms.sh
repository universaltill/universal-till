#!/usr/bin/env bash
# The till of the `terms` project (terms-sign-bar.spec.ts, ADR-0289): a set-up
# till that already received the question of the opening page. It gets its own
# server because that question leads every admin page to /terms-sign.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
trap 'rm -rf "$DATA_DIR" ${UT_E2E_TERMS_DIR_FILE:+"$UT_E2E_TERMS_DIR_FILE"}' EXIT
if [ -n "${UT_E2E_TERMS_DIR_FILE:-}" ]; then echo "$DATA_DIR" > "$UT_E2E_TERMS_DIR_FILE"; fi
PORT="${UT_E2E_TERMS_PORT:-8119}"
export UT_DATA_DIR="$DATA_DIR" UT_AUTH="${UT_E2E_TERMS_AUTH:-off}" UT_LISTEN_ADDR="127.0.0.1:${PORT}"
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER     # ut-docs#2704
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY   # ut-docs#3814
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK     # ut-docs#5237
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200
cd "$ROOT"
go run ./e2e/seed_terms
BIN="$DATA_DIR/.ut-e2e-terms-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
