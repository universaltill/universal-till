# Dev: ut-docs#7047 refund open-leg banner

## Files changed
- internal/pages/refund_page.go: `refundOpenBanner` helper; `OpenBanner` view-model; 409 picks `refund.error.other_refund_sent` for captured/warned open legs (asked/unknown keep `other_refund_open`).
- web/ui/pages/refund.html: two banners (`refund-open-sent`, `refund-open-unconfirmed`), pos-notice error, role=status, data-persist, bold lead via `<strong style="display:block">`, aria-hidden warning glyph.
- web/locales/en.json (+5 keys: open_refund_sent[_title], open_refund_unconfirmed[_title], refund.error.other_refund_sent), web/i18n-meta/en.meta.json (+5 entries, review standard, max_length). No existing string, no other locale touched.
- web/help/en/sell.md (new sub-bullet under step 6, avoids the "Settings → Payments" breadcrumb so translated item alignment/guard-help-breadcrumbs stays green), web/help/en/payments.md item 6.
- Tests: new internal/pages/refund_open_banner_test.go; updated refund_prefill_test.go (7692 warned/captured test now also asserts the banner) and refund_open_leg_test.go (`TestRefund_EachOpenStateBlocks_7104` expects other_refund_sent for captured/warned).

## Tests (red -> green)
Red (helper stubbed to "", keys absent): StateMapping, OpenLegBanner (captured, warned*2), NoModal, CashierAndManager, 409Text (captured, warned*2) all FAILED with "banner = \"\"" / "no refund.error.other_refund_sent".
Green after implementation: TestRefundOpenBanner_StateMapping_7047, TestRefundPage_OpenLegBanner_7047, ..._OpenLegBannerAbsent_NoLegAndOtherSale_7047, ..._NoModal_7047, ..._CashierAndManager_7047, ..._OpenLegReadFails_NoBanner_7047, TestRefund_OtherRefundWhileSentOrWarned_409Text_7047.
Note: NoModal test inspects only the banner block (the shared shell has its own dialogs).

## Commands
- gofmt -l . : clean; go build ./... : ok; go vet ./internal/pages/... ./internal/data/... : ok
- go test ./internal/pages/ -run 'Refund|7047|7692|Leg' -count=1 : ok (after fixing 7104 test expectation)
- go test ./internal/pages/ -run 'HxConfirm|UTConfirm|Locale|I18n|Help'; go test ./internal/httpx ./web/... : ok
- guards pass: i18n, i18n-meta, help-topics, help-breadcrumbs (first run failed on my "Settings → Payments" in English step 6 vs tr, reworded, now green), help-terms, help-drift (warnings only), no-showmodal, no-native-confirm, rtl-logical-css, compliance-claims, competitor-naming, data-access, fixed-dates.
- Not run: full go test ./..., golangci-lint, full internal/pages suite, Playwright/visual (Tester).

## Fix round
- Bug 1: shared helper `refundOpenLegKind` (refund_page.go) drives both `refundOpenBanner` and the 409 key: sent (captured, warned/refund_no_return) -> `other_refund_sent`; warned other -> new `refund.error.other_refund_unconfirmed` (en.json + en.meta.json; restart_unconfirmed says "this refund", so not reused); asked/unknown -> `other_refund_open`. Also reworded the meta description of other_refund_sent (no longer covers unconfirmed). No existing en.json string / other locale touched.
- Red: test at refund_open_banner_test.go changed first (warned restart -> other_refund_unconfirmed; warned/refund_no_return -> sent case already present): FAIL `has no "refund.error.other_refund_unconfirmed"`. After fix, TestRefund_EachOpenStateBlocks_7104/warned (reasonless warned) also went red -> updated to expect unconfirmed. Green: go test ./internal/pages -run 'Refund|7047|7692|7104|Leg' ok.
- Nit: refund.html banners: glyph moved inside `<strong>` (same line as lead); body in `<span style="font-weight:normal">` (own line via existing `.notice-text > span`). No CSS added.
- gofmt, build, vet, guard-i18n, i18n-meta, rtl-logical-css, help-topics: pass. Not committed.
