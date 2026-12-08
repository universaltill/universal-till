# Review: journal the live reversal of a leg whose captured write failed (ut-docs#7698)

**Card:** ut-docs#7698. A card or tap leg that was approved but whose
best-effort `captured` journal write failed stayed `asked` (or `unknown` for a
re-asked tap leg whose re-ask write failed too). When the tender then failed
and the leg was reversed live, `journalReversal` silently dropped the refused
`asked|unknown -> reversing` move, so boot later listed the reversed leg as
"charged, no sale" (tap, ut-docs#7391) or "money may never have moved" (card).

**Author:** Sonnet (dev). **Reviewer:** Opus (independent; did not write the code).

**What shipped (branch `fix/7698-tap-reversal-journal`, commit b15285a2c):**
- `internal/data/payment_leg_journal_repo.go`: `AppendReversing` reads the
  leg's newest row inside one transaction (BEGIN IMMEDIATE via the DSN) and
  writes, all or none: `captured|reverse_failed -> reversing`; `reversing` a
  no-op; `asked -> captured -> reversing`; `unknown -> asked (ask+1) ->
  captured -> reversing`. A refund key in `asked|unknown`, or any other state,
  writes nothing and returns `ErrLegJournalTransition` with the state found.
  Every step goes through `appendTx`, so the 9.2 move table and reason pins
  are re-checked; no new move.
- `internal/pages/payment_leg_journal.go`: `journalReversal` uses
  `AppendReversing` for `reversing` and logs every outcome other than success
  (Warn for a refused state or a failed write, Info for a catch-up); the
  `reversed`/`reverse_failed` outcome stays a plain `Append` and its failure
  is now logged too (previously a transition refusal was dropped).
- Tests: 6 repo tests, 8 pages tests incl. a real tender whose captured
  write is aborted by a test trigger and then refused by fiscal cannot-sign.
- `docs/data-model.md`: one line.

**Checks done by the reviewer:**
- Transaction atomicity / state read inside tx: `latestLeg(ctx, tx, ...)` and
  every insert share one tx; rollback on any step error (deferred Rollback).
  Tester's non-atomic mutant made `TestAppendReversing_AllOrNothing_7698` fail.
- Ask counter: the catch-up `asked` row is cloned from the `unknown` row;
  `appendTx` sets `ask = cur.Ask + 1`, and the following rows keep it
  (asserted 2,2,2 in `TestAppendReversing_UnknownLegReAskedThenCaptured_7698`).
  The `asked` insert also runs the retention sweep inside the tx, as every
  `AskLeg` does; it touches only terminal chains past 90 days. Harmless.
- Refund keys: never caught up (`refund:` prefix refused before any write);
  a captured refund leg keeps the existing `captured -> reversing` move.
- Re-reverse / double refund: the caught-up `captured` row is never the
  newest row after commit (it is always followed by `reversing` in the same
  tx), so boot's `reconcileCaptured` cannot pick it up and re-send. If the
  outcome write later fails the leg is left `reversing`, which boot never
  re-sends (ADR-0136 9.5). No send is added or repeated; the live send keeps
  key `refund:reversal:<id>:1`.
- Reversal send failing: `reverse_failed(reversal_failed)` follows the
  caught-up `reversing`; the leg is listed as a failed reversal, not charged,
  no sale (`TestReversal_AskedCardLegSendFailsListedAsReverseFailed_7698`).
- Logging: transaction refs go through `maskedLegRef`; no PAN/track/CVV
  exists in the leg; reader ref is not logged. The authorize request id is
  an internal key, as already logged by existing lines.
- `cloud-mirror-files.txt`: neither changed file is on it.

**Findings:**
1. Nit (accepted): `AppendReversing` stamps every row with the call time and
   ignores `e.At`, unlike `Append`; documented in its comment and no caller
   sets `At`. No change.
2. Nit (accepted): `docs/data-model.md` line says "any other state gets no
   row"; read in context (a leg whose captured write failed) it is right, and
   `captured`/`reverse_failed` keep their documented move. No change.
3. Test gaps (accepted, from tester, not blocking): AC2 does not assert the
   Retry button, AC4 has no boot assertion, AC5 concurrency holds by
   construction (BEGIN IMMEDIATE) rather than by a race test.
4. Pre-existing, out of scope: a DATA RACE between `audit_page_test.go:89`
   writing `time.Local` and the WASM idle-sweep goroutine, seen by the tester
   under `-race`; unrelated to this change. Worth its own Backlog card.

No correctness defect found; no code changed by the reviewer.

**Pre-flight:** help topic -> n/a (no UI, no copy change; the
`pay.attention.explain.approved_no_sale` text is still right for genuine late
approvals); `en.json` key -> n/a (none); reference -> updated
(`docs/data-model.md`); ADR -> updated (ADR-0136 9.3/9.5 clarification,
ut-docs branch `docs/7698-adr-0136-reversal-catchup`, reviewed in ut-docs
code-reviews 2026-12-08-7698-adr-0136-reversal-catchup); README -> n/a;
mirrors -> n/a (no file on `cloud-mirror-files.txt`); follow-ups -> the
pre-existing `time.Local` test race (finding 4). Gates (tester.md): gofmt
clean, go vet ok, golangci-lint data+pages 0 issues, `go test ./internal/...`
118 ok (pages/plugins only hit the default 10m timeout under whole-tree load;
pages solo `-timeout 30m` ok), targeted `-race` data and pages ok, 73 ci.yml
build-job guards pass. Reviewer reruns: gofmt -l clean, go vet data+pages ok,
`go test ./internal/data/ -run 'Leg|Reversing|7698'` ok,
`go test ./internal/pages/ -run 7698 -v` 8/8 PASS.

**Verdict:** APPROVE.
