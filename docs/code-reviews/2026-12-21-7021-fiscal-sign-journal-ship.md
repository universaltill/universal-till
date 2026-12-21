# Review: shipping the fiscal sign journal onto main (ut-docs#7021), 2026-12-21

Source: the local `ar-pay/integ` batch (18 commits). Only the #7021 work was still missing on
main; the other cards' guards landed separately (#7039 PR #2792, #7045 PR #2817, #7056 PR #2825,
#7104 PR #2768; all cards closed). Proof per commit: matching subjects and tests on main
(`ef039341a`, `db84f6d1c`, `659e9ad1c`, `TestLegReconcile_KeyHeldDuringDecision_7039`), and
`internal/pages/fiscal_sign_journal.go` absent on main. Brought in: `git merge --no-ff 7c015a2c4`
(the two #7021 commits 7959e2eb6 + 7c015a2c4, a clean branch on an older main), then the #7021
half of 172ec122f / e03aab6ea as a diff (those commits also carry #7104 wording and other cards'
records already on main). Not brought in, cards closed with their own implementation: the #7045
app.js refusal-alert suppression (0ccb1e3f5) and a #7104 interplay test (0d30845bc).

Migration renumbered 136 -> 163 (main uses up to 162), pinned, listed in the reimport manifest as
immutable fiscal evidence (rows are copied as they are during a repair; the journal is evidence
like the other fiscal journals). Earlier record: `2026-11-29-7021-fiscal-sign-journal.md`.

## Independent review (Fable, 2026-12-21)
| # | Finding | Outcome |
|---|---|---|
| 1-3 | Tests still read migration 136; immutable count 43; round trip CHECK | Fixed |
| 4 | Refund "already recorded" branch after the ask left the row asked | Fixed + test `TestRefund_BackstopAttemptCommitted_KeepsSignedNoSale` |
| 5 | Immutable class for a table whose rows change | Kept: repair copies the rows as they are; fiscal journals are evidence (rule 2) |
| 6 | Provider refund asked without a row lost the answer | Fixed: MarkSignedNoSale inserts; test `TestFiscalSignJournal_MarkSignedNoSaleWithoutAskedRowInserts` |
| 7 | Handled rows pruned after 90 days; till-local only | Fixed: never pruned; cloud copy filed as ut-docs#8609 |
| 8 | List capped at 100 | Documented in data-model.md |
| 9 | Texts said "signed" for may-have-signed rows; help wrong for a paid card refund | Fixed |
| 10, 11 | Audit after mark; no-op money round trip | Left: same as the payment-attention precedent; boundary conversion rule |
| 12-16 | Contract / ADR text | Fixed in ut-docs |

## Tests (red then green)
- Implementation files removed (repo, journal, reconcile, attention): `go test ./internal/data
  ./internal/pages -run "FiscalSign|SignedNoSale"` fails to build (undefined FiscalSignEntry,
  NewFiscalSignJournalRepo, ...). Restored: green.
- N1 (cannot-sign closes the asked row): with the 7c015a2c4 version of fiscal_sign_journal.go,
  `TestRecordFiscalSignedNoSale_CannotSignClosesAskedRow` FAILS; with the fix it passes.
- Review fixes 4 and 6: with the pre-fix refund_page.go and repo, the two new tests FAIL; with the
  fix they pass.
- Full local gate before push (gofmt, build, go test ./..., golangci-lint, shellcheck, CI guards).

Not dark: it is a fiscal safety journal with no new merchant choice; Germany stays non-go-live,
and what a merchant does with a signed-no-sale transaction is on the D5 tax-adviser agenda.
