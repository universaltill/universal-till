# Review: order number shown as stored on every surface (ut-docs#8190)

- **Card:** ut-docs#8190 (epic ut-docs#8186), ADR-0259 decision 6 (Accepted 2026-12-14).
- **Branch:** `test/8190-order-no-display`. Built by Sonnet 5.5, reviewed by Opus 5.5 in a separate context.
- **Pipeline:** BA, then Architect (Opus brief), Dev, Tester (independent), Reviewer. UX was skipped because no screen, template, CSS or print layout changes.

## What shipped

Tests only. The BA checked every surface ADR-0259 d6 names and found none broken: each one reads `display_no` as an opaque string and the lists sort by `created_at`. This slice pins that behaviour so a later change can't parse, cast, trim or number-sort a letter-form order number.

- `internal/print/order_no_8190_test.go` covers three cases (`12`, `B12`, `AA99`):
  - ESC/POS receipt: the exact bold and double-size bytes around the number, plus a byte-for-byte equality check against the `12` stream.
  - Text receipt: the line under the label.
  - Kitchen ticket: the double-size row.
- `internal/pages/order_no_display_8190_test.go`:
  - `/ui/orders` board: rows are seeded out of insertion order and must come back newest first as `13, B12, 12`. The `/orders` display mode is checked too.
  - Kitchen display: the same order check.
  - Replica board: it must keep the primary's order and the number text.
  - Receipt partial: `12`, `B12` and `AA99`.
  - Till tracking page.
  - `buildReceiptDoc` and `buildKitchenTicket`, which must carry `B12` to the printer.

There is no production code change, no new en.json key and no migration.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| F1 | high | The board and kitchen display order tests passed when the query was mutated to `ORDER BY rowid DESC`, because seeds went in oldest first. | Fixed: seeds are inserted out of time order. Re-verified by the orchestrator: the `rowid DESC` mutant now fails, and restoring the query makes it pass. |
| F2 | medium | The replica test couldn't tell "passes the primary's order through" from "re-sorts by time". | Fixed: the primary now answers oldest first, and the test expects that order. |
| F3 | low | The 58mm width test only checked constants, so it could never fail. | Fixed: the test is deleted. The framing checks already fail if the number is clipped. |
| F4 | low | The `/orders` display-mode check only asserts the `data-display-board` attribute, because the board loads the same `/ui/orders` partial, which is already covered. | Accepted. |
| F5 | nit | The text receipt test panicked when the label was on the last line. | Fixed: it now fails cleanly. |
| F6 | nit | The receipt partial test left out the plain `12`. | Fixed. |

## Verification

- **Dev:** 5 production mutations, each caught by a test, all reverted.
  - Strip the letter in the ESC/POS render.
  - Sort the orders board by `CAST(display_no AS INTEGER)`.
  - The same cast on the kitchen display query.
  - Strip the letter on the replica path.
  - Strip the letter in `print_api.go`.
- **Tester:** 3 more mutations, all caught.
  - The board returns `receipt_no`.
  - The text receipt lowercases the number.
  - `slice .DisplayNo 1` in the tracking and receipt templates.
- **Tester gate:**
  - gofmt, build, vet and golangci-lint: clean, 0 issues.
  - `go test ./...`: 165 packages ok. `internal/pages` needs more than the default 10-minute timeout in the cloud container (668 s).
  - 9 guards ok, including fixed-dates, data-access, i18n, core-neutral and kiosk-engine.
- No browser run: no template, CSS, JS or handler changed, so there is no new surface to look at.
- **Reviewer:** TDD claim re-verified.
  - Board sort by `display_no`: the test fails.
  - Letter strip in `print/kitchen.go`: the test fails.
  - Both pass again after revert.

Pre-flight: `web/help/` n/a (no behaviour change; the stale `order-status.md:39` "digits only, never a prefix" sentence and the `settings.order_no.help` English value were handed to the docs card ut-docs#8192, comment posted); en.json/en.meta.json n/a (no key); docs-shots n/a (no rendered change); `reference/` n/a; README n/a; follow-ups: none new (cloud tracking page showing `receipt_no` is already a line on epic ut-docs#8186).

**Verdict:** approve. The fixes are applied and the targeted tests pass after them.
