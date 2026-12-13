# Review — ut-docs#7047 refund-screen open-leg banner (Opus 5.5, independent)

Scope: `git diff origin/main...HEAD` in wt7047 (WIP a324507, Sonnet-authored), 9 files:
`internal/pages/refund_page.go`, `refund_open_banner_test.go` (new), `refund_open_leg_test.go`,
`refund_prefill_test.go`, `web/ui/pages/refund.html`, `web/locales/en.json`,
`web/i18n-meta/en.meta.json`, `web/help/en/sell.md`, `web/help/en/payments.md`.

## Verification run

- `go build ./...` OK; `go vet ./internal/pages/` OK; `gofmt -l internal/pages` clean.
- `go test ./internal/pages/ -run 'Refund|7047|7692|7104|Leg' -count=1` → ok (35s).
- Guards exit 0: guard-i18n, guard-i18n-meta, guard-help-topics, guard-help-breadcrumbs,
  guard-rtl-logical-css, guard-compliance-claims, guard-fixed-dates, guard-no-showmodal,
  guard-no-native-confirm, guard-data-access.
- **TDD re-verified** (inline, in the worktree, restored with `git checkout` each time):
  - `refundOpenLegKind` stubbed to `return ""` → 7 tests fail: StateMapping_7047, OpenLegBanner_7047,
    OpenLegBannerNoModal_7047, OpenLegBannerCashierAndManager_7047, OtherRefundWhileSentOrWarned_409Text_7047,
    EachOpenStateBlocks_7104, WarnedOrCapturedLegGetsNoPrefillNoNotice_7692.
  - Only the POST 409 `switch` neutralised (mapping intact) → 409Text_7047 and EachOpenStateBlocks_7104 fail.
  - Restored → all pass.

## Mapping vs the journal (correct)

`OpenRefundLegs` returns newest-row states asked/captured/unknown/warned, `ORDER BY seq`.
How a refund leg reaches `warned`: `captured → warned/refund_no_return` (live `warnRefundNoReturn`,
payment_leg_journal.go:178, and boot `reconcileCaptured`), or `asked|unknown → warned/till_restarted`
(boot `warnLeg`). The repo forbids `refund_no_return` from anything but captured (repo.go:227) and
`tap_*` reasons are only written on non-refund keys. So captured / warned+refund_no_return = "sent",
any other warned = "unconfirmed", asked/unknown = none is right; settled/declined/resolved never
appear. Template output is `html/template`-escaped (`T` strings only, no raw HTML). GET read error
fails soft (no banner; POST still fails closed with 503) — consistent with the 7104/7692 code around it.
No raw SQL outside internal/data, no modal/confirm, only en.json + en.meta.json touched, no existing
string edited.

## Findings

### L1 (low) — banner and 409 can pick different legs when several are open
`refund_page.go:2077` `refundOpenBanner` picks the oldest *warned/captured* leg; the POST loop at
`refund_page.go:1201` uses the oldest leg whose key differs from this one, whatever its state.
Scenario: open legs `[asked A (seq 1), captured B (seq 2)]`, cashier submits a different refund C →
banner says "already refunded", 409 says `other_refund_open` ("repeat the same refund to settle it"),
which contradicts the banner. Same family: `[asked A, warned B]` on GET renders both the 7692
"prefilled — tap Refund to ask again" notice (openLeg = A) and the red "do not refund again"
banner; tapping Refund then 409s on B. Under the per-sale lock D9.8 allows only one open leg at a
time, so this needs pre-7104 legacy rows — rare. Fix (cheap): in the POST loop pick the most severe
kind among all `o.RequestID != legKey` legs (sent > unconfirmed > ""), and suppress the 7692
prefill/notice when `openBanner != ""`; add one mixed-leg test.

### L2 (low) — "sent" banner for a still-captured leg points at a list that does not show it
`refund.notice.open_refund_sent` / `other_refund_sent` send the manager to "Payments needing
attention", but that list shows only warned/reverse_failed (`leg_attention.go:47`). A refund leg stays
`captured` while another tab's POST is between capture and return commit, or if the live
`warnRefundNoReturn` write failed (until the next boot). The cashier is told to escalate to an empty
list. Pre-existing `refund.error.already_sent` handles this with "if none is listed…". Accept or
reword (new key — never edit the shipped one) to "Check the receipt's returns; if none is listed…".

### L3 (low) — payments.md sentence placement
`web/help/en/payments.md:171`: the new "While the row is listed, the refund screen … shows a red
warning" sentence is appended right after "first choose Mark as handled, then refund … while the row
is listed the till refuses any new refund", so the paragraph says "while the row is listed" twice in a
row and the "Please check" parenthesis reads as an afterthought. Accurate (resolved legs are not open,
so the banner goes away after Mark as handled), just clumsy; consider moving it before the
**Please check** sentence.

### N1 (nit) — inline `style="font-weight:normal"` (`refund.html:39,43`)
Works (`.pos-notice` sets 600) and the page already has an inline `max-width`, but
ux-guidelines prefers reuse of classes/tokens; a `.notice-sub { font-weight: 400 }` class in app.css
would be cleaner. Not blocking.

### N2 (nit) — `refund_open_leg_test.go:216` keys the expected 409 text off `c.name == "captured"/"warned"`
Brittle if a case is renamed; an explicit `wantKey` column in the table is clearer.

### N3 (nit) — magic strings "sent"/"unconfirmed"
Shared by Go and template; two unexported consts would prevent a typo in one place silently
rendering no banner (the tests would catch it today).

## Not issues (checked)
- RTL: no left/right CSS added; `→` only in en.json (not a help topic of an RTL locale).
- Compliance/competitor wording: none.
- Fixed dates in tests: none (guard green).
- `role="status"` + `data-persist`: matches the 7692/7846 notices; submit not disabled; status/lock/exit
  untouched (no full-screen element).
- en.meta.json: `description`/`review` present, `max_length` set; no placeholders on the new keys.
- Docs-shots: no screenshot covers this state; no regeneration needed.

## Verdict
**Approve with fixes** — mapping, i18n, help and tests are sound and the TDD claim holds. L1 is
worth fixing in this branch (small, and it is exactly the "one mapping for banner and 409" goal the
code comment claims); L2/L3 can be fixed now or accepted with a note; nits optional.
