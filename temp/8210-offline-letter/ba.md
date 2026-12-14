# BA: ut-docs#8210, offline letter for an additional till with no till number (ADR-0259 D4)

Card: parent #8186, size S, repo universal-till. ADR-0259 D4 (adr/0259-*.md line 25) is binding:
"a till with an `M<8 hex>-` prefix and no till number gets the next free till number when the new
scheme starts". Also: "two tills never share a letter". A replacement main keeps the replaced till's
number and needs no letter (it is the issuer).

## Facts (file:line)
- Letter source: `NextOfflineDisplayNo` internal/data/order_no_location_repo.go:286-290 uses
  `OrderNoLetter(TillNumberOfPrefix(receiptPrefix()))`. receiptPrefix = this till's own
  `settings.sync.receipt_prefix` (number_series_repo.go:137).
- `TillNumberOfPrefix` tills_receipt_prefix.go:50-55: only `T<n>-`/`<n>-` (n>=2) give n. "", "1-",
  `M<8hex>-` (ReplacementMainTillPrefix :207), cloud letters (IsCloudSeriesPrefix :62) and `R<4hex>-`
  (enroll/restored.go:59, 250) all give 1, i.e. letter "A".
- No `till_no` column exists. The till number lives only in the receipt prefix: `tills.receipt_prefix`
  on the main (migration ALTER ... receipt_prefix TEXT NOT NULL DEFAULT '') and the high-water
  `settings.shop.till_no_high_water` (TillNoHighWaterSettingsKey, tills_receipt_prefix.go:20; admin
  bundle copies it to every till, so a promoted till continues the sequence).
- Grant rule (ADR-0166 section A): `EnrolTillPrefix` tills_receipt_prefix.go:85-165 takes the write
  lock, next = max(high-water, till count, every prefix in `receiptPrefixesInUse` :172) + 1, cap 9999,
  bumps high-water. This is the only "next free number" code; reuse it, do not re-derive.
- Offline mode is only reached after a successful ask: `remoteOrderNoAsk` pages/sync_order_no.go:178.
  No primary or empty `sync.bearer` -> OrderNoLegacy (never letters). Failed ask -> OrderNoOffline
  ONLY if `sync.order_no_location`=="1" (orderNoActiveKey :33), which is written on a 200 reply (:232).
  So every till that ever shows a letter has had at least one 200 from POST /api/sync/order-no.
- LAN route (D2): `POST /api/sync/order-no` pages/sync_order_no.go:121-160, bearer via `syncTill`
  (knows the caller's tills row), reply `{"data":{"display_no":...}}` only. 409 not_active while the
  shared sequence is off. `GET /api/sync/ping` sync_api.go:1197 records caps (OrderNoLocationCap) and
  replies till_id/shop_name/link/version; also bearer-authed with the till row.
- "New scheme starts": `orderNoLocationInForce` order_no_location_repo.go:140, latched per day close
  (number_series kind `order_no_gate`); switches on at the first read after a close when
  `orderNoLocationEligible` (:182, >=1 tills row and every row reports the cap). Main till only.

## How a non-numbered prefix reaches NextOfflineDisplayNo (question 1)
- Join / re-join (`EnrolTillPrefix` via sync_api.go:983): a requested M-/letter/R-/"" prefix has
  tillNoOf==0, so the main grants a NEW numbered prefix and the joiner adopts it
  (`joinedReceiptPrefix` sync_api.go:1967; replica identity db/replica.go:140). So joined tills are numbered today.
- Replace enrolment (sync_api.go:960-975) keeps the row's prefix; rows are numbered except pre-092
  rows (receipt_prefix ''), whose till then reports 1 -> "A" (TillNumberOfPrefix("")).
- In-place demote (ADR-0234 handover, pages/main_handover.go:139-150): only `sync.primary_url` is set;
  the demoted main keeps its own prefix ("", "1-", M-, cloud letter). Promotion
  (`clearReplicaIdentity` settings_repo.go:~602) deletes every sync.* except sync.receipt_prefix,
  so the bearer is gone -> remoteOrderNoAsk returns Legacy today. Architect: confirm how a demoted
  main authenticates to the new main (ADR-0234 section 5); once it can ask, it WILL hit the letter path
  as "A" -- this is the D4 case. Two demotions (original "1-" and a replacement M-) -> both "A".
- R<4hex>- restored copy: bearer cleared (restored.go:230) -> Legacy until re-join (which renumbers).
- Net: today the collision is mostly latent; fix it in the rule, not by relying on the paths above.

## Requirements
R1 A till whose own prefix carries a number (T<n>-, <n>-, n>=2) keeps letter(n). Unchanged.
R2 An additional till whose prefix carries no number (M<8hex>-, cloud letter, "", "1-", R<4hex>-)
   gets a till number from the main till: next free (EnrolTillPrefix rule), high-water bumped in the
   same tx, never reused, stored durably on the main against that tills row so the same till always
   gets the same number (idempotent on re-ask, survives restart).
   OPEN for Architect: "1-"/"" is genuinely till 1 (the original main). If the main till today is not
   till 1 (it was replaced), letter "A" is free; but D4 wording + card AC ("neither uses A while a main
   till 1 exists") -> recommend: any additional till without n>=2 gets a granted number, uniformly.
R3 The additional till learns its number from the main and stores it (per-till sync.* key, so admin
   sync never copies it). Recommended channel: add `till_no` (int) to the POST /api/sync/order-no 200
   reply and/or the ping reply; both already know the caller's row. Offline mode requires a prior 200,
   so the ask reply alone covers almost every case.
R4 "When the new scheme starts": grant at the latch switch-on for every enrolled row without a number
   (card AC wording), or lazily on first ask -- Architect's call; both satisfy "next free, never reused".
R5 Receipt prefix NEVER changes (sales.receipt_no, invoice series, tills.receipt_prefix untouched).
   Only sales.display_no's letter changes.
R6 Never block a sale (ADR-0003): no network wait added; errors fall back, logged.
R7 Fallback when the till never learned its number (offline-mode flag set by an older build, main
   unreachable since the switch): DECISION FOR ARCHITECT. Recommended default: do NOT use "A" -- use
   the legacy per-till block (NextDisplayNo, OrderNoLegacy) until a number is known. It is unique per
   till (its own prefix block) and is what the till did before the switch. Alternative (letter from a
   hash of the device id) can collide; reject.

## Acceptance criteria (Go test names, internal/data unless noted)
- TestNextOfflineDisplayNo_TwoMPrefixAdditionalTills_DifferentLetters (both learned numbers, both
  offline: letters differ, neither "A").
- TestNextOfflineDisplayNo_NumberedPrefixUnaffected (T3- and 3- -> "C", no grant written).
- TestNextOfflineDisplayNo_NoLearnedNumber_NeverA (M-, "" , cloud letter, R- with no stored number ->
  R7 default; never "A").
- TestGrantOrderNoTillNo_NextFreeAboveEverUsed (high-water 5, prefixes 2-,T4-, archived 7- -> 8;
  high-water becomes 8).
- TestGrantOrderNoTillNo_NeverReused (granted then till revoked -> next grant is higher).
- TestGrantOrderNoTillNo_Idempotent (same row asked twice -> same number, high-water bumped once).
- TestGrantOrderNoTillNo_ConcurrentGrantsDistinct (two rows at once, write lock -> distinct).
- TestGrantOrderNoTillNo_EnrolAfterGrantSkipsIt (EnrolTillPrefix after a grant never hands out the
  granted number; receiptPrefixesInUse or high-water must cover it).
- TestGrantOrderNoTillNo_ReceiptPrefixUnchanged (tills.receipt_prefix and the till's
  sync.receipt_prefix identical before/after; receipt_no of a new sale keeps the M- prefix).
- TestOrderNoLocationSwitchOn_GrantsUnnumberedTills (if R4 = at latch).
- pages: TestSyncOrderNo_ReplyCarriesTillNo / TestRemoteOrderNoAsk_StoresTillNo (stored key, not
  admin-synced); TestSyncOrderNo_MainTillOneLetterNotGrantedToAdditional.
- Every new test uses time.Now()-derived dates (guard-fixed-dates).

## Non-goals
- Renumbering receipt prefixes or invoice series (ADR-0166 A/D stay).
- Giving the demoted main a bearer / changing ADR-0234 handover auth (separate card if Architect
  finds the demoted-main path needs it).
- Migrating pre-092 '' rows' prefixes.

## Docs / help
- No user-visible change beyond which letter an offline order shows; no new string, no en.json key.
- web/help order-numbers/order-status topic: check it does not say "the letter is the till number
  of the receipt prefix"; if it does, one sentence ("every till gets its own letter"). Otherwise none.
- Update docs/reference (order-number / till-number reference, if it lists TillNumberOfPrefix rule)
  in the same branch; review record docs/code-reviews/<date>-8210-offline-letter.md.
- No ADR needed: implements ADR-0259 D4 as written. A new migration only if Architect stores the
  number in a column (append-only, pin checksum); a settings/number_series row avoids one.
