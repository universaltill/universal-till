# Review record: Remove payee and Correct name (ut-docs#7306)

Date: 2026-11-28. Reviewer: Fable subagent (independent of the Sonnet Dev), combined Reviewer for universal-till PR #2813 and ut-docs PR #7316.
Scope: ut-docs#7306 plus Fable re-check items R3, R4, R5 (ADR-0063 Amendment 1). Branch `feat/7306-payee-remove-correct` at `d7e43f739`.

## Verdict: APPROVE-WITH-REQUIRED-FIXES (do not merge yet)

Security (same-origin, `user_management`, main-till-only, no name in audit, role guards untouched) and the admin-bundle sync of anonymise/rename are sound. Three fixes are required before merge (F1, F2, F3); F4-F7 before the release tag; F8-F10 and nits become cards. No code was changed by the Reviewer.

## What shipped

Routes `POST /api/reports/tips-payees/{id}/name` and `/remove`; repo `CorrectPayeeName`, `RemovePayee`, `ManagedPayees`, `PayoutWorkers`, `IsRetiredPayee`; "Payout-only workers" card on the tips tab; retired-row rule R4 (`~<id>` rows out of the payout form, kept in the Worker filter and reports); R3 confirm wording; R5 function replacer. ADR-0063 Amendment 1 and `reference/contracts/tips-suggest.md` in ut-docs#7316.

## Required before merge

1. **F1 (high)**: Remove on the main till decides delete-vs-anonymise from its own ledger, but payouts are per till. A till that paid the worker keeps the name; nothing can remove it there (follower 409, main 404). Dialog and ADR ("reaches the other tills with the admin bundle") are false for that case. Architect picks: (a) let a follower Remove bundle-absent payee rows plus prune-retire them, or (b) anonymise in place on main while additional tills exist. Test needed.
2. **F2 (high)**: the payout POST (`reports_page.go:1003`) accepts a retired payee id (probe: 200, second allocation written). **Decision: must be fixed in this PR**: refuse `IsRetiredPayee` with a translated 409 inside the payout transaction (also closes F11); tests for removed and join-kept ids.
3. **F3 (medium-high, legal)**: `reports.tips.payee_remove_confirm_paid` states country periods as law; "Germany 10" is wrong for booking vouchers (section 147(3) AO: 8), "most others 6" is the product default. Remove figures from the dialog, put a corrected table in the help topic, mark the key `review: legal`, fix the ADR DE line. Owner OKs the final wording on the card.

## Required before the release tag

F4 suggestions skip retired payee ids; F5 five missing tests (mutations M5b, M6b, M7 survive; `/name` on a follower; bundle propagation; tighten T15 assertion); F6 empty error alert on network failure (`reports_tab_tips.html:108`); F7 help/ADR sentence fixes (ADR lines 249, 319, 327, help "kept from before").

## Deferred (cards)

F8 `~<id>` label edge cases, F9 "Former worker" stored in the admin's language, F10 `ManagedPayees` N queries and missing `cashier_id` archive index, nits (prefill name field, aria-labels, unrelated fa/tr PNG drift, swallowed read error).

## Findings, ranked (all open: the Reviewer fixes nothing)

### F1. HIGH (erasure, Art. 17; ADR claim false): "Remove payee" on the main till does not erase the name on a till that has payouts for that worker, and nothing can erase it there

- Where: `internal/data/auth_repo.go:1467` (`payeeNamedByLedgerDB` looks at the main till's own ledger only), `internal/data/sync_admin_repo.go:1299-1302` (C1 `skipPrune`), `:2511-2521` (`freeKeptPayeeUsernames` only mangles on a key collision), `internal/pages/tips_payee_manage.go:31-34` (409 on a follower), `internal/pages/reports_page.go:801-803` (card hidden on a follower).
- Cause: `worker_allocations` is per till (ADR Amendment 1, "Per-till ledger"), but Remove decides "delete or anonymise" from the main till's ledger alone.
- Scenario (probe `TestProbe_MainDeletes_FollowerHasPayouts`, run): main till holds payee "Sam Jones" with no payout of its own; an additional till has paid Sam. Admin presses Remove on the main till. The dialog says "No payout names this worker, so the record is deleted" (`en.json:2478`), which is false for the shop. The main till deletes the row. After two bundle pulls the additional till still has `username="payee:sam jones" display="Sam Jones"`, not retired, still a payout target, and `FindPayee` still returns it for reuse.
- The name can then never be removed: the additional till answers 409 and shows no card; the main till answers 404 (row gone).
- Same dead end for a join-kept row (`payee:<name>~<id>`): it exists only on the follower, where both actions are refused. dev.md's "Remove is allowed on a join-kept row" and the `payee_retired_note` text are reachable only after the till stops following a main till.
- ADR text made false by this: "the change reaches the other tills with the admin bundle" (`adr/0063...md:327`).
- Required fix (architect to pick, then state in ADR, dialog and help):
  - (a) Let a follower run Remove (not Correct) on a payee row the main till's bundle does not carry (local-only: join-kept, or deleted on main). That is a local row the main till does not own, so ADR-0115 is not broken. Pair it with retiring every ledger-kept, bundle-absent payee in the prune phase (not only on key collision), so it is also out of the payout list; or
  - (b) on the main till, never delete outright while additional tills exist: anonymise in place so the bundle carries "Former worker" everywhere.
  - Either way the "record is deleted" sentence must not claim more than the main till knows, and a test must cover main-remove with follower payouts.

### F2. HIGH (ledger integrity; ADR "never" claim): payout POST accepts a retired payee id. Decision: MUST be fixed in this PR. See the section below.

### F3. MEDIUM-HIGH (legal wording, merchant-facing): the retention sentence states periods as law, one is wrong, one is not law

- Where: `web/locales/en.json:2479` (`reports.tips.payee_remove_confirm_paid`), `web/i18n-meta/en.meta.json:23` (`review: standard`), `web/help/en/reports.md` (same claim in prose), ADR "How long" paragraph.
- "Germany 10": section 147(3) AO, read today on gesetze-im-internet.de: books and records (Abs. 1 Nr. 1, 4a) ten years, **Buchungsbelege (Nr. 4) eight years**, other documents six. A flat "Germany 10" is not what the statute says for every class; the ADR itself hedges ("shorter periods for some document classes"), the dialog does not.
- "most others 6": this is the product's default policy (ADR: "any other country 6 years"), not a legal fact. Written after "Many countries require", it reads as law for countries nobody checked.
- "UK 3": correct for the tip record (ERA 1996 s.27J, verified by the earlier review); the ADR also names 6 years where the row is part of pay records, which the dialog drops.
- Scenario: a German shop removes a name after 8 years believing 10 was required, or a shop elsewhere relies on "6" as its legal period. We stated a legal duty we cannot support.
- Required fix: take the country figures out of the dialog. Suggested text: "... Your country's law may require you to keep the name with the tip records for several years (in the UK, three years from each payout). Removing it early means this till can no longer show who was paid. The decision is yours; ask your adviser if unsure." Put the per-country table in the help topic with the "guide figures, not legal advice" line, corrected for DE (8 / 10 by document class). Mark the key `review: legal` in `en.meta.json` so translations get the legal pass. Correct the ADR DE line the same way.
- Owner sign-off: this is merchant-facing legal text; the owner OKs the final sentence on the card. AI review, not legal advice.

### F4. MEDIUM (suggestion flow): a plugin suggestion naming a retired payee id renders a "Use" button that cannot work

- Where: `internal/pages/tips_suggest.go:149-153` (`names` is built from all users, retired included).
- Scenario: a tips plugin holds a `user_id` for "Sam" (the contract allows a payee id). The payee is removed. The next suggestion shows "Former worker 1a2b3c, amount, Use". Use sets the select to a value with no option; the form then posts no worker and gets the hardcoded English "cashier_id is required". After F2 is fixed a crafted post is refused too, so this stays a dead button.
- Fix: skip suggestions whose `user_id` is a retired payee (`data.IsRetiredPayee`); add a test.

### F5. MEDIUM (tests): three guarantees have no test (mutations not caught, run by me)

- M5b: allow Correct on a retired row (`auth_repo.go` `if IsRetiredPayee(cur)` switched off): all T13/T14/T15/R4/PayeeManage tests still PASS.
- M6b: show the card on a follower (`reports_page.go:801`, `!tillFollowsMain` removed): PASS.
- M7: yuzde tab lists retired payees again (`reports_page.go:913`): PASS.
- Also untested: 409 for `/name` on a follower (only `/remove` is posted after the setting flips); any bundle propagation of Remove or Correct to a follower (my probes pass, but nothing in the PR pins it).
- Fix: add the five cases. Weak assertion to tighten: `TestT15_CorrectNameHandler` accepts either `"sam jones"` or `"Sam Jones"`; the stored value is known, assert it.

### F6. MEDIUM-LOW (UX, silent failure): a network error on Remove / Correct shows an empty alert

- Where: `web/ui/partials/reports_tab_tips.html:108` (`.catch(function () { fail(''); })`): the error paragraph is un-hidden with no text. The create-payee partial falls back to `data-failed`; this card has no fallback. Add `data-failed="{{ T "reports.tips.payee_manage_failed" }}"` and use it for an empty message and for 5xx.

### F7. LOW (help and ADR accuracy)

- `web/help/en/reports.md:665`: "a payout-only worker it already had can show as 'kept from before'". On a till that follows a main till the card is not rendered, so the note shows nowhere (see F1). Rewrite after F1 is decided.
- ADR `:319` "After the period it asks nothing more" contradicts the new bullet "the retention warning is shown whenever allocations name the payee". Delete the old sentence.
- ADR `:249` "a new payout can never split across two rows": true only once F2 is fixed.
- ADR `:327` "reaches the other tills with the admin bundle": false for the delete case (F1).
- ADR quotes the confirm sentence as "... that payee is used."; `en.json` says "... is used instead of a new one." Nit.

### F8. LOW (key format edge cases, probed)

- `FindPayee("~<id>")` returns a removed row (`payee:~<id>` is a valid key for the label `~<id>`), so Create payee with that label "reuses" an anonymised row as a live target. Needs the full id; a plugin never receives payee ids. Closed by F2's server check; also refuse a payee name whose key starts with `payee:~`.
- `CorrectPayeeName(id, "Ann~<own id>")` succeeds and the live row then reads as retired for ever (no Correct, out of the payout list). Admin-only, self-inflicted. Refuse a new key ending in `~`+id.

### F9. LOW (i18n at rest): "Former worker %s" is stored translated in the acting admin's language

- `tips_payee_manage.go` formats `reports.tips.payee_former_name` with `fmt.Sprintf` and writes it to `display_name`; every till and every later locale sees that language. A translation with a wrong verb prints `%!...`. Acceptable for now; better: store a neutral marker and render the text at display time. Card.

### F10. LOW (performance): `ManagedPayees` runs one two-count query per payee on every tips tab render for an admin; `worker_allocations_archive` has no index on `cashier_id` (full scan per payee). One grouped query would do. Card.

### F11. LOW (race): the payout handler checks the user outside its transaction and `worker_allocations.cashier_id` has no foreign key; a Remove that deletes between check and insert leaves a payout naming no user. Two operators, millisecond window. Fixed by doing the F2 check inside the payout transaction.

### Nits

- Correct name field shows the current name as a placeholder, so the admin retypes the whole name; prefill `value`. Every row's field has the same `aria-label` ("New name") with no worker name.
- An anonymised row reaches tills that never paid it and sits in their Worker filter as "Former worker ...".
- `managedPayees, _ =` drops a read error: the card silently disappears.
- docs-shots commit changed `fa/multitill.png` and `tr/multitill.png`, unrelated to this feature (render drift). No screenshot of the new card in the help topic.
- Review record on the branch is still the stub, no `Pre-flight:` line (the orchestrator's Reviewer step owns it).

---

## Decision: payout POST and a retired payee id

**Must be fixed, in this PR.** Evidence:

- Handler: `POST /api/reports/worker-allocations`, `internal/pages/reports_page.go:981`. The only check on the worker is `authRepo.GetUser(ctx, cashierID)` found (`:1003`). A retired row is found.
- Probe `TestProbe_PayoutPostToRetiredPayee` (run): after Remove (anonymise), a post with that id answers **200** and the allocations naming it go from 1 to 2. A post naming a deleted payee answers 400.
- Stale form, no crafting needed: a manager has the tips tab open on one device; an admin removes the worker on another; the manager presses Record. The payout is written against "Former worker 1a2b3c". That row is a tip record that cannot say who was paid, which is the record ERA 1996 s.27J requires, and the name is by design not recoverable (not in the audit log either).
- Join-kept row: a stale or crafted post splits payouts across two rows with one name, the exact outcome R4 exists to stop.
- The ADR now says a new payout "can never split" and a retired row "is not a payout target". The first review treated a false "never" as a merge condition; the same standard applies.
- It is not a privilege problem (the caller already holds `worker_allocation`), it is ledger integrity, and the fix is small: in the handler, load the user inside the transaction and refuse `data.IsRetiredPayee(u)` with 409 and a translated sentence (new key, for example `reports.tips.error.worker_retired`: "This worker was removed. Reload the page and pick the worker again."). Test: post with a removed id and with a join-kept id, expect 409 and no new row.

---


## What I checked and found sound

- Security: both routes check same-origin first, then `user_management`, then main-till-only (409); mutations M2a/M2b/M2c each fail `TestPayeeManage_PermissionOriginMainTillOnly`. A non-payee id is 404 and untouched (M8 fails the test). Role guards (`SetUserRole`, `HasPermission`, login candidates, session lookup) are not in the diff. Cloud directives: `save_user`, `set_user_pin`, `deactivate_user` on a payee still refused (`TestFableT7_*` pass); an anonymised row keeps role `payee`, so the same guards cover it.
- Audit: empty payload for corrected / anonymised / deleted, same transaction; M1 and M1b (name put into the payload) fail T13, T14, T15. A failed audit rolls the correction back (asserted in T15).
- Sync, probed: anonymise then recreate the same name, follower holding payouts, both id orders: apply succeeds twice, old row `payee:~<id>` "Former worker", new row live. Name swap by two corrections, both id orders: applies cleanly. A removed row on a standalone till that then joins a main till: key stays `payee:~<id>`, no double mangle, not listed for management. No resurrection path found: followers have no write path for payees.
- i18n: 16 new keys plus the changed `payee_confirm`, English and `en.meta.json` only (dev.md says 17); `guard-i18n.sh`, `guard-i18n-meta.sh` pass; no hardcoded user-facing string in the new code (the pre-existing payout handler still has English `http.Error` texts).
- UX: `UT.confirm` with a named verb for both actions (`TestUTConfirm_EveryCallerNamesItsVerb` passes), no native confirm, no modal, no left/right CSS; names inserted with function replacers and `textContent`.
- Repository pattern: SQL only in `internal/data` (`guard-data-access.sh` passes). No file writes, so the `MkdirAll` / `paths.Data` checks do not apply. No money arithmetic added.
- Test data: Sam Jones, Ann Lee, Paid Pat, Unpaid Una, Mistaken Mo, Boss: generic. No secrets.

## Commands and results

- `go build ./...`: ok. `go vet ./internal/pages ./internal/data`: clean. `gofmt -l internal/pages internal/data`: empty.
- `go test -count=1 ./internal/data -run 'TestT13_|TestT14_|TestT15_|TestR4_|Payee'`: ok.
- `go test -count=1 ./internal/pages -run 'TestT13_|TestT14_|TestT15_|TestPayeeManage_|TestR3_|TestR5_|TestFableT7|TestFableC5|TestUTConfirm|TestHxConfirm'`: all PASS.
- Guards run, all rc=0: `guard-i18n`, `guard-i18n-meta`, `guard-data-access`, `guard-no-native-confirm`, `guard-rtl-logical-css`, `guard-help-topics`, `guard-compliance-claims`, `guard-fixed-dates`.
- Mutations (`scratch/mutate.py`, overlay, tests untouched): 11 of 14 caught (M1, M1b, M2a, M2b, M2c, M3, M4, M4b, M5, M6a, M8); not caught: M5b, M6b, M7 (F5).
- Probes (`scratch/probe_data_test.go`, `scratch/probe_pages_test.go`): results quoted in F1, F2, F8 and the sync paragraph.
- Section 147 AO read from gesetze-im-internet.de today (F3).
- Not run: full `go test` suite (Tester's job), browser drive of the card and dialogs (R6 still open), `golangci-lint`, docs-shots determinism.

## Required before merge

1. F1: erasure reaches, or can be done on, a till that paid the worker; dialog, help and ADR say what really happens; test.
2. F2: payout POST refuses a retired payee (409, translated), inside the transaction; test.
3. F3: retention sentence reworded, `review: legal`, ADR DE line corrected; owner OK on the card for the final text.

## Required before the release tag

4. F4 (suggestions skip retired ids), F5 (five missing tests), F6 (empty error), F7 (help and ADR sentences).

## Cards

F8, F9, F10, nits. F11 closes with F2.

Pre-flight: walked PREFLIGHT.md for this review scope; the review itself is read-only. Open items above block merge. Full-suite run, browser drive (R6) and docs-shots determinism remain with the Tester/owner.

## Fix round (Dev, Sonnet 5.5; the verdict text above is unchanged)

ADR/contract changes are in ut-docs#7316 (commit `ef98a632`). Code:

- **F1 (option a):** `retireKeptPayees` (`sync_admin_repo.go`) replaces `freeKeptPayeeUsernames`: every payee row a payout names that the bundle does not carry is retired (`~<id>`), with or without a key collision. A follower may Remove, never Correct, a retired row (`payeeManageFollowerRefusal`); a row the bundle carries stays 409. The tips-tab card on a follower lists retired rows only. Dialog text no longer says "the record is deleted" without saying it is this till; retired-row note and 409 text reworded. Tests: `TestF1_MainRemovesFollowerHasPayouts_FollowerRetiresAndRemoves` (data, end to end through two bundle pulls), `TestF1_FollowerRemovesRetiredRowOnlyAndCardListsOnlyThose` (handler).
- **F2 / F11:** the payout POST loads the user inside its transaction and answers 409 `reports.tips.error.worker_retired` for a retired id. `TestF2_PayoutRefusesRetiredPayee` (removed id, join-kept id, no new row; live payee still 200).
- **F3:** country figures removed from the dialog (Reviewer's suggested text, UK 3 years kept); guide table with the "guide figures, not legal advice" line in the help topic (DE 8 / 10 by class); `payee_remove_confirm_paid` is `review: legal`; ADR DE line corrected. The owner OKs the final sentence on the card: not approved yet. `TestF3_ConfirmDialogHasNoCountryFigures`.
- **F4:** suggestions skip retired payee ids. `TestF4_SuggestionNamingRetiredPayeeIsDropped`.
- **F5:** added M5b (`TestM5b_...`), M6b + `/name` on a follower (inside the F1 handler test), M7 (`TestM7_YuzdeTabLeavesRetiredPayeeOut`), bundle propagation (`TestF5_BundlePropagatesRemoveAndCorrect`); T15 now asserts the exact stored value `sam jones`.
- **F6:** the card has `data-failed` and uses it on a network error and on 5xx/empty bodies. `TestF6_CardHasDataFailedFallback`.
- **F7:** ADR lines 249/319/327 and the quote mismatch fixed; help "kept from before" sentence rewritten.
- **F8:** a payee name starting with `~` is refused (create, find, correct); a correction whose key ends in `~`+own id is refused. `TestF8_RetiredShapedNamesRefused`.
- Not done (cards): F9, F10, nits.

## Fix round 2 (Dev, Sonnet 5.5; after the Tester run; verdict text unchanged)

- **ut-docs#7318:** `POST /api/reports/tips-payees/{id}/name` and `/remove` added to `demoDeniedRoutes` (identity writes; a demo visitor never edits or deletes users). `TestDemoRouteClassification` green.
- **ut-docs#7317:** the "Payout-only workers" card is a wrapping list (`.payee-manage-*` in `app.css`), not a table: no sideways scroll at 390px, Remove/Correct buttons keep `.btn`'s 3rem height, stacked at <=480px. New spec `e2e/tests/payee-manage-card-phone-7317.spec.ts` (390x844: scrollWidth == clientWidth, buttons >= 44px and inside the viewport, a real pointer click opens the confirm). `TestPayeeManage_CardLayoutNotATable` pins the template.
- **ut-docs#7314 / #7315 (new card only):** Correct name's confirm is `tone: 'neutral'` (only Remove payee stays danger); the refusal text uses `field-error-msg` (+ a start border), no global `.error` change. The older Create payee UI is untouched, so both cards stay open.
- **Tester gaps:** `TestR5_CardTemplateUsesFunctionReplacer` (card template, name with `$&`); T13 data test asserts the Remove audit is exactly `tips_payee_deleted|{}` with no former name; `TestR4_YuzdeTabFormFiltersRetiredPayees` pins the yuzde tab filter wiring.

## Re-check (second pass, Fable, read-only)

Scope: universal-till#2813 `058e2ac6d`, `51dc13e03`, `a13b794b3`; ut-docs#7316 `ef98a632`. Full report: `temp/payee-6306/recheck.md`. No product code changed by the Reviewer. AI review, not legal advice.

**Verdict: APPROVE-WITH-CONDITIONS.** F1, F2, F3 (code), F4, F6, F7, F8, F11 are really fixed; 7 of 8 overlay mutations are caught (the eighth is an equivalent mutant). The payout refusal runs inside the payout transaction (`_txlock=immediate` closes the race).

Conditions:
1. Before merge: the owner OKs the final dialog sentence (`reports.tips.payee_remove_confirm_paid`), seeing N2 and N3.
2. Before the release tag (or a card with a decision): N1.
3. Cards for N4, N5 and the nits.

New findings, ranked:
- **N1 (medium-low):** a follower can Remove a retired row that the main till's bundle still carries (main was once a follower, or was promoted); the next pull writes the name back. The ADR sentence "a follower refuses Remove on a row the bundle carries" is false.
- **N2 (legal):** ERA 1996 s.27J extends to England, Wales and Scotland, so "in the UK" overstates; the three years run from when the tip was paid, not from the payout (the current wording errs on the safe side).
- **N3 (legal, not verified):** Turkiye "5 years (VUK md. 253)" in the help table may understate; no Turkish statute was read.
- **N4 (low):** `retireKeptPayees` also retires unpaid id-collision rows; its SQL LIKE treats `_`/`%` in an id as wildcards (not reachable with UUID ids).
- **N5 (low):** a till that joins a main till has every paid payee retired at the first pull; the help topic should say to create the worker on the main till.

Primary sources read today: section 147 AO (Buchungsbelege 8, books 10, other 6; the help table matches) and ERA 1996 s.27J(1)(b). Not verified: the UK six-year pay-records figure, Turkey, the six-year product default, which AO class a tip payout falls into.

Pre-flight: re-check is read-only; the Tester's full gate at `a13b794b3` stands.

## Fix round 3 (Dev, Sonnet 5.5; after the Fable re-check; verdict text unchanged)

ADR/contract changes are in ut-docs#7316 (fix round 3 commit). Code:

- **N1:** bundle membership is recorded at apply time. New migration `135_payee_kept_local.sql` (checksum pinned in `shipped_migrations_test.go`): table `payee_kept_local(user_id PRIMARY KEY)`, local and never synced (a column on `users` would travel in the bundle). `retireKeptPayees` marks every payee row the bundle lacks (retiring it first if it is not yet retired, which also heals rows retired by the previous build) and clears the mark for ids the bundle carries. `AuthRepo.PayeeKeptLocal` gates a follower's Remove (`payeeManageFollowerRefusal`) and the follower card (`ManagedPayee.KeptLocal`); Remove that deletes the row drops the mark. Tests: `TestN1_BundleCarriedRetiredRowIsNotKeptLocal` (Fable P1 and P1b, paid and unpaid follower), `TestN1_KeptLocalMarkSetClearedAndDropped`, handler case in `TestF1_FollowerRemovesRetiredRowOnlyAndCardListsOnlyThose` (carried retired row: not listed, remove 409). Mutation (retired-ness alone allows Remove) fails `TestN1_`.
- **N2/N3 (wording):** "Great Britain (England, Wales, Scotland), three years, counted from when the tip was paid" in the dialog, help and ADR; the Turkiye 5-year and "UK 6 years pay records" figures are gone, replaced by "ask your adviser". No new legal fact added. The dialog sentence is still **not approved**: the owner OKs it on the card.
- **N4:** comment and ADR now say what is retired (every bundle-absent payee row the prune left: ledger-named rows, plus an unpaid local payee only for a crafted bundle). The id match is exact in Go (`stripRetireMangle`), no `LIKE`; `TestN4_RetireSuffixMatchIsExact` (id `a_c`).
- **N5 / nits:** help says to create the worker on the main till after a join; `payee_retired_note` and its meta description reworded; unbalanced `)` in `tips-suggest.md` fixed; the redundant pre-transaction `GetUser` in the payout handler is removed (the in-transaction check answers 400 for an unknown id and 409 for a retired one).
- Not done: F9, F10, the ar/de/fa/tr help sections (Weblate). Gate: targeted tests, gofmt, go vet, guards (see dev.md); no full `go test`.
