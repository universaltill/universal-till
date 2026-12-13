# Architect: ut-docs#7047 refund screen banner for an open refund leg

## Placement and decisions
- Core `universal-till` only (refund screen is core checkout UI; no plugin seam). GET handler + template + i18n + help.
- **No ADR.** UI over shipped ADR-0136 D9.8 (server refuses, 409 before the provider). No confirm, no manager
  override, submit stays enabled: the POST stays the single authority. Changing that needs a superseding ADR (out of scope).
- **No cloud mirror touched.** None of the files below is in `scripts/ci/cloud-mirror-files.txt` (only
  `internal/pages/inventory_api.go` is listed from `internal/pages`) -> no `ut-cloud#N` / `cloud-mirror:none` line needed.
- **No new SQL / repo method.** Reuse `data.PaymentLegJournalRepo.OpenRefundLegs` (already called at refund_page.go ~L716,
  oldest first, newest-row-per-key, scoped `refund:<S>:` so S1 never matches S10). `LegEntry.State` + `.Reason` suffice.
- Offline-first: one local SQLite read already made; no network; fail soft (read error -> no banner, POST fails closed).

## Handler: `internal/pages/refund_page.go` (GET `/refund/{receipt}`, ~L712-750)
1. Keep the existing `open` slice instead of scoping it to the `if`: `open, oerr := ...OpenRefundLegs(...)`.
2. Add a pure helper in the same file (unit-testable, no I/O):
   ```go
   // refundOpenBanner picks the banner for the oldest warned/captured refund leg (ut-docs#7047, ADR-0136 D9.8).
   // "" = none. Asked/unknown keep the 7692 prefill notice; settled/resolved never reach here.
   func refundOpenBanner(open []data.LegEntry) string
   ```
   Iterate oldest first; first leg with State `LegCaptured` -> `"sent"`; `LegWarned` && Reason == `LegReasonRefundNoReturn`
   -> `"sent"`; `LegWarned` any other reason (till_restarted, "", ...) -> `"unconfirmed"`; asked/unknown -> skip. Not gated
   on `RefundLegAttemptID` parsing (a legacy key still deserves the warning). Call only when `oerr == nil`.
3. View-model: add `"OpenBanner": openBanner` to the `httpx.Render` map, next to `OpenNotice` (comment `// ut-docs#7047`).
   Prefill logic unchanged (warned/captured still get no prefill and no prefill notice; attempt id kept).
4. Same banner for every role that can open the screen (cashier and manager); plain text, no link (Payments page is
   manager-only; one string for both keeps it simple — UX may add a manager link later, not in this card).

## Template: `web/ui/pages/refund.html` (insert right after the 7692 `OpenNotice` block, before `.card`)
```html
{{/* ut-docs#7047 (ADR-0136 D9.8): an earlier refund of this sale was sent / is unconfirmed; a new refund is refused server-side. Static status, data-persist, no modal, submit not disabled. */}}
{{ if eq .OpenBanner "sent" }}
<div class="pos-notice error" role="status" data-persist data-testid="refund-open-sent">
  <span class="notice-text"><span aria-hidden="true">⚠</span> {{ T "refund.notice.open_refund_sent" }}</span>
</div>
{{ else if eq .OpenBanner "unconfirmed" }}
<div class="pos-notice error" role="status" data-persist data-testid="refund-open-unconfirmed">
  <span class="notice-text"><span aria-hidden="true">⚠</span> {{ T "refund.notice.open_refund_unconfirmed" }}</span>
</div>
{{ end }}
```
No new CSS (existing `pos-notice error`), no JS, no `<dialog>`/`showModal`/`confirm`.

## i18n: `web/locales/en.json` (English only, next to `refund.notice.open_refund_*`)
- `refund.notice.open_refund_sent`: "An earlier refund of this sale was already sent back to the customer, but its return is not recorded. Do not refund it again: a new refund of this sale is refused. A manager must check it under Settings → Payments → Payments needing attention."
- `refund.notice.open_refund_unconfirmed`: "An earlier refund of this sale is not confirmed: the till does not know whether the money went back to the customer. Do not refund it again: a new refund of this sale is refused. A manager must check it with the payment provider under Settings → Payments → Payments needing attention."
`web/i18n-meta/en.meta.json` (no placeholders, `review: standard`, `max_length: 300`), e.g.
`"refund.notice.open_refund_sent": {"description": "Warning banner on the refund screen when an earlier card refund of the sale was already sent back by the payment provider but the till did not record the return. Tells the cashier not to refund again (a new refund is refused) and that a manager checks Payments needing attention.", "review": "standard", "max_length": 300}`
and the analogous `..._unconfirmed` ("...the till restarted or lost the answer, so it does not know whether the money went back...").
Do not touch the key-meta baseline (new keys never go there). No other locale files.

## Help (same branch)
- `web/help/en/sell.md` step 6: after the sentence about the fill-in note, add: "If an earlier card refund of the sale was
  already sent back but not recorded, or the till does not know whether it went back, the refund screen shows a warning
  saying so instead. Do not refund it again: the till refuses any new refund of that sale until a manager deals with it
  under **Settings → Payments → Payments needing attention**." (no new route; topic already claims `/refund/{receipt}`).
- `web/help/en/payments.md` item 6 ("Refunded, no return recorded"): add "While the row is listed, the refund screen of that
  receipt shows a warning saying the money was already sent back." and, for **Please check** refunds, "...a warning saying
  the refund is not confirmed."
- No screenshot: no docs-shots scene covers an open refund leg. No translated help edits.

## Tests first (`internal/pages/refund_prefill_test.go` rig: `openTwoLine`, `getRefundPage`, `noticeOf`, `formFromPage`)
1. `TestRefundOpenBanner_StateMapping_7047` — table test of the pure helper: captured->sent; warned+refund_no_return->sent;
   warned+till_restarted->unconfirmed; warned+""->unconfirmed; asked, unknown, nil, empty->""; [asked, warned]->unconfirmed
   (oldest banner-worthy wins); [captured, warned/till_restarted]->sent.
2. **Update** `TestRefundPage_WarnedOrCapturedLegGetsNoPrefillNoNotice_7692`: keep "no prefill" + att-A, change the notice
   assertion to "no prefill notice" (`noticeOf`/`pageNotice` L89 matches only `refund-open-(prefilled|unmatched)`, so it stays
   as is; add a sibling `bannerOf` regexp for `refund-open-(sent|unconfirmed)`), and assert the banner: warned(reason "") -> `refund-open-unconfirmed`,
   captured -> `refund-open-sent`. Add a third subcase warned+`LegReasonRefundNoReturn` (append asked->captured->warned) -> `refund-open-sent`.
3. `TestRefundPage_OpenLegBannerAbsent_7047` — asked and unknown legs (prefill notice only, no banner), resolved leg, no leg,
   and leg on another sale (`refund:S1:` vs `refund:S10:`) -> no `refund-open-sent|unconfirmed`.
4. `TestRefundPage_OpenLegBannerNoModal_7047` — banner page has `role="status"`, `data-persist`, no `<dialog`, `showModal`, `confirm(`;
   `#refund-submit` not `disabled`.
5. `TestRefundPage_OpenLegBannerCashierAndManager_7047` — both roles render the banner; attempt id att-A kept.
6. `TestRefundPage_OpenLegReadFails_NoBanner_7047` — reuse the `JournalGone` rig: page renders, no banner (POST still fails closed).
7. AC5 regression: no new test; cite `TestRefund_RetryAfterWarned_RefusedBeforeProvider`,
   `TestRefund_RetryWhileCaptured_RefusedBeforeProvider` and the other_refund_open tests in the review record.

## CI guards that apply
`gofmt`, `go build/test ./...`, `golangci-lint`; `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-help-topics.sh`,
`guard-help-breadcrumbs.sh`/`guard-help-terms.sh` (English only -> no-op), `guard-no-showmodal.sh`,
`guard-no-native-confirm.sh` (+ `TestHxConfirm_*`/`TestUTConfirm_*` unaffected), `guard-rtl-logical-css.sh` (no CSS added),
`guard-compliance-claims.sh`, `guard-competitor-naming.sh`, `guard-data-access.sh` (no SQL outside internal/data),
`guard-fixed-dates.sh` (no literal dates in tests), `guard-cloud-mirror-link.sh` (no listed file -> passes),
`locale-render-audit` (new keys deferred on the PR). Plus every other guard in ci.yml `build`.

## Out of scope
Override/confirm path, resolving the leg from the refund screen, journal chip changes, new refusal logic, other locales,
screenshots. Review record: `docs/code-reviews/2026-12-13-7047-refund-open-leg-banner.md`. README unchanged.

## UX decisions
Full detail and the §7 gate checklist: `temp/7047-refund-banner/ux.md` (UX phase, pre-Dev). Summary: shorter two-part wording
(bold lead + one action line), banner stays above the card, `pos-notice error` + `role="status"`, Refund button stays enabled,
and the shipped 409 `refund.error.other_refund_open` text contradicts the banner ("repeat the same refund") and must be reworded for the warned/captured case.
