# Review — add and edit a customer on the till's Customers page (ut-docs#8120, slice 1)

- **Date:** 2026-12-12
- **Branch:** `feat/8120-customer-add-edit` (2 Dev commits + this review's fixes)
- **Docs:** ut-docs#8120 (BA/Architect/UX notes on the card); `docs/data-model.md` (migration 149); help topic `web/help/en/customers.md`
- **Built by:** Sonnet (Dev, incl. the B1 fix round). BA, Architect, UX, Tester and Legal by Opus 5.5.
- **Reviewed by:** Opus 5.5, one round, unattended cloud lane. The reviewer model differs from the author's.
- **Tested by:** Opus 5.5 (separate agent): B1 found and fixed, then PASS.
- **Legal:** ut-docs legal-reviews/2026-12-12-customer-marketing-consent-8120.md, plus an independent cross-check (agree with edits, all applied: "Recorded on %s" / "Yes, recorded %s", withdrawal "however they ask", no "proof"/"lawful" wording). **The consent wording awaits the owner's OK on the card (ut-docs#8120)**; this review is not that sign-off.

Pre-flight: help topic `web/help/en/customers.md` updated (English only; claims `/customers/new` and `/customers/{id}/edit`); docs-shots → `make docs-shots` re-run by the reviewer (see Gates); `en.json` keys → `en.meta.json` (27 new keys, 2 removed from both files; legal keys `review: legal`); `reference/` → `docs/data-model.md` updated (migration 149); README updated; ADR n/a (ADR-0168: main till is the store of customer records; no course change); migration 149 + checksum pinned; cloud mirror n/a (no file in `cloud-mirror-files.txt` touched); settings registry n/a; follow-ups → listed under Deferred.

## What shipped

- `GET /customers/new`, `GET /customers/{id}/edit`: full-page forms (no dialog, no `showModal`, no autofocus). `POST /ui/customers` and `POST /ui/customers/{id}`: same-origin check, `data_management` gate (GET and POST), 409 on an additional till (row is primary-wins), denied in demo mode; success is a 303 to the customer's page.
- `internal/data/customer_edit_repo.go`: `CreateCustomer` / `UpdateCustomer` validate, write and audit in one transaction; audit payload carries field names only. Update writes only changed columns (recomputes `phone_e164` with the phone); no change writes nothing. Notes, loyalty number and sample flag are never touched. Erased shell or missing id → 404.
- Marketing consent: new column `customers.marketing_consent_at` (migration 149, NULL = none). Unticked by default; ticking stores now (UTC), re-saving a ticked box keeps the stored date, unticking clears it. Added to the admin-sync scrub-on-retire list, so an erased customer's replica shell loses it; on the primary the erase deletes the row.
- Field rules moved to `data.InvalidCustomerFields`, used by both the form and the catalogue import (one rule set; import behaviour unchanged, `TestInvalidCustomerFields_MatchesImportRules`).
- Duplicate warning (email, phone key, name+postcode — the import's match order), up to 3 links, "Save anyway" second; Enter re-checks. On edit only a field whose folded value changed is matched (B1).

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| B1 | Major (Tester) | Editing a customer who shares an email/phone/name+postcode with another re-warned on every save. | **Fixed by Dev** before review. Reviewer re-verified: with the changed-field check reverted, `TestCustomerEdit_SharedUnchangedEmailDoesNotWarn` (pages, 200 dup page instead of 303) and `TestFindCustomerDuplicates_EditMatchesOnlyChangedFields` (data) fail; restored, both pass. |
| R1 | Medium | `make docs-shots` not run: the topic hash for `customers` and the surface hashes of `customers.html`, `customer_detail.html`, `customer_form.html`, `customers_page.go` are stale, and `customers.png` shows the page head that now carries **Add customer**. `run-docs-shots-guard.sh` only warns on a PR but fails main's push run right after merge. | **Fixed by the reviewer:** `make docs-shots` re-run; manifest/PNG result recorded under Gates. |
| R2 | Low | Detail page at 360px scrolled sideways by 32px with a long email (Tester O1): the email `<dd>` had no wrapping. Hand-typed emails make it common now. | **Fixed:** `overflow-wrap:anywhere; min-inline-size:0` on that `<dd>`. |
| R3 | Low | The `placeholders` meaning of `customers.form.consent_since` / `customers.field.marketing_yes` said "the date the customer agreed", contradicting the legal cross-check edit 1 and the key descriptions (the date staff ticked it). | **Fixed:** "the date staff recorded the customer's marketing yes" (new keys, so no new key needed). |
| R4 | Nit | The address/postcode error texts name only length; a stray control character also triggers them. | **Accepted:** cannot be typed on the OSK; the import shares the rule. |
| R6 | Nit | On the empty list the head and the empty card both show **Add customer**. | **Accepted:** UX asked for Add in the head and in the empty/no-match states. |
| R5 | Nit | `hasControlChar` (data) and `hasControl` (customerimport) are identical copies. | **Accepted:** customerimport still needs it for `external_id`/source; harmless. |

Checked and fine: transaction + audit in one tx; consent keep/clear; dup check excludes self and erased shells; `name <> ''` on every read/update; same-origin before any write; cashier 403 on all four routes (sale-only table); demo denies both POSTs, allows the GETs; replica GET shows a banner and no form, POST 409 with no audit row; no value in an error text, audit payload or log (`TestCustomerForms_NoPIIInAuditOrLogs`); html/template escaping on all echoed values; invalid UTF-8 never echoed; `Cache-Control: no-store`; logical CSS only; no `confirm`/`showModal`; route `/customers/new` is more specific than `/customers/{id}` in the mux; migration 149 is new on `origin/main` (148 is the latest) and its checksum is pinned. ADR-0168 D5: a manual add does not consult the erasure suppression list (the person is present) — a design decision on the card, not a defect.

## Tester results (summary)

All ACs PASS after the B1 fix. Driven run on a throwaway till (offline, no cloud) at 1024×600 and 360 in en/de/fa (RTL), screenshots looked at; **touch and the on-screen keyboard were emulated** (Playwright touch + the till's OSK; `inputmode=none` on all fields, phone numpad with `+`, '@' on the `?123` layer — O4), not tried on real till hardware. Status bar shown and no open dialog on every form page. New e2e spec `e2e/tests/customers-add-edit-8120.spec.ts` passes. Targeted `-race` on `internal/data` passed; `internal/db` under `-race` timed out in this sandbox (it passes without `-race`). Replica, demo and cashier pages were covered by Go tests, not driven. Observations O2 (error placement) fixed by Dev; O3 (no `scroll-padding` for the sticky status bar) is shell-wide and pre-existing.

## Gates (reviewer, after fixes)

- `gofmt -l .` clean; `go build ./...` OK; `go vet ./internal/...` OK; `golangci-lint run ./...` 0 issues.
- `go test -timeout 20m ./internal/data/ ./internal/customerimport/... ./internal/db/`: ok (data 76 s, customerimport 1 s, db 258 s). `go test ./internal/pages/ -run 'Customer|Demo|Cashier|SaleOnly|Help|I18n|Locale'`: ok, re-run after the review fixes.
- `make docs-shots`: 268 passed. Committed: `en/fa/ar/tr customers.png` (the page head now shows **Add customer**; the shot is the empty state, so the button shows twice there, which UX asked for) and `web/help/img/manifest.json` (customers topic hash + 5 surface entries). `alerts.png` (ar/fa/tr) also moved locally: environment noise, not committed. `run-docs-shots-guard.sh` then passes.
- 83 plain-script guards from `ci.yml`'s `build` job run locally: all pass except `guard-shellcheck-version.sh` (no `shellcheck` in this sandbox, so shellcheck was not run; no `.sh` changed in this diff). `run-docs-shots-guard.sh` failed before the R1 re-run and passes after it; `guard-i18n.sh`/`guard-i18n-meta.sh` re-run after R3. `guard-private-repo-links.mjs` passes.

## Deferred

- Owner OK on the consent wording (ut-docs#8120), and legal Q1/Q2 (DE double opt-in for email before a DE launch) — on the card.
- O3 shell-wide `scroll-padding-block-end` for the sticky status bar — epic checklist line on ut-docs#8120.
- O4 email field could open the OSK on a layer with '@' — epic checklist line on ut-docs#8120.

## Verdict

Approve. The review fixes (R1–R3) are uncommitted in the working tree; commit them with this record.
