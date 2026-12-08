#!/usr/bin/env bash
# Same as run-till-gallery.sh but with sign-in ON (no UT_AUTH=off), so a REAL
# cashier session can be driven: item-gallery-cashier-7101.spec.ts. Boots a throwaway till whose demo item itm001 (Coca-Cola) has a four-picture
# gallery (ut-docs#7101, ADR-0218), for item-gallery-7101.spec.ts.
#
# Its own server + Playwright project rather than the shared default till: the
# seed gives itm001 a real photo and extra files, which would move the ground
# under every other spec that looks at the demo catalogue's pictures.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
trap 'rm -rf "$DATA_DIR"' EXIT
PORT="${UT_E2E_GALLERY_AUTH_PORT:-8111}"
export UT_DATA_DIR="$DATA_DIR" UT_LISTEN_ADDR="127.0.0.1:${PORT}"
# ut-docs#2704: never open the developer's browser on boot. Overridable.
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
# ut-docs#3814: no LAN discovery (mDNS) from a throwaway till. Overridable.
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
# ut-docs#5237: never poll the real GitHub releases from a throwaway till. Overridable.
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud

cd "$ROOT"
go run ./e2e/seed_demo
go run ./e2e/seed_docs_gallery

# Build then run the BINARY from inside the fresh data dir, not the repo
# root — see the matching comment in run-till.sh for why.
BIN="$DATA_DIR/.ut-e2e-gallery-auth-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
