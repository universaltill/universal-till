# Architect: ut-docs#8210, offline letter for an unnumbered additional till (ADR-0259 D4)

Placement: core `universal-till` only (sync / order numbers, ADR-0259; no plugin seam). No ADR:
ADR-0259 D4 decides it; the grant reuses the ADR-0166 §A rule. No migration, no en.json key, no UI.

## Decisions
- D1 Who gets a grant: a caller whose `tills.receipt_prefix` (main's row) has `tillNoOf(p) < 2`
  (`M<8hex>-`, cloud letter, `R<4hex>-`, `""`, `1-`). Uniform, as BA R2 recommends: till 1 / "A" stays
  the main till's. A caller with n>=2 never gets a grant and nothing is written (R1).
- D2 When: lazily, on a 200 of `POST /api/sync/order-no` (the only way a till ever reaches
  OrderNoOffline, see D5). No latch hook (drop BA test `TestOrderNoLocationSwitchOn_GrantsUnnumberedTills`).
- D3 Where on the main: `number_series` row `kind='order_till_no'`, `series=<tills.id>`, `last=<n>`
  (table from migration 108, not in the reset list, not admin-bundled -> no migration). Idempotent:
  an existing row is returned as is. A revoked/deleted till's row stays (never reused) and the
  high-water bump below also covers it.
- D4 Grant rule: same tx shape as `EnrolTillPrefix` (BeginTx = write lock via `_txlock=immediate`):
  next = max(high-water, COUNT(tills), 1, every tillNoOf in `receiptPrefixesInUse`,
  MAX(last) of `order_till_no` rows) + 1; cap `maxTillNo`; insert the row; bump
  `shop.till_no_high_water` (admin-bundled -> a promoted till continues above it, so
  `EnrolTillPrefix` later never hands the granted n out as `n-`). Extract the "next free" part of
  `EnrolTillPrefix` into a shared helper `nextFreeTillNo(ctx, tx) (highWater, next int, err)` and
  call it from both; `EnrolTillPrefix` behaviour unchanged (its existing tests must stay green).
  Receipt prefix never touched (R5).
- D5 Transport: the 200 reply gains `till_no` (int, omitted/0 when the caller has its own n>=2 or
  the grant failed). `remoteOrderNoAsk` on 200 stores it in `sync.order_no_till_no` when >0 and
  different (per-till `sync.` family: never admin-synced, wiped on promotion -> a promoted main is
  numbered via its prefix/high-water anyway). OrderNoOffline is reachable only after a 200
  (`orderNoActiveKey`="1" is written on 200 only), so the number is normally known before it is needed.
  A grant error on the main: log, still reply 200 with the display_no, no `till_no` (R6 — never fail the
  shared number for the letter).
- D6 Fallback (R7): `NextOfflineDisplayNo` letter source, in order: own prefix n>=2 -> letter(n);
  else `sync.order_no_till_no` n>=2 -> letter(n); else NO letter: return `r.NextDisplayNo(ctx, tx)`
  (the legacy per-till block, unique per till). Never "A" on an additional till.

## Code (TDD: write the first test, watch it fail, then implement)
internal/data (all SQL here):
- `tills_receipt_prefix.go`: `nextFreeTillNo` helper (D4); `EnrolTillPrefix` calls it.
- new `order_no_till_no_repo.go`: `const OrderNoTillNoKey = "sync.order_no_till_no"`;
  `const orderTillNoSeriesKind = "order_till_no"`;
  `func (r *TillsRepo) GrantOrderNoTillNo(ctx, tillID string) (int, error)` — one tx: read the row's
  receipt_prefix (`sql.ErrNoRows` -> error); tillNoOf>=2 -> return 0, nil; existing
  number_series row -> return it; else nextFreeTillNo, insert row, bump high-water, commit.
- `order_no_location_repo.go` `NextOfflineDisplayNo`: D6 (read `OrderNoTillNoKey` via the same
  `exec`, `strconv.Atoi` of TrimSpace; <2 or unreadable -> legacy). Update the doc comment.
internal/pages:
- `sync_order_no.go` handler: keep the `syncTill` row (`t, ok := syncTill(...)`); after `inForce`
  200, `n, err := tills.GrantOrderNoTillNo(ctx, t.ID)` (log on err); reply
  `{"display_no": no, "till_no": n}` only when n>0. `remoteOrderNoAsk` 200 branch: decode
  `TillNo int \`json:"till_no"\``, `if n>=2 && n != stored { d.Settings.Set(ctx, data.OrderNoTillNoKey, ...) }`
  (read stored once alongside `known`; a set error is ignored like `remember`).

## Tests (internal/data unless noted; dates from time.Now(); fixtures via existing test helpers)
1. FIRST (must fail today): `TestNextOfflineDisplayNo_NoLearnedNumber_NeverA` — sync.receipt_prefix
   `M1a2b3c4d-` (also "", "1-", `R1a2b-` subtests), no stored number -> result has no letter and equals
   what NextDisplayNo's block would give (not "A1").
2. `TestNextOfflineDisplayNo_LearnedNumberGivesLetter` — M- prefix + sync.order_no_till_no=5 -> "E1".
3. `TestNextOfflineDisplayNo_NumberedPrefixUnaffected` — T3- and 3- -> "C…", stored 5 ignored.
4. `TestGrantOrderNoTillNo_NextFreeAboveEverUsed` (hw 5, rows 2-, T4-, archived sale 7- -> 8, hw 8).
5. `TestGrantOrderNoTillNo_Idempotent` (twice -> same n, hw bumped once).
6. `TestGrantOrderNoTillNo_NeverReused` (grant, delete the tills row, grant another -> higher).
7. `TestGrantOrderNoTillNo_NumberedTillGetsNone` (row `3-` -> 0, no number_series row).
8. `TestGrantOrderNoTillNo_EnrolAfterGrantSkipsIt` (EnrolTillPrefix after grant n -> > n).
9. `TestGrantOrderNoTillNo_ConcurrentGrantsDistinct` (two rows, goroutines -> distinct).
10. `TestGrantOrderNoTillNo_ReceiptPrefixUnchanged` (tills.receipt_prefix identical before/after).
11. `TestNextOfflineDisplayNo_TwoMPrefixTills_DifferentLetters` (two grants on a main DB -> two
    till DBs stored n -> letters differ, neither "A").
12. pages: `TestSyncOrderNo_ReplyCarriesTillNo` (M- row -> till_no>=2; T3- row -> no till_no) and
    `TestRemoteOrderNoAsk_StoresTillNo` (httptest main replying till_no 6 -> setting "6"; key has
    prefix "sync." so PerTillSettingPrefixes covers it). Existing EnrolTillPrefix tests stay green.

## Docs / help
- web/help/en/order-status.md line 42: already says "till 1 is A, till 2 is B"; add one sentence:
  "An additional till without a till number of its own is given the next free one by the main till."
  Optional per CLAUDE.md, cheap — do it. No translated topic edits (Weblate/translators).
- ut-docs `reference/` order-number page (if it states the TillNumberOfPrefix letter rule): same
  sentence + "until it has one it uses its own range of 100". Review record
  docs/code-reviews/<date>-8210-offline-letter.md.

## Out of scope
Demoted-main authentication (ADR-0234; promotion wipes sync.bearer -> Legacy, never a letter today);
renumbering receipt/invoice prefixes; pre-092 '' row migration; latch-time bulk grant.
