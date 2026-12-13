# Tester: ut-docs#7047 refund open-leg banner

Verdict: BOUNCE to Dev (1 real bug: 409 text for warned/till_restarted says "already refunded").

## Mutants (internal/pages Refund|7047|7692|Leg, reverted after each; file restored, diff-checked)
All 17 KILLED: captured->unconfirmed, captured->none, warned-noreturn->unconfirmed, all-warned->sent,
warned-other->sent/none, asked->unconfirmed, unknown->unconfirmed, loop returns first vs continue,
409 key: always open / captured only / warned only / asked also sent / unknown also sent,
OpenBanner view-model dropped (killed by tests; first try was only a compile error), template testid swapped.
Caveat: no mutant for "warned/restart gets a restart-specific 409 text" because the test pins the wrong text (bug 1).

## Gate
gofmt clean, go build ok, go vet ok, golangci-lint 0 issues. Guards all green: i18n, i18n-meta, android-i18n,
help-topics, help-breadcrumbs, help-terms, help-drift, no-showmodal, no-native-confirm, rtl-logical-css,
compliance-claims, competitor-naming, data-access, fixed-dates, mail-addresses, core-neutral, card-data-schema,
kiosk-engine, private-repo-links. shellcheck not installed here (no .sh changed). Full go test: see summary.

## Driven run (real till binary, cash sales + journal legs seeded by a throwaway Go seeder, since deleted)
Chromium 1024x600 and 390x844, dpr 1, auth off (manager-level; cashier PIN flow NOT driven), windowed only
(kiosk body class NOT driven), no de/fa pack, touch emulated only. Screenshots in shots/ (read: 1024 warned-noreturn,
390 warned-restart, 1024 captured-409).
- warned/refund_no_return and captured: red "sent" banner, fully in viewport, no h-scroll, no open <dialog>, Refund not disabled.
- warned/till_restarted: "unconfirmed" banner OK. asked: no banner, 7692 unmatched notice only. no leg: none.
  (unknown / settled / S1-vs-S10 covered by Go tests only, not driven.)
- Banner survives reload.
- POST Refund: 409 inline under button, non-modal, no dialog, no refund row (provider not involved, cash).
  captured/warned-noreturn: "This sale was already refunded ... Nothing was refunded now. Do not refund it again..." OK.
  asked: old other_refund_open text (still says repeat the same refund; intended, asked is not sent).

## Bugs
1. internal/pages/refund_page.go:1205 (409 key choice): `o.State == LegCaptured || o.State == LegWarned` picks
   other_refund_sent, so warned/till_restarted (outcome UNKNOWN) gets "This sale was already refunded to the customer".
   Driven: banner says "not confirmed ... may already have been paid back", pressing Refund then says "already refunded".
   Contradiction, and a false statement (ba.md AC2 wants the unconfirmed wording). Fix: sent only for captured or
   warned+refund_no_return; warned other -> an unconfirmed 409 key (new en key + meta) reusing
   refund.error.restart_unconfirmed-style text. Test pins the wrong behaviour: internal/pages/refund_open_banner_test.go:189.
2. nit, web/ui/pages/refund.html:38,42: because the lead is display:block, the aria-hidden warning glyph sits alone on
   its own line above the bold lead (seen at 1024 and 390), and the whole body text is bold red via .pos-notice.error.
   ux.md wanted the glyph aligned with the lead. Put the glyph inside the strong, or float it.
