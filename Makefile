BIN=unitill-pos
VERSION?=0.1.0-dev
# internal/buildinfo.Version is the symbol the app actually reads (see that
# package's doc comment) — "main.version" doesn't exist anywhere in this
# codebase, so `-X main.version=...` used to be a silent no-op: `go build`
# does not error on an -X target that isn't a real symbol. Every `make
# build` binary reported Version="dev", which internal/updates.Newer treats
# as older than every release — with auto-update on, the till would
# silently replace a freshly built/deployed binary with the latest GitHub
# release minutes later (ut-docs#369, found deploying a field hotfix).
#
# The default is "0.1.0-dev", not "dev" and not a bare "0.1.0":
#  - not "dev": keep the stamping #369 added. "0.1.0-dev" ranks like 0.1.0
#    in updates.Newer (any newer release beats it, and a 0.1.0 release beats
#    its own -dev prerelease), so it is no more protected from auto-update
#    than 0.1.0 was: a field deploy still passes an explicit VERSION=x.y.z.
#  - not "0.1.0": marketplace releaseVersion accepts only dotted numbers, so
#    the "-dev" suffix makes it omit host_version and skip the local
#    min_host_version filter. A bare 0.1.0 would silently hide every plugin
#    listing needing a newer till from a dev build (ut-docs#2700).
# internal/plugins/marketplace/dev_build_version_test.go pins all of this.
# ADR-0160 §6: the source commit's time, so a first-party language bundle
# generated after it beats this build's built-in strings (internal/buildinfo).
BUILD_DATE ?= $(shell git show -s --format=%cI HEAD 2>/dev/null)
LDFLAGS=-s -w -X github.com/universaltill/universal-till/internal/buildinfo.Channel=sideload -X github.com/universaltill/universal-till/internal/buildinfo.ChannelStamp=ut-channel:sideload -X github.com/universaltill/universal-till/internal/buildinfo.Version=$(VERSION) -X github.com/universaltill/universal-till/internal/buildinfo.BuildDate=$(BUILD_DATE)
# ADR-0158: `UT_MARKETPLACE_KEY_HEX=<hex> make build` compiles the marketplace
# plugin-signing key in, as release builds do; unset = a source build.
# ADR-0178: UT_RELEASE_KEYS_HEX (comma list of release public keys) arms the
# self-updater's signature check; empty = SHA-256 only. Stamped with the
# marketplace key (guard-release-key-stamped.sh pairs the two).
UT_RELEASE_KEYS_HEX ?=
# ut-docs#8428: UT_FIRST_PARTY_PUBLISHER_KEY_HEX (Universal Till's first-party
# plugin-publisher public key) is stamped with the marketplace key too
# (guard-publisher-key-stamped.sh) and is required with it: a build with the
# marketplace key but no publisher key would treat no plugin as first-party.
UT_FIRST_PARTY_PUBLISHER_KEY_HEX ?=
ifneq ($(UT_MARKETPLACE_KEY_HEX),)
ifeq ($(UT_FIRST_PARTY_PUBLISHER_KEY_HEX),)
$(error UT_MARKETPLACE_KEY_HEX is set but UT_FIRST_PARTY_PUBLISHER_KEY_HEX is empty: set it (scripts/ci/resolve-publisher-key.sh) or unset both for a source build (ut-docs#8428))
endif
LDFLAGS += -X github.com/universaltill/universal-till/internal/buildinfo.MarketplacePublicKey=$(UT_MARKETPLACE_KEY_HEX) -X github.com/universaltill/universal-till/internal/buildinfo.FirstPartyPublisherKey=$(UT_FIRST_PARTY_PUBLISHER_KEY_HEX) -X github.com/universaltill/universal-till/internal/buildinfo.ReleasePublicKeys=$(UT_RELEASE_KEYS_HEX)
endif

.PHONY: licenses licenses-check build run test test-race-plugins test-race-pages test-race-data e2e e2e-seed docs-shots docs-shots-determinism prune-worktrees gen-settings-registry

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o bin/$(BIN) .

run: build
	./bin/$(BIN)

test:
	go test ./...

# The till settings registry artefact ut-cloud pins (ut-docs#5349). A data
# test fails when the committed file is stale.
gen-settings-registry:
	go run ./cmd/gen-settings-registry

# internal/pages' own -race runtime sits with no margin against (or past)
# the plain `go test` 600s per-package default (ut-docs#648) — this package
# is DB-heavy and -race instrumentation multiplies that cost, unlike the
# package's plain (non-race) runtime, which `make test` above already
# covers comfortably. CI runs -race only for the small boot-path packages
# (ci.yml's -race step, ut-docs#3014); internal/pages, internal/plugins and
# internal/data stay out of it — this target
# is the safe way to run it by hand (e.g. during Reviewer/Tester gate
# verification) without an unqualified `go test ./internal/pages/... -race`
# risking the bare default timeout. Same shape as the internal/plugins fix
# (ut-docs#643): a longer, explicit timeout instead of raising it globally,
# so a genuine hang elsewhere still fails within the normal default.
#
# The 30m timeout this target originally shipped with (ut-docs#1003) already
# had no real margin left: ut-docs#1034/#1119 measured a clean run at
# 1531s (~25.5min) — ~85% of that budget — after the TestFiscalSignAsk_*
# WASM-plugin suite (each subtest loads a real wazero module) grew the
# package further. 60m gives ~2.4x that measured runtime, matching the
# generous-margin shape of the internal/plugins precedent above (that
# package's own ~85-90s runtime against a 20m/1200s budget) instead of
# re-creating the same near-the-wire margin one test class later.
test-race-pages:
	go test -race -timeout 60m ./internal/pages/...

# internal/plugins under -race hits the same shape as internal/pages above,
# for the same reason: this package is heavy with real wazero WASM-module
# tests (each compiles/instantiates and runs actual guest bytecode), which
# -race instrumentation multiplies significantly — not a deadlock, just no
# margin against the bare default (ut-docs#2156, found via a go test -race
# timeout's goroutine dump naming a "surviving" plugins/tax-tr/okc/sim
# goroutine that was never the actual cause: two independent full runs
# confirmed the package genuinely completes, no hang, no failure — first
# a 900s-timeout run killed mid-flight while still legitimately loading a
# real wazero module (not blocked on anything), then a clean pass at
# 1078.827s (~18min)). 45m gives ~2.5x that measured runtime, the same
# generous-margin shape as test-race-pages above (~2.4x) and the original
# internal/plugins precedent (ut-docs#643, ~85-90s against a 20m budget).
# -race isn't run in CI for this package either (ci.yml's own comment on
# the internal/plugins step) — this is the safe way to run it by hand.
test-race-plugins:
	go test -race -timeout 45m ./internal/plugins/...

# internal/data hits the same shape as internal/pages/internal/plugins above,
# for a different underlying reason: this package's 854 tests all go through
# modernc.org/sqlite, a pure-Go SQLite implementation — every B-tree/VFS
# operation it performs is real Go code the race detector fully instruments,
# unlike a cgo driver whose C internals the detector can't see at all. Plain
# (no -race) runtime is ~70-105s; under -race three independent full runs
# measured 1290s/1306s (ut-docs#1366), 1416.679s and 1421.642s — no
# failures, no races detected, genuinely just slow.
#
# A real, cheaper-than-parallelism speedup exists and is NOT done here
# (independent review, ut-docs#1366): only 22 of 125 test files use the
# in-memory testsupport.NewCatalogTestDB helper. The other 51 files (438 of
# the 854 tests) instead open a fresh ON-DISK SQLite file per test via
# internal/db.Open, which replays all 27 migrations every time — measured
# at ~1.87s/call under -race vs ~0.10s/call for a pre-migrated template
# copied per test, i.e. roughly 55-58% of this package's -race runtime is
# migration replay, not irreducible SQLite-under-instrumentation cost.
# Sharing a pre-migrated template across those 51 files would still leave
# the package at/over the default 600s timeout, so it doesn't remove the
# need for this target — but it's real, scoped, separate follow-up work
# (a 51-file change), filed as ut-docs#2196 rather than attempted here.
# None of the 854 tests call t.Parallel() either; retrofitting safe
# parallelism across 125 test files is a separate, larger change again,
# not attempted in this fix.
#
# 60m gives ~2.5x the worst measured runtime (1421.642s), the same
# generous-margin shape as test-race-pages (~2.35x) and the original
# test-race-plugins precedent (~2.5x). -race isn't run in CI for this
# package either (ci.yml's own comment on the internal/plugins step) —
# this is the safe way to run it by hand (e.g. during Reviewer/Tester gate
# verification).
test-race-data:
	go test -race -timeout 60m ./internal/data/...

e2e-seed:
	UT_DB_PATH=./data/e2e.db go run ./scripts/e2e_seed/main.go

# Removes stale agent-created worktrees under .claude/worktrees/ that are
# already fully merged into origin/main and past the retention window
# (default 3 days) — see scripts/prune-stale-worktrees.sh (ut-docs#1567).
# Never touches a worktree that still holds unmerged or uncommitted work.
prune-worktrees:
	bash scripts/prune-stale-worktrees.sh

# Regenerates the user manual's screenshots (web/help/img/<locale>/<id>.png,
# one per routed help topic per shipped locale) against a real till, then
# rewrites web/help/img/manifest.json (per-topic hashes and a per-file
# surface record, ut-docs#6654) — the freshness record
# scripts/ci/guard-docs-shots.sh checks in CI. Run this and commit the result
# whenever a screen or a routed topic changes.
#
# Delegates to e2e/scripts/docs-shots.sh, which reuses a pre-installed
# Chromium when one is smoke-tested launchable (ut-docs#622) instead of
# always running `playwright install --with-deps chromium` — a cold cloud
# pipeline session can't download a browser, so without this the target was
# simply unrunnable there.
docs-shots:
	bash e2e/scripts/docs-shots.sh

# ut-docs#2184: proves docs-shots is byte-stable by running it TWICE and
# diffing every PNG + manifest.json — non-destructive, restores web/help/img/
# to its prior state on exit either way. See the script's own header for why
# this is a separate, opt-in target rather than folded into docs-shots
# itself (~5 minutes vs. ~2.5, not worth paying on every regeneration).
docs-shots-determinism:
	bash scripts/ci/guard-docs-shots-determinism.sh

e2e:
	@set -e; \
	UT_LAN_DISCOVERY=0 UT_UPDATE_CHECK=0 UT_NEVER_REGISTER=1 UT_STORE=sqlite UT_DB_PATH=./data/e2e.db UT_LISTEN_ADDR=127.0.0.1:8080 go run . & \
	E2E_PID=$$!; \
	trap 'kill $$E2E_PID' EXIT; \
	for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30; do \
		if curl -sf http://127.0.0.1:8080/ >/dev/null; then echo \"App is up\"; break; fi; \
		sleep 1; \
		if [ $$i -eq 30 ]; then echo \"App did not start in time\" >&2; exit 1; fi; \
	done; \
	(cd tests/e2e && BASE_URL=http://127.0.0.1:8080 npm run test:e2e)

# Open-source licences page for Settings -> About (ut-docs#6402), generated
# from go.mod and the module cache (no network when the build already ran).
licenses:
	go run ./tools/gen-licenses

licenses-check:
	go run ./tools/gen-licenses -check
