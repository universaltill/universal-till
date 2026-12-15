#!/usr/bin/env bash
# Boots a throwaway till for the e2e suite (fresh DB each run, demo catalog
# seeded explicitly below — since ut-docs#539 the migrations no longer seed
# it — auth off so specs drive the UI directly).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA_DIR="$(mktemp -d)"
trap 'rm -rf "$DATA_DIR"' EXIT
export UT_DATA_DIR="$DATA_DIR" UT_AUTH=off UT_LISTEN_ADDR=127.0.0.1:8091
# ut-docs#2704: never open the developer's browser on boot (the server's
# default); Playwright drives its own headless one. Overridable.
: "${UT_OPEN_BROWSER:=0}"; export UT_OPEN_BROWSER
# ut-docs#3814: no LAN discovery (mDNS advertise/browse) from a throwaway till.
# A real till on the developer's LAN otherwise showed up in the "Found a main
# till on this network" banner of regenerated manual screenshots. Overridable.
: "${UT_LAN_DISCOVERY:=0}"; export UT_LAN_DISCOVERY
# ut-docs#5237: never poll the real GitHub releases from a throwaway till —
# a new release would show "Update now" and change regenerated screenshots. Overridable.
: "${UT_UPDATE_CHECK:=0}"; export UT_UPDATE_CHECK
: "${UT_NEVER_REGISTER:=1}"; export UT_NEVER_REGISTER # ADR-0200: a throwaway till never registers itself in the cloud

cd "$ROOT"
# Installs the real FAQ plugin (page entry + content bundles) so faq.spec.ts
# can drive an actually-installed plugin page, not a mocked route. Talks to
# the DB directly (internal/db.Open), not through config/paths, so it's
# unaffected by the CWD concern below.
go run ./e2e/seed_faq

# Restores the demo catalogue the specs scan (ut-docs#539 made it opt-in;
# this runs the same catalogue seed as the import page's "Load sample data").
go run ./e2e/seed_demo

# ut-docs#359: a few fixed-date sales + invoices so the manual's reports /
# invoices screenshots aren't empty. Opt-in: only `make docs-shots` sets the
# flag (playwright.docs.config.ts); the real e2e suite never sees these rows.
if [ "${UT_DOCS_SHOTS_SEED_SALES:-}" = "1" ]; then
  go run ./e2e/seed_docs_sales
fi

# ut-docs#6566: a card terminal test plugin (declares payment.<key>.readers) and
# three registry readers, for the "Card readers" manual screenshot and the
# "Which reader?" picker specs. Opt-in like the docs sales above: the docs
# harness sets UT_DOCS_SHOTS_SEED_SALES, a picker spec asks for
# UT_E2E_SEED_CARD_READERS=1; the plain e2e suite's tills stay reader-free.
if [ "${UT_DOCS_SHOTS_SEED_SALES:-}" = "1" ] || [ "${UT_E2E_SEED_CARD_READERS:-}" = "1" ]; then
  go run ./e2e/seed_card_readers
fi

# ut-docs#7101: itm001 with a four-picture gallery (the files, rows, download
# state and gallery.json), for the manual's gallery screenshots and the gallery
# e2e spec's own till (run-till-gallery.sh). Opt-in like the docs sales above:
# only the docs harness sets UT_DOCS_SHOTS_SEED_SALES; the shared e2e suite's
# tills stay gallery-free.
if [ "${UT_DOCS_SHOTS_SEED_SALES:-}" = "1" ]; then
  go run ./e2e/seed_docs_gallery
fi

# Build once, then run the BINARY (not `go run`) from INSIDE the fresh data
# dir, not the repo root. `go run` (even with `-C`) ties the process's
# working directory to the module root — and the app's one-time legacy-data
# migration (internal/paths.migrateLegacyDB) looks for ./data/unitill-pos.db
# relative to CWD. Running from the repo root silently copies a real local
# dev database into what's supposed to be a throwaway till (confirmed live
# 2026-07-29: a from-scratch install test landed on a login screen with a
# real operator's PIN already set, because it inherited that operator's
# actual local ~/repos/.../data/unitill-pos.db). Running the built binary
# from the empty temp dir means that path can never resolve to anything.
BIN="$DATA_DIR/.ut-e2e-bin"
go build -o "$BIN" "$ROOT"
cd "$DATA_DIR"
# shellcheck source=e2e/run-till-lib.sh
source "$ROOT/e2e/run-till-lib.sh"
ut_e2e_serve "$BIN"
