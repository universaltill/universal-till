# Review: feat/shop-details-address-countries (shop details, address lookup, countries, customers, setting history)

Reviewer: Opus 5.5 (independent of the Dev/orchestrator model, Sonnet 5.5), via Skill(reviewer), 2026-12-13.
Scope: `git diff origin/main...HEAD` (62 commits, ~22k lines; PNGs, goldens and locale JSON bulk skipped).

## Verdict

**Changes requested (one blocker, B1).** Security and data-safety design holds up: the SSRF guard, keeping tokens out of logs, history redaction, migrations, erasure and replica guards are all sound. Before the push, B1 must be cleared. The CI deadcode guard would fail. The medium findings can be follow-up cards, except M1, which is a one-line wording fix in a legal string.

Pre-flight: help topics `updated` (shop-details, customers, about, choose-shop-type, menu and others); `en.json` → `en.meta.json` `updated` (guard-i18n-meta green); docs-shots `updated` (5110657ca, not re-run here); `reference/` pages `n/a` (ADRs 0254-0256 are in ut-docs); README `not verified`; cloud mirror `docs/shop-type-defaults-matrix.json` added to `cloud-mirror-files.txt`, so the PR needs a `ut-cloud#N` link or a `cloud-mirror:none` line.

## Findings

| # | Sev | Where | Finding and failure scenario | Status |
|---|---|---|---|---|
| B1 | Blocker | `internal/shoptemplate/diff.go:60` `Diff`; `internal/shopoverrides/overrides.go:69` `TemplateDefaultKeys`, `:193` `Effective`; `internal/data/refpack.go:166,176` `RefReader.Close/Meta`; `internal/pages/sync_api.go:264` `advertisableHost` | `guard-deadcode-baseline.sh` (ci.yml build job) reports new unreachable functions. Each one is now called only from tests, so CI goes red on the first push. Fix: delete them and move the tests onto the live callers (`DiffDefaults`, `advertisableHostPort`). Or wire them in, for example close the `RefReader` handles on eviction (see M2). The baseline is shrink-only, so they must not be added to it. The `listenport.*` hits are local false positives: they are called from `mobile/mobile.go`, which the local run does not compile. | Open (Dev) |
| B2 | High | repo root `--help` (1621 lines), `data/refdata/{GB.db,base.db,state.json}` | Leftovers were committed: a settings-registry dump from running the generator with `--help` (78ab8f95e), and a debug run's test packs (`sha256:"x"`, 41a9c3c4b). Shipping them would put a stray file in the repo and a fake pack state in every checkout's `./data`. | **Fixed**: `git rm`; `.gitignore` gets `data/refdata/` |
| B3 | High | `internal/shoptypedefaults/syncer.go:56`, `internal/pages/customers_page.go:48`, `internal/pages/shop_details_address_test.go:25` | `golangci-lint` reported 3 `unused` issues (unused `mu` field, unused `customerVisitNoteView` type, unused test field). The lint gate requires 0. | **Fixed**: removed; lint now 0 issues |
| B4 | Low | `internal/refdata/sync.go:186` | `Syncer.wait` was unused, a deadcode finding. | **Fixed**: removed |
| M1 | Medium (privacy/legal wording) | `internal/addresslookup/cloud.go:185-195`; `address.send_note`; package doc `addresslookup.go:7`, `shop_details_lookup.go:3-7` | `Chain.Search` hands the typed text to Photon (photon.komoot.io) not only when the cloud is unreachable. It does the same on the cloud's `not_found`, `invalid` and `busy` answers. Scenario: a cashier types a customer's street; the cloud is up but finds nothing; the street text goes to a third party. The legal string says "OpenStreetMap if it is unreachable", so it under-states this. The package docs still say "only the country and the postcode leave the till". Fix: reword the note (for example "...or OpenStreetMap when Universal Till has no answer") with `review: legal`, and correct the two doc comments. Or limit the fallback to `ErrFallback`. | Open |
| M2 | Medium | `internal/data/refpack.go:143-163`, `internal/refdata/store.go:165,198` | `RefReader` keeps a read-only SQLite handle open per pack path and never closes it (Close is never called). On the Windows (MS Store) build, `os.Rename` of a newer pack over an open file fails. Every manifest round then downloads up to 10 MiB, fails the install and backs off, and the till never gets the new pack. Removing an evicted pack fails silently. On Linux an evicted pack's disk space stays held until restart. Fix: close and drop the handle for that path before the rename and the eviction (Store → Reader hook), which also clears B1's `Close`. | Open (card) |
| M3 | Medium | `internal/pages/recent_changes.go:322` | Undoing a change whose old value was *unset* writes `""` instead of removing the row. Readers that tell "unset" from "empty" behave differently afterwards. Scenario: a service shop with `customers.cashier_quick_add` unset (means ON, `customers_sale.go:71`) turns it on, then undoes: the row becomes `""`, so cashier quick-add is now OFF. Fix: delete the key in the same transaction when `OldDefault`. | Open (card) |
| M4 | Medium (mixed versions) | `internal/shopoverrides/migrate.go:95` | The main till's boot migration deletes `menu.user_hidden_keys` / `menu.restored_keys`. An additional till still on an older version reads those keys from the admin bundle, so its hidden tiles come back and its restored tiles disappear until it updates. In the other direction, a satellite updated before its main sees no `shop.overrides`. This is harmless if the fleet updates together. Worth a note in the release, or keep the old keys for one release. | Open (note) |
| L1 | Low | `internal/langstats/langstats.go:118-131` | If `Fetch` panics, `RecoverAndLog` catches it after `run`, so `inFlight` stays true and the percentages never refresh until restart. Reset `inFlight` in a defer. | Open |
| L2 | Low | `internal/data/setting_change_log.go:383` | `ChangeLogGroup` reads up to 10 000 rows and filters in Go. A `WHERE group_id = ?` query would use the existing index. | Open |
| L3 | Low | `internal/shoptypedefaults/syncer.go:322` | `toWire` drops `UndoneBy`. `MarkChangeUndone` sets `sent` rows back to `pending`, but the cloud never receives the undo link. | Open |
| L4 | Nit | migrations 151-157 header lines | The headers carry their pre-renumber names (`149_...` to `155_...`). Comment-only, so they can be fixed without a checksum change. | Open |
| L5 | Nit | `internal/refdata/reader.go:35` | `CountryPath` reads `state.json` from disk on every suggestion keystroke. Fine at till scale. | Accepted |
| L6 | Nit | `web/public/app.css` | `.btn.add` and `.chip` are declared twice. | Open |
| A1 | Accepted | `customers_sale.go:166`, `menu_layout_settings_page.go:289,341` | The quick-add switch and tile show/hide save with a hard-coded `allowed` (no step-up PIN). The allowlist grew by 2. This was known and accepted as a follow-up. | Accepted |

## Verified (code read and tests)

- **Address lookup:** the OpenStreetMap client allows https only, refuses redirects, and refuses private/loopback/link-local IPs at dial time on the resolved address. It caps answers at 256 KiB, enforces 1.1 s per host, allows one Photon search in flight, sets a timeout and a User-Agent, and caps its cache at 64 entries. Transport errors are replaced so no URL or postcode reaches an error or log. The cloud client sends the postcode or query in the POST body, sends the token only in a header, never logs the token, and caps the body at 4 MiB. Demo mode is refused. The routes check permissions (`settings` / `data_management`) and same-origin.
- **Reference packs:** each pack is checked for size and SHA-256 against the manifest. Gunzip is capped at 256 MiB and the pack is validated before an atomic rename. Pack ids come only from the till's own list (no path from the manifest). Downloads are capped at 12 per hour, wait for an idle till and back off with jitter. The goroutine is recovered and in the WaitGroup.
- **Setting history:** denied families, personal/contact keys and secret-tier keys are logged with `redacted=1` and no values; values over 256 characters are withheld. Retention is 7 days plus a 20 000-row ceiling, pruned daily (recovered). The upload runs only from a paid shop's main till, sends no redacted values, and names the actor by role only. Undo is main-till only, requires a step-up PIN, re-checks each row against the current value and refuses redacted or denied keys.
- **Migrations:** 151-157 are new and pinned in `shipped_migrations_test.go`; no shipped migration changed. Folds only fill empty fields. Customer erasure deletes visit notes, addresses and sale-address links in one transaction.
- **Replica/satellite:** every customer write, quick-add and undo is refused on a replica; the my. `save_shop_details` directive and the shop-type change from my. are main-till only; `trackedOverrideChanges` does not touch the overrides document on an additional till.
- **Cashier permissions:** sale search needs 2+ characters, returns name and phone tail only, and is capped. Quick-add needs `data_management` or the shop's switch and is rate-limited to 30 per hour per user. Attach and detach go through `BeginBasketEdit` (refused while a tender runs).
- **Guards:** core-neutral, i18n, i18n-meta, data-access, no-showmodal, no-native-confirm, rtl, help-topics, compliance and fixed-dates all pass. Of the 85 guards in ci.yml, the only failures are B1 (deadcode) and environment-only ones (apt-sources needs PyYAML, armv7-seccomp needs qemu, cloud-mirror-link needs PR SHAs, sdk-hostfns reads the stale `../ut-docs`).
- **Tests:** `go build ./...`, `gofmt -l` clean, `golangci-lint run ./internal/...` 0 issues after the fixes. `go test` passes for `./internal/pages/...` (full, before the fixes; the touched subsets were re-run after), `addresslookup`, `refdata`, `shoptypedefaults`, `shopoverrides`, `shopdetails`, `countries`, `langstats`, `lanip`, `db`, `data`, `shoptemplate`, `settings` and `cmd/gen-settings-registry`. `cloudsync` fails only on the vendored-schema test (see below).

## Fixes made by the reviewer (uncommitted)

1. Deleted the committed leftovers `--help` and `data/refdata/{GB.db,base.db,state.json}`; added `data/refdata/` to `.gitignore`.
2. Removed the unused `Syncer.wait` (`internal/refdata/sync.go`).
3. Removed the unused `mu` field and its `sync` import (`internal/shoptypedefaults/syncer.go`), the `customerVisitNoteView` type (`internal/pages/customers_page.go`) and the `lastArgs` test field (`internal/pages/shop_details_address_test.go`).

All are deletions of dead code or files, so no new test is needed; the touched packages' tests and lint were re-run and are green.

## Not verified

- e2e / Playwright (desktop and WebKit phone), docs-shots determinism, and the German locale render audit.
- Android build (geolocation prompt, sideload COARSE permission), the darwin desktop build, and the Windows behaviour in M2 (found by reading the code; not run).
- The real ut-cloud address-lookup, refdata and shop-type-defaults endpoints (fakes only).
- Whether README is stale, and the ut-cloud mirror PR for `shop-type-defaults-matrix.json`.
- On-device UX (touch targets were checked in CSS only: inputs, options and buttons 2.75rem / 44-48px).

## Failures not ours

- `e2e record-dialog-lock-status-reachable-6125` (import card) and the `template-matrix` cafe case also fail on clean `origin/main`. They are not caused by this branch.
- `TestChannelOrderVendoredSchemaIsCurrent` and `TestVendoredSchemaIsCurrent` fail locally only because they compare against the stale sibling `../ut-docs` checkout. The vendored files in this branch equal fresh `origin/main` of ut-docs, so CI (fresh checkout) is unaffected.

## Orchestrator resolution (2026-12-13, after the review)

- B1 fixed: `shoptemplate.Diff`, `shopoverrides.Effective` and `advertisableHost` moved into `_test.go` helpers (their only callers are tests); `shopoverrides.TemplateDefaultKeys` deleted (tests use `shoptemplate.SeedKeys()`); `RefReader.Close/Meta` replaced by `RefReader.Release(path)`, which the pack store calls before replacing or evicting a pack file (also fixes M2, the Windows replace). `Serving/SetServing` moved from `internal/listenport` (restored to main's content) to a new `internal/servingport`, so listenport's mobile-only functions stay out of the deadcode roots. `guard-deadcode-baseline.sh` passes; golangci-lint 0 issues.
- M1 fixed: `address.send_note` now says typed text goes to Universal Till, or to OpenStreetMap if Universal Till cannot answer (`review: legal`); the three package comments say the same.
- M3 (undo of an unset value writes an empty string, so a service shop's quick-add switch can end up off) and M4 (satellite on an older version after the main till's menu-key migration) are NOT fixed: follow-up cards.
- Phone follow-ups: the sale-screen customer button is hidden on phone tiers; the "Updating address data" note has no UI (the footer chip was refused by guard-notification-footer-chips, the polling span broke the Settings specs).
- Failures not ours are listed above; the German locale audit run locally in PR mode shows 3 lagging-key findings that CI defers through the de overlay (unconfirmed until CI).
